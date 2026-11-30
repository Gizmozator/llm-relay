// HealthCache probe-scheduling tests (#40): stale backends are probed
// concurrently (bounded), the inflight claim re-checks staleness, and a
// panicking probe cannot wedge the slot.
package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// slowUpstream counts concurrent /health handlers and sleeps long enough
// that sequential probing would serialize measurably.
func slowUpstream(active, maxSeen *atomic.Int64, delay time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		for {
			m := maxSeen.Load()
			if n <= m || maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(delay)
		active.Add(-1)
		w.WriteHeader(http.StatusOK)
	}))
}

func TestHealthProbesRunConcurrently(t *testing.T) {
	const n = 6
	const delay = 250 * time.Millisecond
	var active, maxSeen atomic.Int64
	hc := NewHealthCache()
	var backends []store.Backend
	for i := 0; i < n; i++ {
		srv := slowUpstream(&active, &maxSeen, delay)
		t.Cleanup(srv.Close)
		backends = append(backends, store.Backend{ID: int64(i + 1), BaseURL: srv.URL, Enabled: true})
	}
	start := time.Now()
	status := hc.Status(context.Background(), backends)
	elapsed := time.Since(start)
	if len(status) != n {
		t.Fatalf("status entries = %d, want %d", len(status), n)
	}
	for id, e := range status {
		if !e.Online {
			t.Errorf("backend %d = %+v, want online", id, e)
		}
	}
	if got := maxSeen.Load(); got < 2 {
		t.Errorf("max concurrent probes = %d, want >= 2 (probes must not serialize)", got)
	}
	// Sequential would take n*delay = 1.5 s; parallel is one delay round.
	if elapsed > time.Duration(n)*delay/2 {
		t.Errorf("elapsed = %v, want well under the sequential %v", elapsed, time.Duration(n)*delay)
	}
}

// The inflight claim must re-check staleness: a caller that arrives after
// another probe already stamped a fresh entry must NOT fire a second
// probe (the duplicate the inflight map exists to prevent).
func TestHealthProbeRechecksFreshness(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	b := store.Backend{ID: 1, BaseURL: srv.URL, Enabled: true}
	hc := NewHealthCache()

	// Two cold callers race: exactly one probe may run.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hc.probe(context.Background(), b)
		}()
	}
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Errorf("probe hits = %d, want exactly 1 (waiters share, fresh entry is not re-probed)", got)
	}
	// A direct probe call right after: entry is fresh, still no new probe.
	hc.probe(context.Background(), b)
	if got := hits.Load(); got != 1 {
		t.Errorf("probe hits after fresh entry = %d, want 1", got)
	}
}

// #40 (finding 11): the probe must answer from the backend's OWN response,
// with the same network policy as forwarding. A backend that 302s to a dead
// host is alive (forwarding would get the 302 and treat it as an answer);
// a client that follows the redirect reports a false outage. And the probe
// transport must never route through an env proxy forwarding cannot use.
func TestReachableRefusesRedirectsAndEnvProxy(t *testing.T) {
	// A live backend whose /health redirects into a black hole.
	dead := "http://127.0.0.1:1/health"
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dead, http.StatusFound)
	}))
	t.Cleanup(back.Close)
	if err := Reachable(context.Background(), back.URL); err != nil {
		t.Errorf("redirecting backend: %v, want online (3xx is an answer, not an outage)", err)
	}
	// Structural half: the dedicated transport has no Proxy hook at all, so
	// HTTP(S)_PROXY can never reroute a probe (forwarding's transport sets
	// no Proxy field either — the two must agree).
	tr, ok := healthClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Error("health probe transport must not consult env proxies (Proxy must be nil)")
	}
}

// scan2 #50: the Synthetic/Remote callbacks reach into the fed/hub
// registries (their own locks). Invoking them under hc.mu creates an
// hc.mu→fed.mu order edge and lets a stalled registry block every cache
// reader — they must resolve OUTSIDE hc.mu. Proven by having the callback
// block while a second caller exercises a hc.mu-taking path: under the old
// lock-holding shape that second call would deadlock.
func TestHealthChannelCallbacksRunOutsideLock(t *testing.T) {
	hc := NewHealthCache()
	entered, release := make(chan struct{}), make(chan struct{})
	hc.Synthetic = func(b store.Backend) bool {
		close(entered)
		<-release
		return true
	}
	hc.Remote = func(b store.Backend) bool { return true }
	backends := []store.Backend{
		{ID: 1, BaseURL: "peer://7", Enabled: true},
		{ID: 2, BaseURL: "remote://3", Enabled: true},
	}
	statusDone := make(chan map[int64]HealthEntry, 1)
	go func() { statusDone <- hc.Status(context.Background(), backends) }()
	<-entered // the synthetic callback is now blocked mid-call

	cachedDone := make(chan map[int64]HealthEntry, 1)
	go func() { cachedDone <- hc.StatusCached(nil) }()
	select {
	case <-cachedDone: // hc.mu was free while the callback ran — fixed shape
	case <-time.After(2 * time.Second):
		t.Fatal("StatusCached blocked while a channel callback ran: callbacks must resolve outside hc.mu")
	}
	close(release)
	st := <-statusDone
	if !st[1].Online || !st[2].Online {
		t.Errorf("channel backends = %+v/%+v, want online", st[1], st[2])
	}
}

// scan2 #51: the fan-out probe goroutines run outside any HTTP handler's
// recover, so a panic inside probe would kill the process. The per-goroutine
// recover must contain it into an honest offline entry (and probe's own
// defer must still release the inflight slot — proven by the follow-up
// probe for the same backend not wedging).
func TestHealthFanOutProbePanicContained(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	hc := NewHealthCache()
	probeHook = func(b store.Backend) {
		if b.ID == 1 {
			panic("boom")
		}
	}
	defer func() { probeHook = nil }()
	backends := []store.Backend{
		{ID: 1, BaseURL: srv.URL, Enabled: true},
		{ID: 2, BaseURL: srv.URL, Enabled: true},
	}
	done := make(chan map[int64]HealthEntry, 1)
	go func() { done <- hc.Status(context.Background(), backends) }()
	var status map[int64]HealthEntry
	select {
	case status = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Status did not return — the panic escaped the fan-out goroutine")
	}
	if status[1].Online || status[1].Err != "health probe panicked" {
		t.Errorf("panicked backend = %+v, want offline with the panic note", status[1])
	}
	if !status[2].Online {
		t.Errorf("sibling backend = %+v, want online (one panic must not poison the fan-out)", status[2])
	}
	// The inflight slot for the panicked backend was released: a fresh
	// Status (TTL forced stale) probes again instead of parking on the
	// dead slot.
	hc.mu.Lock()
	delete(hc.entries, 1)
	hc.mu.Unlock()
	probeHook = nil
	status = hc.Status(context.Background(), []store.Backend{{ID: 1, BaseURL: srv.URL, Enabled: true}})
	if !status[1].Online {
		t.Errorf("re-probe after panic = %+v, want online (slot must not stay wedged)", status[1])
	}
}

// #76: a probe that panics AFTER claiming the inflight slot owes the waiters
// parked on that slot the same honest answer the panicking caller gets. The
// defer used to release the slot and close their channel without stamping
// hc.entries, so a waiter woke onto the zero entry (no reason at all) or the
// stale pre-TTL one — "online" from an expired probe.
func TestHealthProbePanicStampsWaiters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	hc := NewHealthCache()
	b := store.Backend{ID: 1, BaseURL: srv.URL, Enabled: true}
	// A stale "online" entry: the claim path leaves it in place, so this is
	// exactly what an unstamped waiter reads back.
	hc.mu.Lock()
	hc.entries[1] = HealthEntry{Online: true, At: time.Now().Add(-2 * HealthTTL)}
	hc.mu.Unlock()

	entered, release := make(chan struct{}), make(chan struct{})
	var hooked atomic.Bool
	probeHook = func(g store.Backend) {
		if g.ID != 1 || !hooked.CompareAndSwap(false, true) {
			return
		}
		close(entered)
		<-release
		panic("boom")
	}
	t.Cleanup(func() { probeHook = nil })

	// A: the claiming probe. Its panic escapes to the caller's recovery (on
	// the single-stale path Status calls probe inline, inside the HTTP
	// handler's recover), so this goroutine stands in for that handler.
	panicked := make(chan struct{})
	go func() {
		defer func() { recover(); close(panicked) }()
		hc.probe(context.Background(), b)
	}()
	<-entered

	// B: probe's own waiter branch, replayed against the claimed slot —
	// take the inflight channel, wait for the probe to end, read the entry.
	hc.mu.Lock()
	ch := hc.inflight[1]
	hc.mu.Unlock()
	close(release)
	<-panicked
	<-ch
	hc.mu.Lock()
	got := hc.entries[1]
	hc.mu.Unlock()
	if got.Online || got.Err != "health probe panicked" {
		t.Errorf("waiter read %+v, want offline with the panic note", got)
	}
	if !got.At.IsZero() {
		t.Errorf("waiter read At=%v, want the zero time so the next Status re-probes", got.At)
	}

	// The stamp must NOT follow a successful probe: the same defer runs on
	// that path too, and clobbering the fresh entry there would mark a
	// healthy backend offline for a whole TTL.
	probeHook = nil
	if e := hc.probe(context.Background(), b); !e.Online || e.Err != "" {
		t.Fatalf("clean re-probe = %+v, want online", e)
	}
	hc.mu.Lock()
	cached := hc.entries[1]
	hc.mu.Unlock()
	if !cached.Online || cached.At.IsZero() {
		t.Errorf("cached entry after a clean probe = %+v, want the fresh online stamp", cached)
	}
}
