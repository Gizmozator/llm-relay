// Backend health cache: probes reachability at most once per TTL and shares
// the result across all consumers (dashboard viewers, agent endpoints).
// Lives here so the proxy's agent-facing endpoints and the dashboard API
// answer "is it online" with exactly the same rules.
package proxy

import (
	"context"
	"log"
	"sync"
	"time"

	"llm-relay/internal/store"
)

// HealthTTL is how long a backend reachability result is reused. Models do
// not flap on/off constantly, so one probe per minute per backend is enough
// even though the dashboard polls every few seconds (owner decision).
var HealthTTL = 60 * time.Second

// healthSoftStrikes bounds how many CONSECUTIVE timed-out probes (#312) a
// recently-online backend absorbs before its verdict flips offline: each
// absorbed strike keeps the last-known-good verdict (the engine was serving
// moments ago — a saturated KV queue can outlast the probe budget on /health
// itself), and the healthSoftStrikes-th consecutive timeout stamps the
// offline the timeouts have been pointing at all along. The bound applies
// ONLY to the soft (deadline) class — a HARD failure (dial refused, DNS,
// reset, 5xx: probeTimedOut) never rides the tolerance, so a powered-off
// engine stays excluded on its first probe. At the normal TTL cadence the
// bound ≈ three minutes of sustained /health timeout before exclusion.
const healthSoftStrikes = 3

// probeConcurrency bounds how many backends one Status call probes at
// once (#40). Dead backends each cost the full 2 s timeout, so the bound
// only shapes the worst-case fan-out of a mass TTL expiry — 8 parallel
// dials finish a dead fleet in one 2 s round instead of N of them, while
// never holding hundreds of sockets and dialers open.
const probeConcurrency = 8

// probeHook, when set (tests only), runs inside each real probe right after
// its inflight claim — panic injection for the fan-out recovery test.
var probeHook func(b store.Backend)

// HealthEntry is one cached probe result.
type HealthEntry struct {
	Online bool
	Err    string
	At     time.Time
	// softStrikes counts the CONSECUTIVE timed-out probes (#312) whose
	// arrival kept this entry's last-known-good online verdict instead of
	// flipping it offline. Unexported on purpose: it is cache-internal
	// bookkeeping, not part of any consumer's view (the dashboard reads
	// Online/Err only when offline). Success and hard failures both replace
	// the entry wholesale, so the streak resets to zero with no cleanup
	// path to forget.
	softStrikes int
}

// HealthCache probes backends at most once per TTL and shares the result
// across the consumers (dashboard viewers, agent endpoints). Probes run
// OUTSIDE the mutex (a 2 s timeout on one dead backend must not stall
// every other caller's cache reads); stampede dedupe is explicit via the
// inflight map — concurrent callers for the same stale backend share one
// probe.
type HealthCache struct {
	mu       sync.Mutex
	entries  map[int64]HealthEntry
	inflight map[int64]chan struct{}
	// Synthetic answers "is this federation backend reachable" for
	// peer://hub:// backends, which have no HTTP endpoint to probe: the
	// fed.Manager wires it to the channel registry (channel online =
	// healthy). nil = treat synthetic backends as online (materialization
	// already disables the backend when its channel dies).
	Synthetic func(b store.Backend) bool
	// Remote answers the same question for remote:// backends (a NATted
	// box behind a WebSocket channel): the remote.Registry wires it, and
	// online = live channel. nil = treat them as online.
	Remote func(b store.Backend) bool
	// Changed, when set, runs after a real probe FLIPS the cached verdict
	// for a backend (ticket #113): main wires it to the fed.Manager so the
	// catalog is re-pushed with fresh provider-health stamps — a dead
	// engine's models stay published but flagged offline, a recovered
	// engine's flag flips back. Called OUTSIDE hc.mu with the backend and
	// the new verdict; like Synthetic/Remote it is wired once at boot and
	// never mutated, so unlocked reads are race-free. nil = health never
	// touches the catalog (the pre-#113 behaviour).
	Changed func(b store.Backend, online bool)
}

func NewHealthCache() *HealthCache {
	return &HealthCache{entries: map[int64]HealthEntry{}, inflight: map[int64]chan struct{}{}}
}

// Status returns per-backend reachability, probing only entries older than
// the TTL. Disabled backends are offline without a probe.
func (hc *HealthCache) Status(ctx context.Context, backends []store.Backend) map[int64]HealthEntry {
	// Fast pass under the lock: everything answerable from cache or from
	// cheap local state. Stale entries are collected and probed after the
	// lock is released.
	out := make(map[int64]HealthEntry, len(backends))
	var stale []store.Backend
	// Synthetic/remote backends are resolved OUTSIDE hc.mu (scan2 #50):
	// their callbacks reach into the fed/hub registries and take those
	// locks — invoking them under hc.mu creates an hc.mu→fed.mu order edge
	// and couples a stalled registry to every cache reader. The callback
	// fields are wired once at boot and never mutated, so reading them
	// unlocked is race-free.
	var chans []store.Backend
	// entries is intentionally never pruned: keys are backend IDs, bounded
	// by the number of backends ever created (tiny on a homelab), and a
	// stale entry for a deleted ID is simply never read again.
	hc.mu.Lock()
	for _, b := range backends {
		e, fresh := hc.entries[b.ID], hc.entries[b.ID].At.After(time.Now().Add(-HealthTTL))
		switch {
		case !b.Enabled:
			e = HealthEntry{Online: false, Err: "backend disabled", At: time.Now()}
		case isSyntheticURL(b.BaseURL), isRemoteURL(b.BaseURL):
			// A federation/remote backend has no HTTP endpoint to probe:
			// its health IS the live channel. Never probed, never cached
			// (the answer is a map lookup against the live registry).
			chans = append(chans, b)
			continue
		case fresh:
			// cached result stands
		default:
			stale = append(stale, b)
			continue
		}
		out[b.ID] = e
	}
	hc.mu.Unlock()

	for _, b := range chans {
		out[b.ID] = hc.channelEntry(b)
	}

	// Stale backends are probed CONCURRENTLY (#40): the old sequential loop
	// cost N×2 s on the routing path when a TTL expiry caught N backends
	// dead-at-once (engine restart, network blip) — every request waiting
	// on the whole walk. One goroutine per stale backend, bounded by
	// probeConcurrency so a huge fleet cannot open hundreds of sockets at
	// once; the inflight dedupe inside probe still collapses concurrent
	// Status calls into one probe per backend. Each goroutine owns its
	// result slot, so no mutex is needed on the write.
	if len(stale) == 1 {
		out[stale[0].ID] = hc.probe(ctx, stale[0])
		return out
	}
	results := make([]HealthEntry, len(stale))
	var wg sync.WaitGroup
	sem := make(chan struct{}, probeConcurrency)
	for i, b := range stale {
		wg.Add(1)
		go func(i int, b store.Backend) {
			defer wg.Done()
			// Contain a panic (scan2 #51): these goroutines run OUTSIDE any
			// HTTP handler's recover, so an escaping panic would kill the
			// process; the single-stale path above stays protected by the
			// caller's recovery. Honest degraded answer instead: offline with
			// the panic logged (probe's own defer already releases its
			// inflight slot).
			defer func() {
				if r := recover(); r != nil {
					log.Printf("health: probe panic for backend %d (%s): %v", b.ID, b.BaseURL, r)
					results[i] = HealthEntry{Online: false, Err: "health probe panicked", At: time.Now()}
				}
			}()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = hc.probe(ctx, b)
		}(i, b)
	}
	wg.Wait()
	for i, b := range stale {
		out[b.ID] = results[i]
	}
	return out
}

// StatusCached answers from cached state only — it NEVER probes (ticket #31
// review). Listing paths (GET /api/models) call it so a TTL-expired entry
// cannot turn a page load into sequential multi-second dials: the price
// range is display data, not a routing gate (routing always uses the
// probing Status). Stale entries report their last-known state; a backend
// never probed since boot is optimistically online (the live dashboard
// keeps the cache warm, and guessing "offline" would dash a healthy pool's
// prices on every relay restart). Cheap local facts (disabled, synthetic,
// remote) are evaluated live, exactly as Status does.
func (hc *HealthCache) StatusCached(backends []store.Backend) map[int64]HealthEntry {
	// Channel backends resolve outside hc.mu (scan2 #50, same lock-order
	// edge as Status): the callback takes the fed/hub locks.
	var chans []store.Backend
	out := make(map[int64]HealthEntry, len(backends))
	hc.mu.Lock()
	for _, b := range backends {
		switch {
		case !b.Enabled:
			out[b.ID] = HealthEntry{Online: false, Err: "backend disabled", At: time.Now()}
		case isSyntheticURL(b.BaseURL), isRemoteURL(b.BaseURL):
			chans = append(chans, b)
		default:
			e := hc.entries[b.ID]
			if e.At.IsZero() {
				e = HealthEntry{Online: true}
			}
			out[b.ID] = e
		}
	}
	hc.mu.Unlock()
	for _, b := range chans {
		out[b.ID] = hc.channelEntry(b)
	}
	return out
}

// channelEntry resolves one federation/remote backend's live verdict from
// the registry callbacks (no HTTP probe exists for these schemes). MUST be
// called outside hc.mu (scan2 #50): the callbacks take the fed/hub locks,
// and invoking them under hc.mu creates an hc.mu→fed.mu order edge that
// couples a stalled registry to every cache reader. Shared by Status and
// StatusCached (ocr round) so the routing verdict and the listing verdict
// can never drift on scheme handling or offline wording.
func (hc *HealthCache) channelEntry(b store.Backend) HealthEntry {
	online := true
	why := ""
	if isSyntheticURL(b.BaseURL) {
		if hc.Synthetic != nil {
			online = hc.Synthetic(b)
		}
		why = "federation channel offline"
	} else {
		if hc.Remote != nil {
			online = hc.Remote(b)
		}
		why = "remote backend not connected"
	}
	e := HealthEntry{Online: online, At: time.Now()}
	if !online {
		e.Err = why
	}
	return e
}

// probe runs one backend reachability check outside hc.mu, deduplicated:
// the first caller for a backend performs the probe and writes the cache;
// callers arriving while it runs wait and share its result. Without the
// dedupe a dashboard poll wave (every few seconds, many viewers) would
// fire a probe per viewer per stale backend.
func (hc *HealthCache) probe(ctx context.Context, b store.Backend) HealthEntry {
	hc.mu.Lock()
	if ch, ok := hc.inflight[b.ID]; ok {
		hc.mu.Unlock()
		<-ch
		hc.mu.Lock()
		e := hc.entries[b.ID]
		hc.mu.Unlock()
		return e
	}
	// Re-check staleness under the same lock that claims the slot (#40):
	// between the caller's fast pass and this claim another caller's probe
	// may have completed and stamped a fresh entry — claiming now would
	// fire the duplicate probe the inflight map exists to prevent.
	if e := hc.entries[b.ID]; e.At.After(time.Now().Add(-HealthTTL)) {
		hc.mu.Unlock()
		return e
	}
	ch := make(chan struct{})
	hc.inflight[b.ID] = ch
	hc.mu.Unlock()

	// The defer is the invariant (#40, same class as the redlimit gate):
	// the inflight slot is cleared and the waiters' channel closed on EVERY
	// exit — a panic inside the probe must not leave the slot registered
	// with an unclosed channel, or every later caller for this backend
	// parks on it forever. It also owes the waiters an answer (#76): without
	// a stamp they wake and read the zero entry (no reason at all) or the
	// stale pre-TTL one — "online" from an expired probe — while the
	// panicking caller reports "health probe panicked". `done` keeps the
	// stamp off the success path (this defer runs there too), and the zero
	// At makes the next Status re-probe instead of trusting the degraded
	// entry for a whole TTL. Deliberate trade: StatusCached (display-only
	// listing path) reads a zero At as "never probed" and shows optimistic
	// online — routing never consults StatusCached, and the next Status
	// call re-probes and replaces the stamp.
	done := false
	defer func() {
		hc.mu.Lock()
		if !done {
			hc.entries[b.ID] = HealthEntry{Online: false, Err: "health probe panicked"}
		}
		delete(hc.inflight, b.ID)
		close(ch)
		hc.mu.Unlock()
	}()

	// probeHook, when set (tests only), runs inside a real probe after the
	// inflight claim — panic injection for the fan-out recovery test.
	if probeHook != nil {
		probeHook(b)
	}

	// The probe result is cached and shared for the whole TTL, so it
	// must not inherit this one caller's request context: a client
	// disconnecting mid-probe would poison the cache with a false
	// "offline" for every caller. Reachable bounds itself at 2 s.
	err := Reachable(context.WithoutCancel(ctx), b.BaseURL)
	now := time.Now()

	hc.mu.Lock()
	prev := hc.entries[b.ID]
	e := HealthEntry{Online: err == nil, At: now}
	if err != nil {
		e.Err = err.Error()
	}
	// #312 symmetry split: a HARD failure (dial refused, DNS, reset, 5xx)
	// stamped the offline verdict above immediately — a powered-off engine
	// stays excluded on its first probe, as before. A SOFT failure (our own
	// budget firing — probeTimedOut) only earns suspicion: a saturated
	// engine behind full KV slots can outlast the budget on /health itself
	// exactly when it is most worth keeping in rotation. While the
	// last-known-good ONLINE verdict is still recent (stamped within
	// 2×HealthTTL — at most one missed probe cycle of staleness, since a
	// probe only runs on entries already past the TTL; the zero-At
	// optimistic stamp fails this check by construction — a guess never
	// rides a timeout) and the streak is under healthSoftStrikes, the
	// verdict RIDES: the entry is restamped fresh so the shared cache is
	// not poisoned for the next caller either, and the streak advances.
	// One transient timeout no longer blacks a busy group out for a full
	// TTL; the healthSoftStrikes-th consecutive timeout drops the pretense
	// and stamps the offline the timeouts have been saying all along.
	// Success and hard failures land in the arms above and reset the
	// streak to zero (fresh entry, field omitted).
	if err != nil && probeTimedOut(err) && prev.Online &&
		prev.At.After(now.Add(-2*HealthTTL)) && prev.softStrikes+1 < healthSoftStrikes {
		e = HealthEntry{Online: true, At: now, softStrikes: prev.softStrikes + 1}
	}
	hc.entries[b.ID] = e
	done = true // the real answer landed: the defer must not overwrite it (#76)
	// #113 transition detection: the publish gate (CachedOnline) treats a
	// never-probed entry as online — the same optimism StatusCached shows a
	// listing — so the gate's view flips only when the EFFECTIVE verdict
	// moves: a first probe that says "offline" is a flip (the optimistic
	// default gave way to a real failure), a first probe that says "online"
	// is not. The panic stamp above carries a zero At — a degraded answer is
	// not itself a verdict and never fires from this line; it reads as the
	// optimistic default, so the real verdict that later replaces it fires
	// only when it says offline (optimism giving way), and stays silent when
	// it says online.
	flip := hc.Changed != nil && (prev.At.IsZero() || prev.Online) != e.Online
	hc.mu.Unlock()
	if flip {
		// Outside hc.mu (the scan2 #50 rule Synthetic/Remote follow): the
		// fed hook takes cc.mu to arm the catalog debounce.
		hc.Changed(b, e.Online)
	}
	return e
}

// CachedOnline reports the cached verdict for one backend WITHOUT probing
// (ticket #113): the catalog stamp's predicate, so a push never dials
// engines. A backend never probed since boot (or left with a degraded
// zero-At stamp) answers online — exactly the optimism StatusCached shows
// a listing, and the reason a relay whose cache never got a probe keeps
// stamping everything online: absence of a real verdict keeps the pre-#113
// optimistic behaviour. Disabled/synthetic/remote backends have no probe
// entries and never appear in an outbound frame, so the stamp only ever
// sees real backends.
func (hc *HealthCache) CachedOnline(id int64) bool {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	e := hc.entries[id]
	return e.At.IsZero() || e.Online
}
