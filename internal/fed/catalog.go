// Catalog sync (plan 2026-11-22-relay-federation, task 3).
//
// Spoke → hub: one catalog frame with the spoke's fed_visibility='all'
// models ('allowlist' shares nobody on a spoke — its allowlist would name
// the spoke's own peer table, which a spoke does not have).
//
// Hub → spoke: a sequence of catalog frames, one per ORIGIN: relayed spoke
// entries first (Origin=<peer id>), then the hub's own frame (Origin=0)
// carrying its SharedWithPeer-filtered models plus the federated groups —
// last, so group member names already map when the group frame lands.
//
// Re-push is debounced (~500 ms): a burst of admin edits (model toggles,
// group edits) lands as one push per side, not one per write.
package fed

import (
	"database/sql"
	"sync"
	"time"

	"llm-relay/internal/store"
)

// catalogCtl owns the hub-side in-memory copy of every spoke's catalog (the
// relay source for other spokes) and the debounced push loop for both sides.
type catalogCtl struct {
	db       *sql.DB
	mgr      *Manager
	debounce time.Duration

	mu    sync.Mutex
	spoke map[int64][]CatalogModel // hub side: last catalog per peer
	// link (ticket #46): the last share catalog learned over each live
	// peering link — the relay source for re-advertising the partner's
	// models down this hub's own spoke channels (negative Origin frames).
	link  map[int64][]CatalogModel
	timer *time.Timer
	// timerGen counts debounce arms: a fired callback may clear cc.timer
	// only if it still owns the current arm (see fire). Guarded by mu.
	timerGen uint64
	// retry is the current failure-backoff delay (0 = no streak): consecutive
	// failed pushes double it up to pushRetryMax, a fully delivered push
	// clears it (see rearmAfterFailure). Guarded by mu.
	retry time.Duration
	// sendBudget bounds one peer's queue wait per send (see pushSendBudget).
	// A field, not just the const, so a test can shrink it (the noticesCtl
	// precedent: set before any push starts, so the go statement orders the
	// write before the push goroutine's read). It is what bounds stop()'s
	// pushMu wait: EVERY send under pushMu — hub and spoke side alike —
	// goes through SendTimeout with it.
	sendBudget time.Duration
	// stopped is set by stop() (Manager.Close): the debounce/retry loop must
	// not fire after shutdown — a late pushAll reads the DB (hubPushData /
	// SpokePublishReport) against a store main closes right after Close
	// returns, and rearmAfterFailure would re-arm the loop past shutdown
	// (#51 review: the same guard noticesCtl got). Guarded by mu.
	stopped bool

	// pushMu serializes push runs: two interleaved pushAll bodies (the
	// debounce timer, the dialer's post-connect push) could otherwise
	// deliver frames out of order — a stale snapshot landing after a
	// fresh one. A change that lands mid-push re-arms the debounce timer,
	// whose push queues behind the running one and reads fresh data.
	pushMu sync.Mutex
}

func newCatalogCtl(mgr *Manager) *catalogCtl {
	return &catalogCtl{db: mgr.db, mgr: mgr,
		debounce: mgr.opts.CatalogDebounce, spoke: map[int64][]CatalogModel{},
		link:       map[int64][]CatalogModel{},
		sendBudget: pushSendBudget}
}

// stop cancels any pending debounce/retry arm and refuses every later one
// (changedAfter, fire and pushAll all respect it). Manager.Close calls it:
// a timer armed just before Close must not fire afterwards — its pushAll
// would read the DB (hubPushData / SpokePublishReport) against the store main
// closes right after Close returns, and a failed push would re-arm the loop
// for the remaining life of the process. Same contract as noticesCtl.stop.
func (cc *catalogCtl) stop() {
	cc.mu.Lock()
	cc.stopped = true
	if cc.timer != nil {
		cc.timer.Stop()
		cc.timer = nil
	}
	cc.timerGen++ // any in-flight fire() no longer owns the arm
	cc.mu.Unlock()
	// Wait out a push that already passed the stopped check (the R7 residual
	// noticesCtl.stop closes): it may still be inside hubPushData /
	// SpokePublishReport / a Send, and main closes the sql.DB the moment Close
	// returns. pushAll holds pushMu for its whole run and only takes cc.mu
	// briefly, so acquiring it here waits for exactly that push. Bounded:
	// Close runs stop() BEFORE hub.CloseAllAndWait, so nothing kills a Conn
	// while this waits — the bound is the sends themselves, and EVERY send
	// under pushMu (hub side via pushHubCatalog, spoke side via
	// sendSpokeCatalog) is a SendTimeout(cc.sendBudget), never a bare
	// Hub.Send. No lock inversion: stop never holds cc.mu while acquiring
	// pushMu, and pushAll's order is pushMu → cc.mu.
	cc.pushMu.Lock()
	cc.pushMu.Unlock()
}

// spokeCatalog records (or clears, on nil) what a peer advertises.
func (cc *catalogCtl) set(peerID int64, models []CatalogModel) {
	cc.mu.Lock()
	if models == nil {
		delete(cc.spoke, peerID)
	} else {
		cc.spoke[peerID] = models
	}
	cc.mu.Unlock()
}

// setLink records (or clears, on nil) what a peering link advertises
// (ticket #46). The cached set is the relay source for this hub's own
// spokes; clearing on channel death is what makes the offline partner
// disappear from the relayed view (its materialized rows go disabled and
// the relay frame stops flowing — offline at origin, no detour routing).
func (cc *catalogCtl) setLink(linkID int64, models []CatalogModel) {
	cc.mu.Lock()
	if models == nil {
		delete(cc.link, linkID)
	} else {
		cc.link[linkID] = models
	}
	cc.mu.Unlock()
}

// linkDied drops a link's relayed catalog when its channel dies.
func (cc *catalogCtl) linkDied(linkID int64) { cc.setLink(linkID, nil) }

// peerLinkChanged schedules the debounced push that (re)advertises THIS
// hub's share list to one partner link (channel-up, or a share-list edit).
func (cc *catalogCtl) peerLinkChanged(linkID int64) {
	cc.pushPeerLink(linkID)
}

// pushPeerLink sends this link its share list (models + groups, local
// rows only — the depth cap by construction: the share query cannot
// return synthetic rows, so link-learned models are NEVER re-advertised).
func (cc *catalogCtl) pushPeerLink(linkID int64) {
	cc.pushMu.Lock()
	defer cc.pushMu.Unlock()
	cc.pushPeerLinkLocked(linkID)
}

func (cc *catalogCtl) pushPeerLinkLocked(linkID int64) bool {
	conn := cc.mgr.peerLinkConn(linkID)
	if conn == nil || conn.Closed() {
		return false
	}
	models, err := store.PeerLinkShareModels(cc.db, linkID)
	if err != nil {
		cc.mgr.opts.Log.Printf("fed peering: share list for link %d: %v", linkID, err)
		return false
	}
	groups, err := store.PeerLinkShareGroups(cc.db, linkID)
	if err != nil {
		cc.mgr.opts.Log.Printf("fed peering: share groups for link %d: %v", linkID, err)
		return false
	}
	frame := &Catalog{T: TCatalog, Models: catalogModels(models, nil),
		Groups: peerLinkGroups(groups)}
	if err := conn.SendTimeout(frame, cc.sendBudget); err != nil {
		cc.mgr.opts.Log.Printf("fed peering: share push → link %d: %v", linkID, err)
		return false
	}
	return true
}

// peerLinkGroups converts the share-list group rows to the wire shape
// (members by name; ids never cross the wire).
func peerLinkGroups(groups []store.CatalogGroup) []CatalogGroup {
	out := []CatalogGroup{}
	for _, g := range groups {
		members := make([]CatalogGroupMember, 0, len(g.Members))
		for _, mem := range g.Members {
			members = append(members, CatalogGroupMember{ModelName: mem.ModelName, Weight: mem.Weight})
		}
		out = append(out, CatalogGroup{Name: g.Name, Members: members})
	}
	return out
}

// others returns the relay sources for one destination's push: every
// OTHER spoke's catalog (keyed by its positive peer id) plus every live
// peering link's share catalog keyed by NEGATIVE id (-linkID, ticket #46
// — the band no spoke id occupies). A receiving spoke materializes the
// negative-origin frames on peer://c<conn>.p<link>: the hub's spokes see
// the partner's models (family access); the depth cap lives on the LINK
// side (pushPeerLink only ever reads local rows), so partner rows can
// never hop from one link to another.
func (cc *catalogCtl) others(except int64) map[int64][]CatalogModel {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	out := make(map[int64][]CatalogModel, len(cc.spoke)+len(cc.link))
	for id, m := range cc.spoke {
		if id != except {
			out[id] = m
		}
	}
	for id, m := range cc.link {
		out[-id] = m
	}
	return out
}

// changed schedules a debounced re-push (the FedController hook: model
// fed_visibility/enabled, backend-enabled and spoke group edits all route
// here through the API layer).
func (cc *catalogCtl) changed() { cc.changedAfter(cc.debounce) }

// changedAfter arms the debounce push d from now (changed() = the ordinary
// edit-coalescing interval; rearmAfterFailure uses a longer one while a
// failure streak is being backed off).
func (cc *catalogCtl) changedAfter(d time.Duration) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.stopped {
		return // Manager.Close stopped the loop: nothing left to push to
	}
	if cc.timer != nil {
		cc.timer.Stop()
	}
	cc.timerGen++
	gen := cc.timerGen
	cc.timer = time.AfterFunc(d, func() { cc.fire(gen) })
}

// fire is the debounce callback. It clears cc.timer only when its own arm
// is still the current one (scan-2 #27): Timer.Stop returns false once the
// callback has STARTED, so a changed() landing in that window has already
// installed a newer arm — clearing cc.timer unconditionally would orphan
// it (it fires later, untracked and unstoppable, and every following change
// loses its coalescing until it does). The generation is captured by value
// (a captured timer pointer would itself race the assignment). The push
// runs either way: every push reads fresh data under pushMu, so a stale
// callback costs at most one extra push, never correctness.
func (cc *catalogCtl) fire(gen uint64) {
	cc.mu.Lock()
	if cc.timerGen == gen {
		cc.timer = nil
	}
	stopped := cc.stopped
	cc.mu.Unlock()
	if stopped {
		return
	}
	cc.pushAll()
}

// pushAll re-pushes the catalog to every live channel: the hub rebuilds the
// merged catalog per peer, a spoke re-sends its own. Serialized on pushMu
// (see the field comment): concurrent triggers — the debounce timer, the
// dialer's post-connect push — never interleave frames. A push that could
// not deliver everything re-arms the debounce (rearmAfterFailure) so the
// miss self-heals without waiting for an unrelated edit.
func (cc *catalogCtl) pushAll() {
	cc.pushMu.Lock()
	defer cc.pushMu.Unlock()
	cc.mu.Lock()
	stopped := cc.stopped
	cc.mu.Unlock()
	if stopped {
		return // Manager.Close ran: any later push is post-shutdown work
	}
	switch cc.mgr.currentRole() {
	case store.FedRoleHub:
		peers := cc.mgr.hub.Peers()
		if len(peers) == 0 {
			cc.pushSucceeded() // nothing failed: end any failure streak
			return
		}
		// Per-push hoist (ticket #39): the relay origins' owner names and
		// global names depend on the ORIGIN, not the destination peer, and
		// the hub's group list is fully peer-independent. Recomputing them
		// inside every destination's push was a quadratic DB fan-out per
		// push (peers × origins owner lookups + one group-list query per
		// peer); one N-peer push now costs O(N) queries total.
		pre := cc.hubPushData()
		failed := !pre.groupsOK || !pre.adminOK // each logged once at hubPushData
		for _, p := range peers {
			if !cc.pushHubCatalog(p.PeerID, pre) {
				failed = true
			}
		}
		if failed {
			cc.rearmAfterFailure()
		} else {
			cc.pushSucceeded()
		}
	case store.FedRoleSpoke:
		if !cc.pushSpokeLocked() {
			cc.rearmAfterFailure()
		} else {
			cc.pushSucceeded()
		}
	}
}

// rearmAfterFailure re-schedules a retry after a push that could not deliver
// everything (a groups/models read failed, a Send failed or timed out):
// without this the receivers keep the previous catalog until some UNRELATED
// change triggers a push — and a transient DB blip or a briefly stalled peer
// would leave the catalog wrong forever. A persistent failure must not turn
// the edit-coalescing interval into a permanent retry cadence (a lasting
// groups-read error would mean ~2 full pushes per second, every push paying
// its full query fan-out): consecutive failures double the delay from the
// debounce up to pushRetryMax; pushSucceeded clears the streak, so the next
// isolated failure starts coalescing at the debounce again.
func (cc *catalogCtl) rearmAfterFailure() {
	cc.mu.Lock()
	delay := cc.debounce
	if cc.retry > delay {
		delay = cc.retry
	}
	cc.retry = min(delay*2, pushRetryMax)
	cc.mu.Unlock()
	cc.changedAfter(delay)
}

// pushSucceeded ends the failure streak after a push that delivered
// everything (see rearmAfterFailure).
func (cc *catalogCtl) pushSucceeded() {
	cc.mu.Lock()
	cc.retry = 0
	cc.mu.Unlock()
}

// hubPushData is the per-push hoisted read set for the hub side (see
// pushAll). A failed groups read is remembered (groupsOK=false) rather than
// retried per peer: pushHubCatalog then skips the hub's own frame for every
// peer — the abort-the-frame rule (a half-built frame would make the spoke
// prune every federated group), decided once instead of N times.
type hubPushData struct {
	owners   map[int64]string
	globals  map[int64]relayGlobals
	groups   []store.CatalogGroup
	groupsOK bool
	// admin (ticket #116): the hub admin's per-row control flags for every
	// materialized row, keyed by relay origin and lookup name — the relay
	// filter's switch (enabled / fed_visibility / peer allowlist). Read
	// ONCE per push here (pushes are debounced and rare; two queries beat a
	// cached map with two invalidation points), consulted per destination.
	// adminOK=false means the read failed: relaying unfiltered could leak a
	// withheld row, so the relay frames are skipped for this push (the
	// failure re-arm heals) while the hub's own frame — which never reads
	// these flags — still goes out.
	admin   map[int64]map[string]*store.FedRowAdmin
	adminOK bool
}

// relayGlobals is one relay origin's name maps for the GlobalName stamp
// (#215): the wire name → canonical name pair (PeerGlobalNames /
// LinkGlobalNames) PLUS the identity-keyed mirror (…ByUID) of the same
// rows. One origin's rows can carry the SAME wire name — #208 made two
// same-named entries of one frame materialize side by side (the alias
// yields to NULL, both rows keep fed_wire_name) — and a wire-only map
// collapses on exactly that shape: both keys land on one entry, so both
// relayed entries get the surviving row's canonical name and the
// destination upserts them onto ONE row. The origin's model identity
// (models.model_uid, #169) does not collide, so globalName prefers it
// whenever the frame entry carries one.
type relayGlobals struct {
	byWire map[string]string
	byUID  map[string]string
}

// globalName resolves one relayed frame entry to the hub's canonical name
// for its materialized row: the entry's IDENTITY first when it carries one
// (#215 — the only key that survives a same-wire pair), else the wire name
// exactly as before. A carried identity that MISSES the map deliberately
// does NOT fall back to the wire key: in the collision shape the wire key
// answers with the SIBLING's canonical name, which would re-create the
// collapse at the destination one entry at a time — worse than leaving the
// entry unstamped (the receiving spoke builds its own namespaced name, and
// the next push converges once the hub's row carries the identity, since
// every upsert refreshes models.model_uid from the frame).
func (g relayGlobals) globalName(mdl CatalogModel) (string, bool) {
	if mdl.ModelUID != "" {
		n, ok := g.byUID[mdl.ModelUID]
		return n, ok
	}
	n, ok := g.byWire[mdl.Name]
	return n, ok
}

func (cc *catalogCtl) hubPushData() hubPushData {
	pre := hubPushData{
		owners:  map[int64]string{},
		globals: map[int64]relayGlobals{},
	}
	cc.mu.Lock()
	origins := make([]int64, 0, len(cc.spoke)+len(cc.link))
	for origin := range cc.spoke {
		origins = append(origins, origin)
	}
	for linkID := range cc.link {
		origins = append(origins, -linkID)
	}
	cc.mu.Unlock()
	for _, origin := range origins {
		pre.owners[origin], pre.globals[origin] = cc.originNaming(origin)
	}
	groups, err := store.ListHubGroups(cc.db)
	if err != nil {
		cc.mgr.opts.Log.Printf("fed: hub group list: %v (own frame skipped for every peer this push)", err)
		pre.groupsOK = false
	} else {
		pre.groups, pre.groupsOK = groups, true
	}
	// #116: the borrowed-row admin flags for the relay filter (see the
	// hubPushData field comment for why one hoisted read beats a cache).
	admin, aerr := store.FedBorrowedAdmin(cc.db)
	if aerr != nil {
		cc.mgr.opts.Log.Printf("fed: borrowed-row admin flags: %v (relay frames skipped for every peer this push)", aerr)
		return pre
	}
	pre.admin, pre.adminOK = admin, true
	return pre
}

// originNaming computes one relay origin's (owner, globals) pair. A
// positive origin is a spoke: the owner segment is the hub-side peer-owner
// name (the spoke never sends its local usernames). A NEGATIVE origin is
// a peering link (ticket #46): NO owner segment — usernames never cross a
// link, and the partner slug is already inside the canonical names — and
// the globals come from the link's materialized rows (the hub is the
// naming authority for its spokes, links included).
//
// Both naming reads (#215: the wire-keyed map AND its identity-keyed
// mirror) succeed or fail together: a half-named origin would stamp some
// entries and leave others plain for one push, so either read failing
// relays WITHOUT globals under the established convention (the next push
// corrects), same as the single-read shape before.
func (cc *catalogCtl) originNaming(origin int64) (string, relayGlobals) {
	if origin < 0 {
		wire, werr := store.LinkGlobalNames(cc.db, -origin)
		uid, uerr := store.LinkGlobalNamesByUID(cc.db, -origin)
		if werr != nil || uerr != nil {
			cc.mgr.opts.Log.Printf("fed: relay global names for link %d: %v / %v (relaying without)",
				-origin, werr, uerr)
			return "", relayGlobals{}
		}
		return "", relayGlobals{byWire: wire, byUID: uid}
	}
	owner, oerr := cc.mgr.peerOwnerName(origin)
	if oerr != nil {
		// A real lookup failure (peer row gone, DB busy) must not hide
		// behind the ordinary ownerless case: the frame still goes out
		// two-segment, and the next push corrects — same convention as
		// the GlobalName read below.
		cc.mgr.opts.Log.Printf("fed: owner name for origin %d: %v (relaying ownerless)", origin, oerr)
	}
	wire, werr := store.PeerGlobalNames(cc.db, origin)
	uid, uerr := store.PeerGlobalNamesByUID(cc.db, origin)
	if werr != nil || uerr != nil {
		cc.mgr.opts.Log.Printf("fed: relay global names for origin %d: %v / %v (relaying without)",
			origin, werr, uerr)
		return owner, relayGlobals{}
	}
	return owner, relayGlobals{byWire: wire, byUID: uid}
}

// fillOrigin computes one snapshot entry lazily for an origin that landed
// mid-push (see pushHubCatalog). The maps are shared across the whole push
// (hubPushData is passed by value but holds references), so one fill serves
// every remaining destination. Same failure conventions as hubPushData:
// a lookup error relays ownerless/without-globals with a loud log, and the
// next push corrects.
func (cc *catalogCtl) fillOrigin(pre *hubPushData, origin int64) string {
	owner, globals := cc.originNaming(origin)
	pre.owners[origin] = owner
	pre.globals[origin] = globals
	return owner
}

// pushHubCatalog sends peer peerID its merged catalog: every other spoke's
// relayed entries (Origin=their id) first, then the hub's own frame with
// the groups last (see the file comment for the ordering rationale).
//
// ANY list failure aborts the whole push: a half-built frame (models
// without groups) would make the spoke prune every federated group,
// turning one transient query error into fleet-wide data loss.
//
// The owner names, global names and group list come from pre (computed
// once per push — ticket #39); only the genuinely peer-dependent reads
// (ListHubShareable, PeerSharedModelIDs) run per destination. It reports
// whether the peer's push delivered completely (a false feeds pushAll's
// re-arm).
func (cc *catalogCtl) pushHubCatalog(peerID int64, pre hubPushData) bool {
	// Bounded queue wait per frame (the #29 rule the notices push mirrors,
	// and the bound Manager.Close's stop-wait depends on): hub.Send →
	// Conn.Send blocks on the out queue with NO timer, so a slow-but-live
	// peer (frames still landing inside the per-frame write deadline, queue
	// never drains) parks this send indefinitely — holding pushMu from every
	// other destination, and parking stop() (which runs BEFORE
	// CloseAllAndWait) forever at shutdown. A timed-out or dropped send is
	// not data loss: the failure re-arm re-pushes the full catalog next
	// window.
	conn := cc.mgr.hub.connFor(peerID)
	if conn == nil {
		// Gone since the Peers() snapshot: a miss, not a success — the
		// re-arm ends once it leaves the registry (a reconnect re-pushes
		// via the channel-up hook).
		cc.mgr.opts.Log.Printf("fed: hub catalog → peer %d: channel gone", peerID)
		return false
	}
	ok := true
	// #116: with the admin-flag read failed, every relay frame this push
	// would send is unfiltered — and an unfiltered relay can leak a row the
	// admin withheld (off / disabled / foreign allowlist), the exact lie
	// this ticket exists to kill. Skip the relay frames (the failure re-arm
	// heals next push); the hub's own frame below does not read these flags
	// and still goes out.
	if !pre.adminOK {
		ok = false
	} else {
		for origin, models := range cc.others(peerID) {
			// Stamp each relayed model's Owner with the advertising peer's
			// hub-side owner name (ticket #24): the spoke sent no owner (its
			// local usernames stay home), and the namespaced name a receiving
			// spoke builds must describe the provider by the identity the HUB
			// knows — the peer registration owner. Echo ban: `others` already
			// excluded peerID's own catalog, so nothing a peer shares is echoed
			// back to it. GlobalName carries the hub's canonical name for the
			// row (hub-side global naming): the receiving spoke uses it verbatim
			// so the string — uniquify suffixes included — is identical on the
			// hub and on every spoke. Read from the materialized rows (the DB is
			// the naming authority); a frame that raced materialization relays
			// without it and the next push corrects.
			relayed := make([]CatalogModel, 0, len(models))
			// NOTE: the lookup flag must NOT be named `ok` — an earlier `owner,
			// ok :=` re-declared ok in the loop body (owner was new), shadowing
			// pushHubCatalog's accumulator, so a failed relay Send below wrote
			// to the dead inner copy and pushAll skipped the failure re-arm
			// (ocr #48-high).
			owner, known := pre.owners[origin]
			if !known {
				// The origin landed AFTER the snapshot (a catalog frame from a
				// peer that connected mid-push — cc.others is re-read per
				// destination, the snapshot is not): lazy-fill its entry with
				// the same reads so this frame carries proper attribution
				// instead of relaying the new spoke ownerless until the next
				// push (ticket #39 review).
				owner = cc.fillOrigin(&pre, origin)
			}
			globals := pre.globals[origin]
			flags := pre.admin[origin]
			for _, mdl := range models {
				mdl.Owner = owner
				gname := ""
				// Identity-first (#215): the wire-keyed map collapses a
				// same-wire pair onto one canonical name; the entry's own
				// model_uid resolves its OWN row whenever it carries one.
				if g, ok := globals.globalName(mdl); ok {
					mdl.GlobalName = g
					gname = g
				}
				// #116 relay filter: drop what the hub admin withholds from
				// THIS destination — row disabled, fed_visibility 'off', or
				// 'allowlist' without the destination peer. A frame entry
				// with no materialized row yet (raced materialization) has
				// no admin state to consult and relays as today; the next
				// push sees the row.
				if relayWithheldFor(flags, gname, mdl.Name, peerID) {
					continue
				}
				relayed = append(relayed, mdl)
			}
			// An all-withheld origin still sends its (empty) frame: a missing
			// frame reads as "no data" on the spoke (prune skipped) while []
			// legitimately prunes — and prune is what removes the borrowed
			// rows from the destination's catalog.
			//
			// A failed send ABANDONS the destination (scan-3 #138): a
			// timed-out send means the queue is full for at least
			// sendBudget, so every remaining frame to this peer — the
			// other origins AND the hub's own frame — would burn another
			// budget while pushMu head-of-line-blocks every other
			// destination and stop() waits. The drop is not data loss: the
			// failure re-arm re-pushes the full catalog next window.
			if err := conn.SendTimeout(&Catalog{T: TCatalog, Origin: origin, Models: relayed}, cc.sendBudget); err != nil {
				cc.mgr.opts.Log.Printf("fed: relay catalog origin %d → peer %d: %v (destination abandoned, re-push next window)", origin, peerID, err)
				return false
			}
		}
	}
	models, err := store.ListHubShareable(cc.db, peerID)
	if err != nil {
		cc.mgr.opts.Log.Printf("fed: hub shareable list for peer %d: %v", peerID, err)
		return false
	}
	if !pre.groupsOK {
		return false // logged once at hubPushData; a groups-less frame must not go out
	}
	vis, err := cc.groupVisibility(peerID)
	if err != nil {
		cc.mgr.opts.Log.Printf("fed: hub group visibility for peer %d: %v", peerID, err)
		return false
	}
	// The hub's own frame carries the #113 provider-health stamp (the hub
	// is the provider for its own models — same gate, same re-push).
	own := catalogModels(models, cc.mgr.publishGate())
	frame := &Catalog{T: TCatalog, Models: own,
		Groups: visibleGroups(pre.groups, peerID, vis)}
	if err := conn.SendTimeout(frame, cc.sendBudget); err != nil {
		cc.mgr.opts.Log.Printf("fed: hub catalog → peer %d: %v", peerID, err)
		return false
	}
	return ok
}

// relayWithheldFor resolves one relayed frame entry to its materialized
// row's admin flags and asks the shared verdict (FedRowAdmin.WithheldFor →
// store.fedBorrowVisible — one rule for relay, serve and forward). The
// canonical (global) name is tried first: it is what the hub's own naming
// authority stamped for this wire name; the plain frame name is the fallback
// for a frame that raced materialization (row still named plain). A miss on
// both means no row exists to withhold anything → relay as today.
func relayWithheldFor(flags map[string]*store.FedRowAdmin, canonical, plain string, destPeer int64) bool {
	if canonical != "" {
		if f := flags[canonical]; f != nil {
			return f.WithheldFor(destPeer)
		}
	}
	return flags[plain].WithheldFor(destPeer)
}

// groupVisibility preloads what the group filter needs for one peer (the
// models shared to it beyond 'all': user-allowlist matches through the
// peer's owner plus 'owner' rows it owns — ticket #21) so member
// visibility is evaluated in memory: the per-member query version was
// O(peers×groups×members) queries per push, ListHubGroups already carries
// each member's backend and fed_visibility for exactly this reason.
func (cc *catalogCtl) groupVisibility(peerID int64) (map[int64]bool, error) {
	return store.PeerSharedModelIDs(cc.db, peerID)
}

// visibleGroups filters a hub group down to the members peerID may see
// (local rows: fed_visibility + allowlist set; materialized rows: everyone
// but their own origin) and drops groups with nothing visible left — a
// member the peer cannot use must not even be named to them.
func visibleGroups(groups []store.CatalogGroup, peerID int64, allow map[int64]bool) []CatalogGroup {
	out := []CatalogGroup{}
	for _, g := range groups {
		members := make([]CatalogGroupMember, 0, len(g.Members))
		for _, mem := range g.Members {
			if memberVisible(mem, peerID, allow) {
				members = append(members, CatalogGroupMember{ModelName: mem.ModelName, Weight: mem.Weight, Owner: mem.OwnerName})
			}
		}
		if len(members) == 0 {
			continue
		}
		out = append(out, CatalogGroup{Name: g.Name, Members: members})
	}
	return out
}

// memberVisible answers whether the group member is visible to peerID from
// the data ListHubGroups already carried: a materialized row (synthetic
// backend) is visible to everyone but its origin AND subject to the hub
// admin's #116 flags (off hides, allowlist admits only the peers on
// fed_peer_allowlist — resolved into `allow` by PeerSharedModelIDs's
// borrowed arm, all = inherit = today); a local row needs the sharing rules,
// with the allowlist and owner resolutions preloaded in the shared set (both
// were resolved by PeerSharedModelIDs through the peer's owner). A disabled
// borrowed member never reaches this filter at all: ListHubGroups only lists
// enabled rows, so the group frame cannot name a row the admin disabled.
func memberVisible(mem store.FedGroupMember, peerID int64, allow map[int64]bool) bool {
	if kind, origin, syn := store.SyntheticBaseURL(mem.BaseURL); syn {
		if kind != store.FedSchemePeer || origin == peerID {
			return false
		}
		switch mem.FedVisibility {
		case store.FedVisAll:
			return true
		case store.FedVisAllowlist:
			return allow[mem.ModelID]
		}
		return false // 'off' (and 'owner', never set on a borrowed row): fail closed
	}
	switch mem.FedVisibility {
	case store.FedVisAll:
		return true
	case store.FedVisAllowlist, store.FedVisOwner:
		return allow[mem.ModelID]
	}
	return false
}

// pushSendBudget bounds one catalog frame's wait for queue space
// (scan-2 #29). A healthy channel queues instantly; a peer whose out queue
// stays full for this long is stalled, and holding pushMu while waiting
// head-of-line-blocks every other destination's push (and, on the dialer's
// post-connect path, the new channel's bookkeeping). The drop is not data
// loss: the failure re-arms the debounce, so the peer gets a fresh push
// next window.
const pushSendBudget = 5 * time.Second

// pushRetryMax caps the failure backoff of rearmAfterFailure: a persistent
// failure must keep retrying (the catalog must eventually heal on its own)
// but at a cadence that is background noise, not a query storm.
const pushRetryMax = 60 * time.Second

// pushSpokeCatalog sends the spoke's own catalog to ONE hub (the dialer's
// post-connect push). Serialized with every other push via pushMu.
func (cc *catalogCtl) pushSpokeCatalog(connID int64) {
	cc.pushMu.Lock()
	defer cc.pushMu.Unlock()
	if !cc.pushSpokeConn(connID) {
		cc.rearmAfterFailure()
	} else {
		cc.pushSucceeded()
	}
}

// pushSpokeLocked re-sends the spoke's own catalog to EVERY live hub
// connection (an admin edit changed what this spoke shares, and each hub must
// see the same locally-owned list). The publish set is read ONCE for the
// whole loop (ticket #39): re-running it per connection duplicated the
// queries and let two hubs briefly see different snapshots when a model edit
// landed mid-loop. It reports whether every connection's push delivered.
func (cc *catalogCtl) pushSpokeLocked() bool {
	conns := make([]int64, 0, 2)
	for connID := range cc.mgr.loadSpokes() {
		conns = append(conns, connID)
	}
	if len(conns) == 0 {
		return true
	}
	report, err := store.SpokePublishReport(cc.db, cc.mgr.publishGate())
	if err != nil {
		cc.mgr.opts.Log.Printf("fed: spoke shareable list: %v", err)
		return false
	}
	for _, p := range report.Problems {
		cc.mgr.opts.Log.Printf("fed: spoke publish held back: %s", p)
	}
	frame := cc.spokeFrame(report.Models)
	ok := true
	for _, connID := range conns {
		if err := cc.sendSpokeCatalog(connID, frame); err != nil {
			cc.mgr.opts.Log.Printf("fed: spoke catalog push (conn %d): %v", connID, err)
			ok = false
		}
	}
	return ok
}

// pushSpokeConn sends this spoke's locally-owned shareable catalog to one
// connection (the dialer's post-connect push path — it reads its own fresh
// snapshot; the multi-connection loop above shares one). Isolation point 1
// (ticket #24): the publish set excludes every synthetic (materialized)
// row, so nothing borrowed from any hub is ever re-advertised to another.
// Ticket #30: enabled local groups ride as ONE merged entry each (the hub
// never sees that a group stands behind the name), and entries the publish
// validation rejects (duplicate shared names, mixed-price groups, groups
// with no Share=all member) are held back with an actionable problem line
// — logged here, surfaced to the operator on the Federation page. It
// reports whether the push delivered.
func (cc *catalogCtl) pushSpokeConn(connID int64) bool {
	report, err := store.SpokePublishReport(cc.db, cc.mgr.publishGate())
	if err != nil {
		cc.mgr.opts.Log.Printf("fed: spoke shareable list: %v", err)
		return false
	}
	for _, p := range report.Problems {
		cc.mgr.opts.Log.Printf("fed: spoke publish (conn %d) held back: %s", connID, p)
	}
	if err := cc.sendSpokeCatalog(connID, cc.spokeFrame(report.Models)); err != nil {
		cc.mgr.opts.Log.Printf("fed: spoke catalog push (conn %d): %v", connID, err)
		return false
	}
	return true
}

// spokeFrame builds the spoke's wire frame from a publish set. The owner
// segment a spoke's models get is the hub-side PEER-OWNER identity, which only the
// hub knows — a spoke never sends its local usernames (they must not leave
// the box). The hub stamps the relayed frame with the advertising peer's owner
// name (pushHubCatalog), so the spoke clears Owner here rather than leaking
// a local username. (catalogModels copies Owner through for the hub's own
// frame — this loop is what keeps the SPOKE's frame ownerless.) The #113
// health stamp rides each single-backend entry (see catalogModels).
func (cc *catalogCtl) spokeFrame(models []store.CatalogShareableModel) []CatalogModel {
	frame := catalogModels(models, cc.mgr.publishGate())
	for i := range frame {
		frame[i].Owner = ""
	}
	return frame
}

// sendSpokeCatalog delivers one already-built frame to one connection. The
// queue wait is bounded (cc.sendBudget): a stalled hub connection must not
// hold pushMu hostage for every other destination (#29). A connection that
// is already gone is not a failure — the dialer's next post-connect push
// covers it.
func (cc *catalogCtl) sendSpokeCatalog(connID int64, frame []CatalogModel) error {
	conn := cc.mgr.spokeConnFor(connID)
	if conn == nil || conn.Closed() {
		return nil
	}
	return conn.SendTimeout(&Catalog{T: TCatalog, Models: frame}, cc.sendBudget)
}

// catalogModels converts store rows to the wire shape. healthy is the
// #113 provider-health predicate (the Manager's publish gate): when wired,
// every single-backend entry gets its Online stamp — the provider's own
// verdict for the backend behind the model, so consumers can show a
// borrowed row offline while its engine is down. healthy == nil (no health
// cache wired: standalone builds, old code paths, peering share pushes —
// hub↔hub links are out of #113's scope) leaves the field absent, which
// every receiver reads as "assume online" = the pre-#113 behaviour. Merged
// spoke-group entries carry BackendID 0 (a pool spans backends; the
// provider's own member walk skips dead members at request time) and stay
// unstamped.
func catalogModels(rows []store.CatalogShareableModel, healthy func(backendID int64) bool) []CatalogModel {
	out := make([]CatalogModel, 0, len(rows))
	for _, r := range rows {
		m := CatalogModel{
			Name: r.Name, UpstreamModel: r.UpstreamModel,
			PriceIn: r.PriceIn, PriceOut: r.PriceOut,
			PriceCacheRead: r.PriceCacheRead, PriceCacheWrite: r.PriceCacheWrite,
			ContextLength: r.ContextLength, BenchTokPerS: r.BenchTokPerS,
			ConcurrencyLimit: r.ConcurrencyLimit, BusyThresholdPct: r.BusyThresholdPct,
			MaxTokensCap: r.MaxTokensCap, MaxTokensDefault: r.MaxTokensDefault,
			// Fast-pass meta rides the wire (ticket #33) so the receiver
			// gates the borrowed row at the provider's own limits. The
			// allowlist side never crosses (local ids only).
			FastpassMode: r.FastpassMode, FastpassSchedule: r.FastpassSchedule,
			FastpassLimit: r.FastpassLimit, FastpassSlots: r.FastpassSlots,
			// Owner rides the wire (ticket #24): the spoke builds hub-local
			// rows as <slug>/<owner>/<model> AND resolves group members
			// with the same formula — dropping it here made the model land
			// two-segment while its group member looked three-segment, so
			// every owned model silently fell out of its federated group.
			Owner: r.Owner,
			// ServerOwned rides the wire (ticket #47): the receiver persists
			// it on the materialized row so a spoke can zero its local
			// fairness charge for hub-owned models (free within the hub's
			// family). An old sender never sets it: absent = false = billed.
			ServerOwned: r.ServerOwned,
			// The declared capability pair rides the wire (ticket #147): the
			// receiver persists it so its input gate judges the borrowed row
			// by the provider's declaration instead of the 'text' column
			// default. An old sender never sets it: absent = text = the
			// behaviour of every borrowed row today.
			InputModalities:  r.InputModalities,
			OutputModalities: r.OutputModalities,
			// The origin's stable identity rides the wire (#169): the
			// receiver matches on it FIRST and persists it, so a canonical
			// rename follows the identity instead of orphaning the row.
			// Copied verbatim — the hub's relay (pushHubCatalog) restamps
			// Owner/GlobalName but never touches this: it is the origin's
			// identity, not the hub's. An old sender never sets it: absent
			// = name/alias/legacy matching = today's behaviour.
			ModelUID: r.ModelUID,
		}
		if healthy != nil && r.BackendID != 0 {
			// #113: the provider stamps its own probe verdict — the
			// receiver persists it (models.fed_provider_online) so the
			// borrowed row's badge can go offline before the tunnel does.
			on := healthy(r.BackendID)
			m.Online = &on
		}
		out = append(out, m)
	}
	return out
}
