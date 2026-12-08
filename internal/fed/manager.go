// Manager: the process-wide federation singleton (plan
// 2026-11-22-relay-federation, tasks 2–3). It owns the hub registry (always
// constructible; the connect route role-gates acceptance per request) and
// the spoke dialer (only running while role=spoke), plus the task-3 pieces
// built on those channels: the materializer, the catalog sync controller,
// the outbound tunnel (RoundTripFed), and the inbound frame servers.
// Reload() re-reads the federation settings and reconciles: spoke→standalone
// tears the channel down, standalone→spoke starts it — so
// PUT /api/admin/federation takes effect live, no restart. Safe under
// concurrent Reload (reloadMu serializes whole calls; the dialer stop
// runs outside m.mu — see Reload's locking rule).
package fed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"llm-relay/internal/store"
	"llm-relay/internal/usage"
	"llm-relay/internal/version"
)

// Manager ties the store-backed settings to every federation mechanism.
type Manager struct {
	db   *sql.DB
	opts Options
	hub  *Hub
	mat  *materializer
	cats *catalogCtl
	// notifs owns the hub-side debounced notice-set push (ticket #51).
	notifs *noticesCtl

	// reloadMu serializes Reload/Close end-to-end (rare: admin PUTs and
	// startup/shutdown). m.mu alone cannot do it: dialer.stop must run
	// OUTSIDE m.mu (see Reload), and without a second lock two concurrent
	// Reloads could each start a dialer before the other stopped its own.
	reloadMu sync.Mutex

	mu        sync.Mutex
	dialers   map[int64]*dialer     // one per enabled hub connection (role=spoke)
	peerDial  map[int64]*peerDialer // one per enabled direction=dialer peering link (#46)
	roleVal   atomic.Pointer[string]
	roleKnown bool
	serve     http.Handler // proxy mux for tunneled requests (AttachServe)

	// peerLinks is the live peering-channel registry (#46): immutable
	// snapshot reads, copy-modify-swap writes under peerLinkMu — the same
	// shape as the spoke registry above.
	peerLinks  atomic.Pointer[map[int64]*peerLinkState]
	peerLinkMu sync.Mutex

	// peerHSem bounds concurrent inbound peering handshakes (scan-3
	// #138): matchPeerLink runs ListPeerLinks + one PeerLinkOwnHash per
	// enabled link on a socket whose proof has NOT verified yet — the only
	// DB work reachable pre-authentication on that route. The semaphore
	// caps how many handshakes may be in flight at once; beyond it the
	// listener sheds with 503 (the dialer's backoff is the queue).
	peerHSem chan struct{}

	// redGate gates hub transit frames with the fairness red limit
	// (ticket #26 review): transit is consumption for the origin peer's
	// hub-side owner, exactly what meterTransit charges. Wired once at
	// startup via SetRedGate (nil = transit ungated).
	redGate func(userID int64) (retry time.Duration, blocked bool)

	// rec is the process usage recorder (#194). A completed transit's
	// double-entry pair is handed to it via SubmitPair instead of being
	// inserted synchronously on the transit pump's tail: the pump no longer
	// waits out the BEGIN IMMEDIATE write-lock wait behind a retention purge
	// or a fairness poll. Wired once at startup via SetMeter (nil = meter
	// synchronously, the pre-#194 path — what unit tests that build a
	// Manager directly get). The recorder is pair-atomic (#167): a dropped
	// transit pair loses BOTH legs or neither, never one leg alone.
	rec *usage.Recorder

	// backendHealthy is the health-cache predicate that stamps the
	// outbound catalog (ticket #113): "does this backend answer right
	// now", answered from CACHED probe verdicts (never probes — a catalog
	// push must not dial every engine). Each single-backend frame entry
	// carries the verdict so consumers can flag borrowed rows offline;
	// nothing is withheld. Wired once at startup via SetBackendHealthy;
	// nil = frames unstamped = the pre-#113 behaviour (what old relays
	// effectively send). Guarded by m.mu like redGate.
	backendHealthy func(backendID int64) bool

	// spokes is the per-connection live-channel registry (ticket #24): a
	// spoke dials N hubs, each with its own channel + hub identity + slug.
	// Reads are lock-free (health cache, frame handlers) off an immutable
	// snapshot; writes copy-modify-swap under spokeMu (dialer goroutines
	// publish/evict their own entry concurrently).
	spokes  atomic.Pointer[map[int64]*spokeState]
	spokeMu sync.Mutex                    // serializes the snapshot copy-modify-swap only
	served  map[string]context.CancelFunc // tunneled requests being served
	transit map[string]*transitRoute      // hub transit: request id → in-flight route

	// events carries hub registry connect/die events to the single
	// ordered worker (see peerEvent). eventMu guards the send/close race:
	// senders hold it for reading, Close flips eventsClosed and closes the
	// channel under the write lock, so a send can never follow the close.
	// eventsDone closes when the worker exits — Close waits on it (bounded)
	// so no PeerByID/InsertAudit outlives Close into store teardown.
	events       chan peerEventMsg
	eventMu      sync.RWMutex
	eventsClosed bool
	eventsDone   chan struct{}

	// closed marks a finished Close (guarded by reloadMu, which serializes
	// Reload and Close end-to-end): a Reload after Close must not start
	// dialers nobody will ever stop again.
	closed bool

	servedWg       sync.WaitGroup // served requests (Close waits, bounded)
	servedShutdown bool           // Close began: refuse new served work
}

// spokeState is one hub connection's live spoke-side state: the channel (nil
// until it connects), the hub's hello_ack identity, and the slug the
// materializer namespaces this connection's model names with.
type spokeState struct {
	connID  int64 // the hub_connections row this state belongs to
	conn    *Conn
	name    string // hub hello_ack name
	version string // hub hello_ack version
	slug    string // namespace segment for this connection's models
}

// peerEventMsg is one queued registry liveness event.
type peerEventMsg struct {
	peerID int64
	online bool
}

// peerEventQueue bounds the pending-event queue. Connect/die events are
// rare (channel churn); a full queue is pathological and drops with a log
// rather than stalling the registry.
const peerEventQueue = 64

// peerHandshakeSlots bounds concurrent inbound peering handshakes (see
// Manager.peerHSem). Handshakes are rare (link connects/reconnects) and
// each is bounded by HelloTimeout + a handful of reads; 8 is far above any
// honest churn, so the bound only ever bites a flood.
const peerHandshakeSlots = 8

// NewManager builds the singleton. opts == nil means production defaults.
func NewManager(db *sql.DB, opts *Options) *Manager {
	o := Options{}
	if opts != nil {
		o = *opts
	}
	o = o.withDefaults() // zero fields get production defaults
	if o.InstanceName == "" {
		// No explicit name: fall back to the hostname, but a Docker short
		// container ID (os.Hostname() inside a container) is a meaningless
		// peer name that reads like a version hash (#123), so DisplayInstance
		// turns it into the generic "llm-relay". A hostname lookup that fails
		// or comes back empty keeps the same generic default.
		if hn, err := os.Hostname(); err == nil && hn != "" {
			o.InstanceName = version.DisplayInstance(hn)
		} else {
			o.InstanceName = version.DefaultInstanceName
		}
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Log == nil {
		o.Log = log.Default()
	}
	m := &Manager{db: db, opts: o,
		hub:        NewHub(db, o, o.InstanceName, o.Version),
		dialers:    map[int64]*dialer{},
		peerDial:   map[int64]*peerDialer{},
		peerHSem:   make(chan struct{}, peerHandshakeSlots),
		served:     map[string]context.CancelFunc{},
		transit:    map[string]*transitRoute{},
		events:     make(chan peerEventMsg, peerEventQueue),
		eventsDone: make(chan struct{})}
	empty := map[int64]*spokeState{}
	m.spokes.Store(&empty)
	emptyLinks := map[int64]*peerLinkState{}
	m.peerLinks.Store(&emptyLinks)
	m.mat = &materializer{db: db, logf: o.Log.Printf}
	m.cats = newCatalogCtl(m)
	m.notifs = newNoticesCtl(m)
	m.hub.SetHooks(m.peerEvent, func(c *Conn, p *store.Peer) { m.attachChannel(c, p, 0) })
	go m.runPeerEvents()
	return m
}

// AttachServe wires the /v1 pipeline tunneled requests are served from
// (the proxy's Mux). Called once at startup before Reload; nil-safe until
// set (frame serving answers an explicit error).
func (m *Manager) AttachServe(h http.Handler) {
	m.mu.Lock()
	m.serve = h
	m.mu.Unlock()
}

// SetRedGate wires the fairness red-limit verdict that gates hub transit
// frames (ticket #26 review): the proxy handler's cached check, so transit
// and /v1 share one verdict cache. Called once at startup; nil = ungated.
func (m *Manager) SetRedGate(fn func(userID int64) (retry time.Duration, blocked bool)) {
	m.mu.Lock()
	m.redGate = fn
	m.mu.Unlock()
}

// SetMeter wires the process usage recorder that a completed transit's
// double-entry pair is handed to (#194), so the transit pump never blocks on
// the SQLite write lock to write the pair. Called once at startup; nil = the
// pre-#194 synchronous insert path (what a Manager built directly in a unit
// test gets, and a defensive default that meters rather than drops). The
// recorder is pair-atomic: handing it a pair is all-or-nothing at every seam.
func (m *Manager) SetMeter(rec *usage.Recorder) {
	m.mu.Lock()
	m.rec = rec
	m.mu.Unlock()
}

// meterPair hands one completed transit pair (consumed + served legs) to the
// usage recorder (#194). SubmitPair never blocks: a full buffer or a closed
// recorder drops the WHOLE pair (both legs), never one leg alone, and logs it
// throttled — the pair stays atomic exactly as the synchronous InsertUsagePair
// it replaces did. With no recorder wired it falls back to the synchronous
// pair insert under fedMeterTimeout, so a Manager built without one (unit
// tests) still meters the pair rather than silently dropping it. Exactly one
// write happens per transit request: this is the only writer of a transit pair.
func (m *Manager) meterPair(label string, consumed, served *store.UsageEvent) {
	m.mu.Lock()
	rec := m.rec
	m.mu.Unlock()
	if rec != nil {
		rec.SubmitPair(consumed, served)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), fedMeterTimeout)
	defer cancel()
	if err := store.InsertUsagePair(ctx, m.db, consumed, served); err != nil {
		m.opts.Log.Printf("%s: %v", label, err)
	}
}

// SetBackendHealthy wires the health-cache predicate that stamps the
// outbound catalog (ticket #113): every single-backend entry of a push
// carries the provider's own verdict for its backend, so a consumer can
// show a borrowed row offline while the provider's engine is down (the
// tunnel alone kept saying "online" through the terom 502s). Models are
// NEVER withheld — an offline model stays visible, flagged. Called once at
// startup; nil = unstamped frames — every receiver reads absent as
// "assume online", i.e. today's behaviour (what a relay predating #113
// effectively sends; no compat break).
func (m *Manager) SetBackendHealthy(fn func(backendID int64) bool) {
	m.mu.Lock()
	m.backendHealthy = fn
	m.mu.Unlock()
}

// publishGate reads the predicate once per push (the value is stable after
// boot; the frame builder stamps rows against the captured function
// without touching m.mu per row). Lock order pushMu → m.mu is safe: no
// path holds m.mu while waiting for pushMu (Reload/Close stop dialers
// outside m.mu).
func (m *Manager) publishGate() func(int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.backendHealthy
}

// BackendHealthChanged is the health cache's transition hook (ticket #113,
// the reverse seam of SyntheticOnline): a REAL backend's cached probe
// verdict flipped offline<->online, so the stamps this relay owes its
// peers moved. Reuses the debounced catalog push — the debounce coalesces
// a TTL-expiry wave (an engine host reboot takes a whole fleet offline at
// once) into one push, and the failure re-arm heals a push that could not
// deliver.
//
// Honest caveat: the verdict is probe-granularity (at most one probe per
// backend per HealthTTL, <=1/min), so an engine that just died can stay
// stamped online until its next probe — a borrowed row's badge means "the
// provider's last probe answered", not a live guarantee. Recovery
// re-stamps through the same seam (the engine-reload case: 502s then 200s).
func (m *Manager) BackendHealthChanged(b store.Backend, online bool) {
	why := "went offline"
	if online {
		why = "recovered"
	}
	m.opts.Log.Printf("fed: backend %d %s: catalog re-push", b.ID, why)
	m.cats.changed()
}

func (m *Manager) serveHandler() http.Handler {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.serve
}

// Reload reconciles the running spoke dialer with the stored settings.
// The hub side needs nothing to START (acceptance is role-checked per
// request) but must TEAR DOWN live channels when the role moves away
// from hub. reloadMu serializes whole calls, so the settings read runs
// BEFORE m.mu: no interleaved Reload can act on a stale role, and a DB
// read (busy_timeout up to 5 s) must not hold m.mu — the served registry
// and serveHandler run through it on every tunneled request.
//
// A settings read failure keeps the running configuration untouched (see
// below): a read error is not a role change. The error reaches the caller
// so a failed reconcile is visible instead of silently half-applied. The
// same rule now covers the spoke's slug reconcile and connection-list reads:
// they run BEFORE any live state is swapped, so a failure there leaves the
// running dialers tracked and the committed role unchanged. (The previous
// order — swap m.dialers to empty, then read — orphaned every running
// dialer on this path: untracked, unreachable to Close and to the next
// Reload, still dialing a role the manager no longer records.)
//
// CRITICAL LOCKING RULE: dialer.stop waits for the dialer goroutine to
// exit, and that goroutine may be inside conn.Serve dispatching a frame
// handler — handlers take m.mu (served registry, cancel). Stopping the
// dialer while holding m.mu therefore deadlocks Reload against its own
// channel. So: state swap under m.mu, stop (and start) after releasing it.
// reloadMu keeps concurrent Reloads ordered so exactly one dialer is
// stopped and at most one started per call, in order.
func (m *Manager) Reload() error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()

	// A Reload racing a finished Close (an admin PUT landing during
	// shutdown) must not start dialers: Close has already run, nobody will
	// ever stop what this call would launch.
	if m.closed {
		return errors.New("fed: manager closed")
	}

	f, err := store.GetFederationSettings(m.db)
	if err != nil {
		// A transient read failure is NOT a role change: keep the running
		// dialer and role exactly as they are (same D1 convention as the
		// hub's Touch sweep — SQLITE_BUSY must not tear down a healthy
		// spoke permanently). The caller reports the failed reconcile;
		// the next Reload retries.
		return fmt.Errorf("fed: reload: settings read failed: %w", err)
	}

	// Read the spoke's whole dial set BEFORE touching anything live, so a
	// failure here is a true no-op (see the header): the caller's retry
	// reconciles from the still-running state.
	var conns []store.HubConnection
	if f.Role == store.FedRoleSpoke {
		// Re-derive every connection's slug from its current identity inputs
		// (a hub that gained a federation name gets its slug without an admin
		// round-trip), then run one dialer per ENABLED connection.
		// #187: reconcile time, not request time — Reload runs the dialer
		// set and belongs to no reader, so there is nothing to cancel.
		if err := store.EnsureConnectionSlugs(context.Background(), m.db); err != nil {
			return fmt.Errorf("fed: reconcile connection slugs: %w", err)
		}
		if conns, err = store.ListDialableHubConnections(m.db); err != nil {
			return fmt.Errorf("fed: reload: connection list read failed: %w", err)
		}
	}
	// Peering dial set (#46), read with the same no-partial-apply rule: one
	// dialer per enabled direction=dialer link, hub role only. Listener
	// links need no goroutine (the connect endpoint is always mounted).
	type peerDialSpec struct {
		link  store.PeerLink
		token string
	}
	var peerSpecs []peerDialSpec
	// keepLive: links whose secret read failed while a dialer is already
	// running (scan-3 #138). The running dialer holds its token in memory,
	// so a transient read failure — the row deleted between the list read
	// and this read, or lock contention — must not tear down a healthy
	// peering channel: the link is kept exactly as it runs and only links
	// with no live dialer are skipped as broken config.
	keepLive := map[int64]bool{}
	if f.Role == store.FedRoleHub {
		links, perr := store.ListDialablePeerLinks(m.db)
		if perr != nil {
			return fmt.Errorf("fed: reload: peering link list read failed: %w", perr)
		}
		for _, l := range links {
			tok, terr := store.PeerLinkPeerToken(m.db, l.ID)
			if terr != nil {
				m.opts.Log.Printf("fed peering: link %d token read: %v (keeping the live dialer if there is one)", l.ID, terr)
				keepLive[l.ID] = true
				continue
			}
			peerSpecs = append(peerSpecs, peerDialSpec{l, tok})
		}
	}

	// Spoke-side quiesce before the purge (scan-3 #138): the teardown block
	// below proves the hub/peering channels are gone before the purge runs,
	// but the spoke's own dialers were stopped only AFTER it — on a
	// spoke→X transition a dying spoke channel whose onCatalog guards still
	// pass (the role is committed after the purge, and the channel is live
	// until the swap below) could re-materialize exactly the rows the purge
	// just deleted, and nothing would ever prune them again. Pop the dying
	// dialers out of the registry and stop them HERE (stops run outside
	// m.mu — Reload's locking rule); the reuse/start bookkeeping stays
	// after the purge so a failed purge still leaves the running set
	// untouched. When the new role is not spoke every spoke dialer dies,
	// and when it is spoke the old set is already empty on a transition
	// INTO spoke (hub/standalone roles run no spoke dialers), so popping
	// all of them here loses nothing the reconcile below would have kept.
	if f.Role != store.FedRoleSpoke {
		m.mu.Lock()
		dying := m.dialers
		m.dialers = map[int64]*dialer{}
		m.mu.Unlock()
		for _, d := range dying {
			d.stop()
		}
	}

	// Tear live hub channels down before the purge: a dying channel's
	// queued catalog frame must not re-materialize rows the purge is
	// about to delete (the onCatalog role check cannot reject them until
	// the new role is committed below). CloseAllAndWait quiesces: it
	// returns only once every pump has exited (bounded), so no frame past
	// the guards can still be materializing when the purge runs — the
	// async CloseAll left exactly that window open.
	if f.Role != store.FedRoleHub {
		m.hub.CloseAllAndWait("role changed")
		// Peering channels (#46): same teardown rule — a dying link's
		// queued share frame must not re-materialize rows the purge below
		// is about to delete, and the onCatalog-style role guard cannot
		// reject frames until the new role is committed.
		m.closePeerLinksAndWait("role changed")
	}

	// Materialized rows are reconciled, not purged-then-reinserted (#155).
	//
	// A RESTART rebuilds the SAME rows: the catalog frames upsert each
	// model by (synthetic backend, name) and keep its id, and the
	// per-backend prune deletes whatever the hub no longer advertises. The
	// old sweep deleted every synthetic backend + model row at startup and
	// let the re-push re-INSERT them with fresh autoincrement ids, so every
	// usage_log.model_id pointing at a materialized row was orphaned on
	// every restart — on a spoke that is all hub-hosted traffic, and it
	// silently broke the fairness ledger's reconciliation identity (#146).
	// So a restart must NOT purge: the rows survive, the usage refs stay
	// attributed, and the frames still remove what is stale.
	//
	// A ROLE CHANGE is the one genuine teardown: the outgoing role's rows
	// are stale and nothing will re-materialize them (a box that is no
	// longer a spoke has no dialer whose frames could prune them), so it
	// still purges. The purge must succeed BEFORE the new role is
	// committed: committing past a failed purge marks the transition done
	// while the stale rows are still there, and nothing ever retries it.
	// roleKnown/roleVal are Reload-only state (reloadMu), so reading them
	// needs no m.mu.
	prev := ""
	if p := m.roleVal.Load(); p != nil {
		prev = *p
	}
	if !m.roleKnown || prev != f.Role {
		// Purge on a ROLE CHANGE, never on a same-role restart. A restart
		// rebuilds the SAME rows from the same frames (#155), so deleting them
		// would orphan their usage refs for no gain. A role change is the one
		// genuine teardown: the outgoing role's rows are stale and nothing will
		// re-materialize them.
		//
		// Two shapes of role change:
		//   - under a running manager: roleKnown && prev != f.Role;
		//   - made while the relay was DOWN: the first start cannot see the old
		//     role in memory, so it infers staleness from the persisted
		//     backends' scheme (SyntheticStaleForRole) — rows that do not match
		//     the current role's scheme are the outgoing role's leftovers. A
		//     same-role restart matches its own scheme, so nothing is purged.
		// ONE purge, one error contract: both shapes of role change below must
		// stay in lockstep, and a future change to the purge (a different error
		// contract, an extra sweep) has to land in both or neither.
		purge := func() error {
			if err := store.PurgeSynthetic(m.db); err != nil {
				return fmt.Errorf("fed: purge synthetic backends: %w", err)
			}
			return nil
		}
		if m.roleKnown && prev != f.Role {
			if err := purge(); err != nil {
				return err
			}
		} else if !m.roleKnown {
			stale, serr := store.SyntheticStaleForRole(m.db, f.Role)
			if serr != nil {
				return fmt.Errorf("fed: check synthetic staleness: %w", serr)
			}
			if stale {
				if err := purge(); err != nil {
					return err
				}
			}
		}
		// The hub notice cache is materialized data too (#51): a box that
		// is not a spoke has no dialer left whose frames could clear it,
		// so hub-tagged rows surviving a role change would serve a former
		// hub's banners forever. Purge whenever the committed role is not
		// spoke — this also sweeps up rows an older binary left behind
		// across a role change made while the relay was down. Unlike the
		// model rows, the notice cache is a set-sync with no frame to
		// rebuild it from once the role is gone, so it is swept on every
		// non-spoke commit, first start included.
		if f.Role != store.FedRoleSpoke {
			if err := store.DeleteAllHubNotices(m.db); err != nil {
				return fmt.Errorf("fed: purge hub notices: %w", err)
			}
		}
		m.roleKnown = true
	}

	m.mu.Lock()
	old := m.dialers
	m.dialers = map[int64]*dialer{}
	role := f.Role
	m.roleVal.Store(&role)
	var start, stop []*dialer
	if f.Role == store.FedRoleSpoke {
		for _, c := range conns {
			// Reuse the live dialer when nothing it dials with has changed:
			// editing one hub's label must not drop every other channel and
			// re-materialize every hub's catalog.
			if d, ok := old[c.ID]; ok && d.sameDial(c) {
				delete(old, c.ID)
				m.dialers[c.ID] = d
				// A label edit moves the slug without touching the dial
				// triple, and the kept channel never re-handshakes — publish
				// the moved slug so subsequent frames materialize under the
				// CURRENT namespace, not the one captured at handshake.
				m.refreshSpokeSlug(c.ID, c.Slug)
				continue
			}
			d := newDialer(m.db, c, m.opts, m)
			m.dialers[c.ID] = d
			start = append(start, d)
		}
	}
	// Whatever is left in `old` is a connection that was deleted, disabled,
	// or re-pointed at another hub: its dialer must die.
	stop = make([]*dialer, 0, len(old))
	for _, d := range old {
		stop = append(stop, d)
	}
	m.mu.Unlock()

	for _, d := range stop {
		d.stop()
	}
	for _, d := range start {
		d.start()
	}

	// Peering dialers (#46), reconciled with the same rules: reuse the live
	// dialer when nothing it dials with has changed (a rename must not drop
	// the channel), stop outside m.mu, start after. A role that is not hub
	// leaves the set empty — every old dialer dies.
	m.mu.Lock()
	oldp := m.peerDial
	m.peerDial = map[int64]*peerDialer{}
	var pstart []*peerDialer
	// Links whose secret read failed keep their running dialer untouched
	// (see keepLive above): move them out of oldp so the teardown below
	// cannot touch them. A link with no live dialer stays skipped — that
	// one really cannot dial.
	for id, d := range oldp {
		if keepLive[id] {
			delete(oldp, id)
			m.peerDial[id] = d
		}
	}
	for _, sp := range peerSpecs {
		if d, ok := oldp[sp.link.ID]; ok && d.sameLink(sp.link, sp.token) {
			delete(oldp, sp.link.ID)
			m.peerDial[sp.link.ID] = d
			continue
		}
		d := newPeerDialer(m.db, sp.link, sp.token, m.opts, m)
		m.peerDial[sp.link.ID] = d
		pstart = append(pstart, d)
	}
	pstop := make([]*peerDialer, 0, len(oldp))
	for _, d := range oldp {
		pstop = append(pstop, d)
	}
	m.mu.Unlock()
	for _, d := range pstop {
		d.stop()
	}
	for _, d := range pstart {
		d.start()
	}
	return nil
}

// refreshSpokeSlug publishes a connection's current slug onto its live
// spoke state. The slug is the namespace every materialized name carries,
// but the snapshot is taken at handshake — a kept-alive dialer (Reload's
// sameDial reuse) never refreshes it on its own, so a label edit that moved
// the slug would otherwise keep materializing under the stale namespace
// until the channel dropped. mutateSpokes is CAS-based: safe to call under
// m.mu or out of it.
func (m *Manager) refreshSpokeSlug(connID int64, slug string) {
	m.mutateSpokes(func(s map[int64]*spokeState) {
		st, ok := s[connID]
		if !ok || st.slug == slug {
			return
		}
		cp := *st
		cp.slug = slug
		s[connID] = &cp
	})
}

// ConnStop stops one tracked dialer and forgets it. The delete path calls it
// when the reconcile FAILED: the reconcile would have stopped the dialer,
// so without this an orphaned goroutine keeps dialing a deleted connection —
// and would re-materialize rows the purge after it just deleted. Safe for
// an unknown id. Stops outside m.mu — Reload's locking rule.
func (m *Manager) ConnStop(connID int64) {
	m.mu.Lock()
	d, ok := m.dialers[connID]
	if ok {
		delete(m.dialers, connID)
	}
	m.mu.Unlock()
	if ok {
		d.stop()
	}
}

// ConnRemoved tears down a deleted hub connection's materialized rows (its
// dialer is gone, so nothing will re-materialize them) and its federated
// groups in the <slug>/ namespace (the frame-time prune can never run again).
// The slug must come from the caller: the hub_connections row is already
// deleted here, so the store can no longer answer it. Spoke-role only, for
// the same reason PeerRemoved is hub-role only: the synthetic rows a spoke
// materializes are the only ones keyed by a connection id.
func (m *Manager) ConnRemoved(connID int64, slug string) {
	if m.currentRole() != store.FedRoleSpoke {
		return
	}
	m.mat.connRemoved(connID, slug)
	// The notice cache rides the same teardown: the dialer is gone, so no
	// future frame will ever clear those rows (#51).
	if err := store.DeleteHubNoticesForConn(m.db, connID); err != nil {
		m.opts.Log.Printf("fed: notices cache teardown (conn %d): %v", connID, err)
	}
}

// Close stops the spoke dialer and every live hub channel (process
// shutdown: http.Server.Shutdown does not wait for hijacked connections,
// so the hub's sockets are ours to close), then aborts served tunnel
// requests and waits briefly for them to unwind. It also retires the
// peer-event worker (ticket #39): before this, m.events was never closed —
// the worker goroutine leaked, its post-Close PeerByID/InsertAudit work
// raced store teardown, and a Reload after Close started unstoppable
// dialers.
func (m *Manager) Close() {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.closed = true

	// The notices push loop must not outlive the channels it pushes to:
	// cancel any pending debounce/retry arm NOW, before the teardown below
	// (a late fire would read the DB and re-arm an unbounded retry loop
	// against a closed store).
	m.notifs.stop()
	// The catalog loop has the identical debounce+retry design and the same
	// post-Close hazard (#51 review): stop it too.
	m.cats.stop()

	m.mu.Lock()
	ds := m.dialers
	m.dialers = map[int64]*dialer{}
	pds := m.peerDial
	m.peerDial = map[int64]*peerDialer{}
	m.mu.Unlock()
	for _, d := range ds {
		d.stop() // outside m.mu — see Reload's locking rule
	}
	for _, d := range pds {
		d.stop() // peering dialers (#46): same rule, same reason
	}
	// CloseAllAndWait, not fire-and-forget CloseAll (scan-2 #36): a pump
	// mid-onCatalog must have EXITED before Close returns, or its
	// materialization writes race the shutdown teardown (sql.DB.Close then
	// waits on in-use conns and the log fills with after-close errors).
	// Bounded by quiesceWait, lock-safe here — same guarantee Reload's
	// role transition already demands.
	m.hub.CloseAllAndWait("shutdown")
	// Peering channels (#46): same quiesce rule — a pump mid-onPeerCatalog
	// must have exited before Close returns, or its materialization writes
	// race the shutdown teardown.
	m.closePeerLinksAndWait("shutdown")

	// Served tunnel requests: their sockets are gone, so their work is
	// pointless — cancel and give them a bounded moment to drain.
	m.mu.Lock()
	m.servedShutdown = true
	for _, cancel := range m.served {
		cancel()
	}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.servedWg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		m.opts.Log.Printf("fed: close: served requests still running after 5s")
	}

	// Peer-event worker: close the queue (senders are locked out by
	// eventMu, so no send-on-closed panic) and give the worker a bounded
	// moment to finish its last event — its DB writes are individually
	// bounded (busy_timeout), we just must not let them outlive Close.
	m.eventMu.Lock()
	if !m.eventsClosed {
		m.eventsClosed = true
		close(m.events)
	}
	m.eventMu.Unlock()
	select {
	case <-m.eventsDone:
	case <-time.After(6 * time.Second):
		m.opts.Log.Printf("fed: close: peer-event worker still busy after 6s")
	}
}

// Hub exposes the live-peer registry (task 3 routing + Servers page).
func (m *Manager) Hub() *Hub { return m.hub }

// Role reports the reconciled federation role (the API layer's role-
// dependent stats payloads key on it). A manager that has never re-read
// settings behaves as standalone (the stored default).
func (m *Manager) Role() string {
	if r := m.currentRole(); r != "" {
		return r
	}
	return store.FedRoleStandalone
}

// IsHub answers proxy.FedTransport: only the hub's usage_log is the
// fairness ledger, so only hub-side synthetic-backend traffic earns the
// 'consumed' stamp (a spoke's local consumption is identified by the
// backend scheme in the stats query instead).
func (m *Manager) IsHub() bool { return m.currentRole() == store.FedRoleHub }

// InflightLimit reports the effective per-channel in-flight cap this
// manager hands its Conns: the RELAY_PEER_MAX_INFLIGHT override when set,
// the compile-time MaxInflight otherwise (#135 — the perf page draws "how
// much routing capacity is free" and must draw the ceiling the channels
// actually run, not the constant a configured override replaced).
func (m *Manager) InflightLimit() int {
	if m.opts.PeerInflight > 0 {
		return m.opts.PeerInflight
	}
	return MaxInflight
}

// Online / Peers / Send delegate to the hub registry, so callers (task 3,
// the API layer) only ever touch the Manager.
func (m *Manager) Online(peerID int64) bool         { return m.hub.Online(peerID) }
func (m *Manager) Peers() []PeerInfo                { return m.hub.Peers() }
func (m *Manager) Send(peerID int64, f Frame) error { return m.hub.Send(peerID, f) }

// PeerRTTSamples copies out the hub's pong-RTT ring (ticket #54 link
// latency): samples at or after since, per peer id, oldest→newest. The
// perf endpoint folds them into its bucket axis; a peer with no samples
// simply has no entry (chart gap, never a zero).
func (m *Manager) PeerRTTSamples(since time.Time) map[int64][]RTTSample {
	return m.hub.rtts.snapshotSince(since)
}

// RecordPeerRTT appends one link-latency sample for a peer. Production
// feeds the ring through the live channel's pong hook (see Hub.ServeConn's
// opts.RTT); this exported path exists for tests and diagnostics that must
// seed the ring without a socket.
func (m *Manager) RecordPeerRTT(peerID int64, at time.Time, d time.Duration) {
	m.hub.rtts.record(peerID, at.UTC(), d)
}

// KickPeer drops a peer's live channel (disable/rotate/delete on the
// peer endpoints route through here).
func (m *Manager) KickPeer(peerID int64, reason string) { m.hub.Kick(peerID, reason) }

// PeerRemoved tears down a deleted peer's materialized rows (backend +
// models) and stops relaying its catalog. The live channel is the API
// layer's kick to drop; this is the bookkeeping.
//
// Hub-role only: a spoke's local peers.id space and the origin ids stamped
// on materialized rows (hub frames) are independent namespaces, so on a
// spoke a local peer delete would wipe rows belonging to an unrelated
// origin. A spoke materializes nothing keyed by its own peer table — there
// is nothing here it should legitimately remove.
func (m *Manager) PeerRemoved(peerID int64) {
	if m.currentRole() != store.FedRoleHub {
		return
	}
	m.mat.removePeer(peerID)
	m.cats.set(peerID, nil)
	m.cats.changed()
}

// CatalogChanged is the API-layer hook: model fed_visibility/enabled,
// backend-enabled and spoke group edits all re-trigger the (debounced)
// catalog push. No-op cost on a standalone relay (no channels to push to).
func (m *Manager) CatalogChanged() { m.cats.changed() }

// PeerLinkShareChanged is the API-layer hook for a link's share-list edit
// (ticket #46): the partner must see the new set immediately, so this
// pushes straight at that one link (the general debounced push only
// covers spokes). Offline link: the push is a no-op — the channel-up hook
// re-pushes the current list when it returns.
func (m *Manager) PeerLinkShareChanged(linkID int64) { m.cats.peerLinkChanged(linkID) }

// PeerLinkRemoved tears down everything a deleted peering link owned:
// the materialized rows (nothing will re-materialize them), the partner's
// <slug>/ federated groups (the slug must come from the caller — the link
// row is already gone), and the relay cache (our spokes stop seeing the
// partner's catalog on the next push). The live channel is the API layer's
// kick to drop.
func (m *Manager) PeerLinkRemoved(linkID int64, slug string) {
	m.mat.linkRemoved(linkID, slug)
	m.cats.linkDied(linkID)
	m.cats.changed()
}

// NoticesChanged is the API-layer hook for the notice surface (ticket #51):
// a create/update/delete on this hub, or the expiry sweep retiring a row,
// re-triggers the (debounced) full-set push to every spoke. Hub-role only
// inside the push loop; a spoke calling it (its own admin edits) costs one
// role check and changes nothing — spoke notices never travel up.
func (m *Manager) NoticesChanged() { m.notifs.changed() }

// ServeHub is the connect-route body behind PeerAuth: role gate + WS
// handshake + registry (see Hub.ServeConn).
func (m *Manager) ServeHub(w http.ResponseWriter, r *http.Request, p *store.Peer) {
	m.hub.ServeConn(w, r, p)
}

// currentRole reports the reconciled federation role. Lock-free on
// purpose: the hub fires registry events under h.mu, and a role read that
// took m.mu there would invert the m.mu→hub.mu order Reload uses.
func (m *Manager) currentRole() string {
	if p := m.roleVal.Load(); p != nil {
		return *p
	}
	return ""
}

// loadSpokes returns the current immutable spoke snapshot (lock-free).
func (m *Manager) loadSpokes() map[int64]*spokeState {
	if p := m.spokes.Load(); p != nil {
		return *p
	}
	return map[int64]*spokeState{}
}

// mutateSpokes copy-modifies-swaps the spoke snapshot under spokeMu. The
// mutator runs on a fresh copy so concurrent readers never see a torn map.
func (m *Manager) mutateSpokes(fn func(map[int64]*spokeState)) {
	m.spokeMu.Lock()
	defer m.spokeMu.Unlock()
	cur := m.loadSpokes()
	next := make(map[int64]*spokeState, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	fn(next)
	m.spokes.Store(&next)
}

// setSpokeConn publishes one connection's live channel together with the hub
// identity its handshake produced and the slug its names are built from (the
// dialer reads hello_ack before the pumps run).
func (m *Manager) setSpokeConn(connID int64, c *Conn, hubName, hubVersion, slug string) {
	m.mutateSpokes(func(s map[int64]*spokeState) {
		s[connID] = &spokeState{connID: connID, conn: c, name: hubName, version: hubVersion, slug: slug}
	})
	// Version awareness (plan 2026-11-25-version-awareness): a hub newer
	// than this spoke means THIS server is the old one — error line for
	// the operator (the dashboard mirrors it as the red banner for all
	// users). An older hub is just a note on the Federation page.
	switch st := version.State(m.opts.Version, hubVersion); st {
	case version.Newer:
		m.opts.Log.Printf("VERSION WARNING: hub %q runs %s, newer than this server (%s) - update this relay", hubName, hubVersion, m.opts.Version)
	case version.Older:
		m.opts.Log.Printf("fed: hub %q runs %s, older than this server (%s)", hubName, hubVersion, m.opts.Version)
	}
	if err := store.InsertAudit(m.db, store.AuditSystem, "fed.hub.connect", hubName, "version="+hubVersion); err != nil {
		m.opts.Log.Printf("AUDIT: fed.hub.connect: %v", err)
	}
}

// VersionWarnings reports the version mismatches on this instance's live
// federation channels: connected spokes (hub side) or every connected hub
// (spoke side). Empty on a standalone box or when every version matches (or
// is unorderable). kind is "spoke" or "hub"; state is older|newer relative
// to THIS build.
func (m *Manager) VersionWarnings() []version.Warn {
	switch m.currentRole() {
	case store.FedRoleHub:
		return m.hub.VersionWarnings()
	case store.FedRoleSpoke:
		var out []version.Warn
		for _, st := range m.loadSpokes() {
			if st.conn == nil || st.conn.Closed() {
				continue
			}
			if s := version.State(m.opts.Version, st.version); s == version.Older || s == version.Newer {
				out = append(out, version.Warn{Name: st.name, Kind: "hub", Version: st.version, State: s})
			}
		}
		return out
	}
	return nil
}

// clearSpokeConn drops one connection's entry only if it still names c (a
// replaced channel must not be evicted by the old one's exit).
func (m *Manager) clearSpokeConn(connID int64, c *Conn) {
	removed := false
	m.mutateSpokes(func(s map[int64]*spokeState) {
		if st, ok := s[connID]; ok && st.conn == c {
			delete(s, connID)
			removed = true
		}
	})
	if removed {
		// Audit: the channel died (the dialer reconnects with backoff).
		if err := store.InsertAudit(m.db, store.AuditSystem, "fed.hub.disconnect", "hub", ""); err != nil {
			m.opts.Log.Printf("AUDIT: fed.hub.disconnect: %v", err)
		}
	}
}

// ConnStatus reports one connection's spoke-side channel for the admin UI:
// whether a live channel to that hub exists and the hub's hello_ack identity
// (empty strings when disconnected or before the identity was recorded).
func (m *Manager) ConnStatus(connID int64) (connected bool, hubName, hubVersion string) {
	st := m.loadSpokes()[connID]
	if st == nil || st.conn == nil || st.conn.Closed() {
		return false, "", ""
	}
	return true, st.name, st.version
}

// spokeConnFor reports one connection's live channel (nil when disconnected).
// connID 0 is the pre-#24 shape (a synthetic row whose URL names no
// connection): any live channel will do, which is exactly the old behavior.
func (m *Manager) spokeConnFor(connID int64) *Conn {
	if connID == 0 {
		return m.spokeConn()
	}
	if st := m.loadSpokes()[connID]; st != nil {
		return st.conn
	}
	return nil
}

// spokeSlug reports the slug a connection's materialized names are built from
// ("" when the connection has no live channel yet — the dialer re-derives it
// from the store on connect).
func (m *Manager) spokeSlug(connID int64) string {
	if st := m.loadSpokes()[connID]; st != nil {
		return st.slug
	}
	return ""
}

// SpokeStatus reports the PRIMARY live channel (the lowest connection id —
// the row the legacy single-hub settings API mirrors) for the admin UI.
// Lock-free and DB-free on purpose: a failed settings read must never make a
// healthy channel look disconnected (see the reload-storm triage test).
// Per-connection status rides the connection list instead.
func (m *Manager) SpokeStatus() (connected bool, hubName, hubVersion string) {
	var best *spokeState
	for _, st := range m.loadSpokes() {
		if st.conn == nil || st.conn.Closed() {
			continue
		}
		if best == nil || st.connID < best.connID {
			best = st
		}
	}
	if best == nil {
		return false, "", ""
	}
	return true, best.name, best.version
}

// spokeConn reports any live spoke channel (the pre-#24 single-hub callers:
// a relay that dials one hub). nil when none is live.
func (m *Manager) spokeConn() *Conn {
	for _, st := range m.loadSpokes() {
		if st.conn != nil && !st.conn.Closed() {
			return st.conn
		}
	}
	return nil
}

// peerEvent is the hub registry's connect/die hook: propagate liveness to
// the other spokes (StatusFrame), flip the local synthetic backend, and
// schedule the catalog re-push so relayed entries appear/vanish everywhere.
//
// It runs UNDER the hub registry lock (so online/offline events deliver in
// registry order — an old channel's offline must never land after the new
// channel's online). Nothing expensive may run there: the synthetic flip is
// a DB write (busy_timeout up to 5 s) and the registry lock gates every
// other peer's connect and disconnect for its duration. So the hook only
// enqueues — the buffered channel preserves registry order — and the
// worker does the work off the lock.
func (m *Manager) peerEvent(peerID int64, online bool) {
	if m.currentRole() != store.FedRoleHub {
		return
	}
	// Read-side lock: Close flips eventsClosed + closes m.events under the
	// write lock, so holding RLock here makes send-after-close impossible.
	// Leaf lock (nothing taken inside), so it cannot invert with h.mu.
	m.eventMu.RLock()
	defer m.eventMu.RUnlock()
	if m.eventsClosed {
		return // manager closing: the channel this event describes is gone
	}
	select {
	case m.events <- peerEventMsg{peerID: peerID, online: online}:
	default:
		// Pathological: a full queue means the worker is wedged (DB stall).
		// Drop with a loud log rather than stall the registry; the next
		// event re-syncs the peer's state anyway.
		m.opts.Log.Printf("fed: peer event queue full: dropping peer %d online=%v", peerID, online)
	}
}

// runPeerEvents drains the registry event queue in order, outside h.mu.
// One worker keeps events ordered (an offline must not overtake the online
// that follows it). Each event may block on DB writes and on Conn.Send
// (a stalled peer's full write queue, up to WriteTimeout) — safe here,
// nothing on the registry path waits for this worker.
func (m *Manager) runPeerEvents() {
	defer close(m.eventsDone)
	for ev := range m.events {
		if m.currentRole() != store.FedRoleHub {
			continue // role moved while the event was queued
		}
		if ev.peerID < 0 {
			// Peering link liveness (#46): tell every spoke that the
			// partner catalog it relays went up/down (Status frames carry
			// the negative id; the spoke flips peer://c<conn>.p<link>).
			// The local flip + relay-cache update already ran on the
			// attach/death path, so this worker only broadcasts.
			for _, p := range m.hub.Peers() {
				if err := m.hub.Send(p.PeerID, &Status{T: TStatus, PeerID: ev.peerID, Online: ev.online}); err != nil {
					m.opts.Log.Printf("fed peering: status link %d online=%v → peer %d: %v", ev.peerID, ev.online, p.PeerID, err)
				}
			}
			continue
		}
		// Audit trail (plan 2026-11-25-audit-log-v1): machine-channel
		// events carry actor=system; the version rides the connect line.
		action, ver := "fed.peer.disconnect", ""
		if ev.online {
			action = "fed.peer.connect"
			for _, p := range m.hub.Peers() {
				if p.PeerID == ev.peerID {
					ver = p.Version
				}
			}
		}
		if name, err := store.PeerByID(m.db, ev.peerID); err == nil {
			if err := store.InsertAudit(m.db, store.AuditSystem, action, name.Name, "version="+ver); err != nil {
				m.opts.Log.Printf("AUDIT: %s: %v", action, err)
			}
		}
		m.mat.setPeerOnline(ev.peerID, ev.online)
		if !ev.online {
			// A dead peer's catalog stops being relayed; it re-sends on connect.
			m.cats.set(ev.peerID, nil)
		} else {
			// Channel-up resync (ticket #51): the new spoke has no notice
			// cache yet (or an outdated one from before its outage) — the
			// debounced full-set push lands the hub's current truth. This
			// is the ONLY resync trigger the notice channel needs: the
			// push is set-sync, so nothing can drift between events.
			m.notifs.changed()
		}
		for _, p := range m.hub.Peers() {
			if p.PeerID == ev.peerID {
				continue
			}
			if err := m.hub.Send(p.PeerID, &Status{T: TStatus, PeerID: ev.peerID, Online: ev.online}); err != nil {
				m.opts.Log.Printf("fed: status peer %d online=%v → peer %d: %v", ev.peerID, ev.online, p.PeerID, err)
			}
		}
		m.cats.changed()
	}
}

// SyntheticOnline answers the health cache for a synthetic backend: the
// channel IS the health. peer:// on the hub consults the registry; on a spoke
// every materialized row rides the hub connection named in its base_url
// (hub://c<conn> or peer://c<conn>.<peer>) — a dead channel disables only its
// own rows, the other hubs stay reachable.
func (m *Manager) SyntheticOnline(b store.Backend) bool {
	ref, ok := store.ParseSynthetic(b.BaseURL)
	if !ok {
		return true
	}
	if ref.LinkID != 0 {
		// Peering link row (#46): the link channel IS the health. On a
		// spoke the relayed partner catalog rides the hub connection
		// named in its URL.
		if m.currentRole() == store.FedRoleHub {
			return m.PeerLinkOnline(ref.LinkID)
		}
		c := m.spokeConnFor(ref.ConnID)
		return c != nil && !c.Closed()
	}
	if m.currentRole() == store.FedRoleHub {
		return m.hub.Online(ref.PeerID)
	}
	c := m.spokeConnFor(ref.ConnID)
	return c != nil && !c.Closed()
}
