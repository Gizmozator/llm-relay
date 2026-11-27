// Backend health cache: probes reachability at most once per TTL and shares
// the result across all consumers (dashboard viewers, agent endpoints).
// Lives here so the proxy's agent-facing endpoints and the dashboard API
// answer "is it online" with exactly the same rules.
package proxy

import (
	"context"
	"sync"
	"time"

	"llm-relay/internal/store"
)

// HealthTTL is how long a backend reachability result is reused. Models do
// not flap on/off constantly, so one probe per minute per backend is enough
// even though the dashboard polls every few seconds (owner decision).
var HealthTTL = 60 * time.Second

// probeConcurrency bounds how many backends one Status call probes at
// once (#40). Dead backends each cost the full 2 s timeout, so the bound
// only shapes the worst-case fan-out of a mass TTL expiry — 8 parallel
// dials finish a dead fleet in one 2 s round instead of N of them, while
// never holding hundreds of sockets and dialers open.
const probeConcurrency = 8

// HealthEntry is one cached probe result.
type HealthEntry struct {
	Online bool
	Err    string
	At     time.Time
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
	// entries is intentionally never pruned: keys are backend IDs, bounded
	// by the number of backends ever created (tiny on a homelab), and a
	// stale entry for a deleted ID is simply never read again.
	hc.mu.Lock()
	for _, b := range backends {
		e, fresh := hc.entries[b.ID], hc.entries[b.ID].At.After(time.Now().Add(-HealthTTL))
		switch {
		case !b.Enabled:
			e = HealthEntry{Online: false, Err: "backend disabled", At: time.Now()}
		case isSyntheticURL(b.BaseURL):
			// A federation backend has no HTTP endpoint: its health IS the
			// channel. Never probed, never cached (the answer is a map
			// lookup against the live registry).
			online := true
			if hc.Synthetic != nil {
				online = hc.Synthetic(b)
			}
			e = HealthEntry{Online: online, At: time.Now()}
			if !online {
				e.Err = "federation channel offline"
			}
		case isRemoteURL(b.BaseURL):
			// A remote backend has no dialable endpoint either (it dials
			// US): the live WebSocket channel is the health.
			online := true
			if hc.Remote != nil {
				online = hc.Remote(b)
			}
			e = HealthEntry{Online: online, At: time.Now()}
			if !online {
				e.Err = "remote backend not connected"
			}
		case fresh:
			// cached result stands
		default:
			stale = append(stale, b)
			continue
		}
		out[b.ID] = e
	}
	hc.mu.Unlock()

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
	hc.mu.Lock()
	defer hc.mu.Unlock()
	out := make(map[int64]HealthEntry, len(backends))
	for _, b := range backends {
		switch {
		case !b.Enabled:
			out[b.ID] = HealthEntry{Online: false, Err: "backend disabled", At: time.Now()}
		case isSyntheticURL(b.BaseURL):
			online := true
			if hc.Synthetic != nil {
				online = hc.Synthetic(b)
			}
			e := HealthEntry{Online: online, At: time.Now()}
			if !online {
				e.Err = "federation channel offline"
			}
			out[b.ID] = e
		case isRemoteURL(b.BaseURL):
			online := true
			if hc.Remote != nil {
				online = hc.Remote(b)
			}
			e := HealthEntry{Online: online, At: time.Now()}
			if !online {
				e.Err = "remote backend not connected"
			}
			out[b.ID] = e
		default:
			e := hc.entries[b.ID]
			if e.At.IsZero() {
				e = HealthEntry{Online: true}
			}
			out[b.ID] = e
		}
	}
	return out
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
	// parks on it forever.
	defer func() {
		hc.mu.Lock()
		delete(hc.inflight, b.ID)
		close(ch)
		hc.mu.Unlock()
	}()

	// The probe result is cached and shared for the whole TTL, so it
	// must not inherit this one caller's request context: a client
	// disconnecting mid-probe would poison the cache with a false
	// "offline" for every caller. Reachable bounds itself at 2 s.
	err := Reachable(context.WithoutCancel(ctx), b.BaseURL)

	hc.mu.Lock()
	e := HealthEntry{Online: err == nil, At: time.Now()}
	if err != nil {
		e.Err = err.Error()
	}
	hc.entries[b.ID] = e
	hc.mu.Unlock()
	return e
}
