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
