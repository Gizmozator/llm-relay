// #113: the Changed hook fires exactly on EFFECTIVE verdict flips. The
// publish stamp (CachedOnline) treats a never-probed backend as online —
// the same optimism StatusCached shows a listing — so the gate's view
// flips when the effective verdict moves: a first probe that says
// "offline" IS a flip (the optimistic default gave way), a first probe
// that says "online" is not, and unchanged verdicts never fire.
package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestHealthChangedFiresOnEffectiveFlips(t *testing.T) {
	var code atomic.Int32
	code.Store(int32(http.StatusOK))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(code.Load()))
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	old := HealthTTL
	HealthTTL = time.Millisecond
	defer func() { HealthTTL = old }()

	hc := NewHealthCache()
	var mu sync.Mutex
	var flips []bool
	hc.Changed = func(b store.Backend, online bool) {
		mu.Lock()
		flips = append(flips, online)
		mu.Unlock()
	}
	snap := func() []bool {
		mu.Lock()
		defer mu.Unlock()
		return append([]bool(nil), flips...)
	}
	bs := []store.Backend{{ID: 1, BaseURL: srv.URL, Enabled: true}}
	probe := func() { hc.Status(context.Background(), bs) }
	settle := func() { time.Sleep(5 * time.Millisecond) } // let the TTL go stale

	probe() // first verdict online: optimism already said online → no flip
	settle()
	probe() // unchanged online → no flip
	if f := snap(); len(f) != 0 {
		t.Fatalf("flips on an all-online history: %v, want none", f)
	}
	if !hc.CachedOnline(1) {
		t.Fatal("CachedOnline after online probes = false")
	}

	code.Store(int32(http.StatusServiceUnavailable))
	settle()
	probe() // online -> offline: the flip the catalog re-push rides
	settle()
	probe() // unchanged offline → no second flip
	if f := snap(); len(f) != 1 || f[0] {
		t.Fatalf("after going offline: flips = %v, want [false]", f)
	}
	if hc.CachedOnline(1) {
		t.Fatal("CachedOnline after offline probe = true")
	}

	code.Store(int32(http.StatusOK))
	settle()
	probe() // recovery (the engine-reload case): flip back
	if f := snap(); len(f) != 2 || f[1] != true {
		t.Fatalf("after recovery: flips = %v, want [false true]", f)
	}
	if !hc.CachedOnline(1) {
		t.Fatal("CachedOnline after recovery = false")
	}
}
