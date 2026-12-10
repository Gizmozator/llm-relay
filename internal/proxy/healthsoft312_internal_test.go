// #312: one timed-out /health probe under load must not mark a busy-but-
// healthy backend offline for the whole TTL. The pins sit at the two seams
// that carry the harm — the HealthCache verdict stamp (probe) and the
// eligibleMembers exclusion that turns a verdict into a group 503 — plus the
// binding constraint in BOTH directions: a HARD failure (connection refused)
// still excludes a powered-off engine on the first probe, tolerance never
// rides a dead dial. Red on the pristine base (the keep-the-verdict legs);
// the invariant legs (refused-exclusion, recovery, fail-closed boundary,
// StatusCached-never-probes) are green on base AND fix by design — they
// guard the fix against over-correction.
//
// The freeze values below (probe budget, strike bound) are shipped
// constants of the fix; the pins cannot name them on the pristine base
// (fail-first compiles against unfixed code), so they freeze the values and
// a future bump turns this suite red on purpose.
package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// slowHealthFixture is an /health backend whose behaviour the test turns:
// code answers, delay sleeps (the saturation shape — /health itself outlasts
// the probe budget when KV slots are full), hits counts every probe that
// reached the handler.
type slowHealthFixture struct {
	srv   *httptest.Server
	hits  atomic.Int64
	delay atomic.Int64 // microseconds the handler sleeps before answering
	code  atomic.Int32
}

func newSlowHealthFixture(t *testing.T) *slowHealthFixture {
	t.Helper()
	f := &slowHealthFixture{}
	f.code.Store(http.StatusOK)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if d := f.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d) * time.Microsecond)
		}
		w.WriteHeader(int(f.code.Load()))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// deadHealthURL is a localhost URL nothing listens on: probing it gets an
// instant connection refused — the genuinely-dead-engine shape #312 must
// keep excluding on the FIRST probe (the ticket's binding constraint).
func deadHealthURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + ln.Addr().String()
	ln.Close()
	return url
}

// shrinkProbeBudget bounds one probe far under the production 2 s so the
// saturation fixture costs milliseconds per strike; restored on cleanup.
func shrinkProbeBudget(t *testing.T) {
	t.Helper()
	old := healthTimeout
	healthTimeout = 100 * time.Millisecond
	t.Cleanup(func() { healthTimeout = old })
}

// oneSecondUs is the saturation delay: 10× the shrunken budget with a wide
// margin for a contended CI box.
const oneSecondUs = int64(time.Second / time.Microsecond)

// ageEntry pushes a backend's cached entry past the TTL so the next Status
// runs a REAL probe — the boundary the unlucky request straddles in the
// ticket's repro (and the last-known-good stamp is then exactly one missed
// probe cycle old, inside the #312 grace window).
func ageEntry(t *testing.T, hc *HealthCache, id int64) {
	t.Helper()
	hc.mu.Lock()
	e := hc.entries[id]
	e.At = time.Now().Add(-HealthTTL - time.Second)
	hc.entries[id] = e
	hc.mu.Unlock()
}

// groupOf builds the single-member group the ticket calls the common
// one-engine shape: member and backend share the verdict's fate.
func groupOf(b store.Backend) []store.GroupMember {
	return []store.GroupMember{{
		ModelID: 7, Weight: 1, Position: 0,
		Model:   &store.Model{ID: 7, Enabled: true},
		Backend: &b,
	}}
}

// The heart of #312 at the cache-verdict seam: ONE timed-out probe against
// a recently-online backend must keep the last-known-good verdict instead of
// stamping Offline for the whole TTL — and the kept verdict must sit FRESH
// in the shared cache (no re-probe storm, no poisoning for the next caller)
// while the #113 catalog hook stays silent (a kept verdict is not a flip).
func TestHealthTimeoutKeepsRecentGoodVerdict(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	b := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	hc := NewHealthCache()

	// Warm the cache while the engine is healthy.
	if e := hc.Status(context.Background(), []store.Backend{b})[1]; !e.Online {
		t.Fatalf("warm probe = %+v, want online", e)
	}
	var flips []bool
	hc.Changed = func(_ store.Backend, online bool) { flips = append(flips, online) }

	// The TTL boundary arrives exactly as the engine saturates: /health
	// stops answering inside the budget.
	f.delay.Store(oneSecondUs)
	ageEntry(t, hc, 1)
	hitsBefore := f.hits.Load()
	e := hc.Status(context.Background(), []store.Backend{b})[1]
	if !e.Online {
		t.Errorf("one timed-out probe stamped %+v — a busy-but-recently-serving "+
			"backend must keep its last-known-good verdict (#312)", e)
	}
	if got := f.hits.Load() - hitsBefore; got != 1 {
		t.Errorf("probe hits on the boundary call = %d, want exactly 1 (the inline probe ran once)", got)
	}

	// The next caller reads the kept verdict from cache: no second probe
	// behind a persistently slow engine, and the group stays routable.
	hitsBefore = f.hits.Load()
	if e2 := hc.Status(context.Background(), []store.Backend{b})[1]; !e2.Online {
		t.Errorf("second read = %+v, want the kept online verdict", e2)
	}
	if got := f.hits.Load() - hitsBefore; got != 0 {
		t.Errorf("probe hits on the second read = %d, want 0 (a kept verdict must sit fresh in the shared cache)", got)
	}
	if len(flips) != 0 {
		t.Errorf("Changed fired %v across kept verdicts, want silence (the catalog must not flap on a blip)", flips)
	}
}

// The same defect one seam out, where the harm lands: eligibleMembers drops
// every member whose backend reads offline, and the single-member group dies
// with the ticket's 503. Pre-fix the ONE timed-out probe empties the group.
func TestHealthTimeoutGroupStaysRoutable(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	back := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	members := groupOf(back)
	hc := NewHealthCache()
	h := &Handler{Health: hc}
	ctx := context.Background()

	if got := h.eligibleMembers(ctx, members); len(got) != 1 {
		t.Fatalf("healthy warm group = %d eligible, want 1", len(got))
	}

	f.delay.Store(oneSecondUs)
	ageEntry(t, hc, 1)
	got := h.eligibleMembers(ctx, members)
	if len(got) != 1 {
		t.Errorf("ONE timed-out probe emptied the group (eligible=%d, want 1) — the "+
			"spurious %q 503 of #312", len(got),
			"group \"x\" has no available member: every member is disabled, draining, or unhealthy")
		return
	}
	if got[0].ModelID != 7 {
		t.Errorf("survivor = model %d, want the member 7", got[0].ModelID)
	}
}

// The binding constraint, direction A: a NEVER-probed backend whose dial is
// refused is excluded on the FIRST probe, fast — tolerance never delays a
// hard failure. Green on base AND fix by design (the invariant the fix must
// not trade away).
func TestHealthRefusedExcludedOnFirstProbe(t *testing.T) {
	hc := NewHealthCache()
	b := store.Backend{ID: 1, BaseURL: deadHealthURL(t), Enabled: true}
	start := time.Now()
	e := hc.Status(context.Background(), []store.Backend{b})[1]
	if e.Online {
		t.Fatalf("refused backend = %+v, want offline", e)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("first probe of a powered-off engine took %v — exclusion must stay fast (#312 constraint)", elapsed)
	}
	h := &Handler{Health: hc}
	if got := h.eligibleMembers(context.Background(), groupOf(b)); len(got) != 0 {
		t.Errorf("powered-off engine stayed eligible (%d members), want 0", len(got))
	}
}

// The binding constraint, direction B: against a RECENTLY-online backend, a
// refused dial still flips offline immediately — the #312 tolerance is
// deadline-only and must never ride a dead engine. Green on base AND fix by
// design; a too-broad soft classifier (every error treated as "slow") dies
// here.
func TestHealthRefusedIgnoresSoftTolerance(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	live := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	hc := NewHealthCache()
	if e := hc.Status(context.Background(), []store.Backend{live})[1]; !e.Online {
		t.Fatalf("warm probe = %+v, want online", e)
	}

	// The engine vanishes entirely between probes: the stale entry now
	// points at a refused dial.
	dead := store.Backend{ID: 1, BaseURL: deadHealthURL(t), Enabled: true}
	ageEntry(t, hc, 1)
	e := hc.Status(context.Background(), []store.Backend{dead})[1]
	if e.Online {
		t.Errorf("recently-online backend survived a REFUSED probe (%+v) — tolerance must stay deadline-only", e)
	}
}

// The strike bound: a persistently timing-out engine is not tolerated
// forever. The first healthSoftStrikes-1 (=2) consecutive timeouts keep the
// verdict; the third stamps the offline they have been pointing at, and the
// #113 flip rides Changed exactly once. Pre-fix the FIRST strike already
// stamped offline (red on the keep legs).
func TestHealthTimeoutStrikeLimitFlipsOffline(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	b := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	hc := NewHealthCache()
	var flips []bool
	hc.Changed = func(_ store.Backend, online bool) { flips = append(flips, online) }
	if e := hc.Status(context.Background(), []store.Backend{b})[1]; !e.Online {
		t.Fatalf("warm probe = %+v, want online", e)
	}
	f.delay.Store(oneSecondUs)

	// Freezes healthSoftStrikes-1: consecutive timeouts a recent-good
	// verdict absorbs before the flip.
	for i := 1; i <= 2; i++ {
		ageEntry(t, hc, 1)
		if e := hc.Status(context.Background(), []store.Backend{b})[1]; !e.Online {
			t.Fatalf("consecutive timeout %d of the strike bound stamped %+v — the tolerance window is gone", i, e)
		}
	}

	// The bound-th consecutive timeout flips — sustained slowness is its
	// own verdict, and the catalog hook hears it once.
	ageEntry(t, hc, 1)
	if e := hc.Status(context.Background(), []store.Backend{b})[1]; e.Online {
		t.Errorf("third consecutive timeout kept the verdict — the strike bound never fires")
	}
	if len(flips) != 1 || flips[0] {
		t.Errorf("flips = %v, want exactly [false] (one flip, on exhaustion — no stray early flip)", flips)
	}
}

// Recovery needs ONE good probe: an offline engine that answers again flips
// back online immediately and the catalog hook hears the recovery. Green on
// base AND fix by design (the fix must not make recovery harder).
func TestHealthRecoveryFlipsBackOnline(t *testing.T) {
	f := newSlowHealthFixture(t)
	b := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	hc := NewHealthCache()
	var flips []bool
	hc.Changed = func(_ store.Backend, online bool) { flips = append(flips, online) }
	hc.mu.Lock()
	hc.entries[1] = HealthEntry{Online: false, Err: "dial tcp: connect: connection refused",
		At: time.Now().Add(-2 * HealthTTL)}
	hc.mu.Unlock()

	e := hc.Status(context.Background(), []store.Backend{b})[1]
	if !e.Online {
		t.Fatalf("recovered backend = %+v, want online after one good probe", e)
	}
	if len(flips) != 1 || !flips[0] {
		t.Errorf("flips = %v, want exactly [true] (the recovery the catalog re-push rides)", flips)
	}
}

// The mirror of recovery: a timeout must NEVER resurrect an OFFLINE verdict.
// A backend stamped offline moments ago (refused dial, strike exhaustion)
// that now merely times out is still offline — only a SUCCESSFUL probe
// flips it back, and the catalog hook stays silent until that real flip.
// Green on base AND fix by design; drops the prev.Online guard of the
// retention arm dies here (the timeout would ride the streak into an online
// verdict no good probe ever earned).
func TestHealthTimeoutNeverResurrectsOffline(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	f.delay.Store(oneSecondUs)
	hc := NewHealthCache()
	var flips []bool
	hc.Changed = func(_ store.Backend, online bool) { flips = append(flips, online) }

	// Stamped offline RECENTLY (inside the grace window, past the TTL so the
	// next Status really probes): the refusal happened, the engine has not
	// proven it is back.
	hc.mu.Lock()
	hc.entries[3] = HealthEntry{Online: false, Err: "dial tcp: connect: connection refused",
		At: time.Now()}
	hc.mu.Unlock()
	ageEntry(t, hc, 3)

	b3 := store.Backend{ID: 3, BaseURL: f.srv.URL, Enabled: true}
	e := hc.Status(context.Background(), []store.Backend{b3})[3]
	if e.Online {
		t.Errorf("an OFFLINE verdict was resurrected by a timed-out probe (%+v) — recovery needs a SUCCESSFUL probe, a timeout is not one", e)
	}
	if len(flips) != 0 {
		t.Errorf("Changed fired %v across a kept-offline verdict, want silence (offline stays offline until a good probe)", flips)
	}
}

// The fail-closed boundary: tolerance protects a LAST-KNOWN-GOOD verdict,
// it never invents one. (a) A never-probed backend that times out has no
// verdict to keep — it stays offline. (b) An online stamp from outside the
// grace window (a quiet relay whose knowledge is hours old) does not ride a
// timeout either. Green on base AND fix by design; (b) dies if the grace
// window is dropped.
func TestHealthTimeoutWithoutRecentGoodStaysClosed(t *testing.T) {
	shrinkProbeBudget(t)
	f := newSlowHealthFixture(t)
	f.delay.Store(oneSecondUs)
	hc := NewHealthCache()
	ctx := context.Background()

	// (a) never probed: the first probe times out with no history behind it.
	b := store.Backend{ID: 1, BaseURL: f.srv.URL, Enabled: true}
	if e := hc.Status(ctx, []store.Backend{b})[1]; e.Online {
		t.Errorf("never-probed backend timed out and stayed ONLINE (%+v) — tolerance invented a verdict where none existed", e)
	}

	// (b) an online verdict older than the grace window (5× the TTL): the
	// last time the relay KNEW this engine was online is not "moments ago".
	hc.mu.Lock()
	hc.entries[2] = HealthEntry{Online: true, At: time.Now().Add(-5 * HealthTTL)}
	hc.mu.Unlock()
	b2 := store.Backend{ID: 2, BaseURL: f.srv.URL, Enabled: true}
	if e := hc.Status(ctx, []store.Backend{b2})[2]; e.Online {
		t.Errorf("a %v-old online verdict rode a timed-out probe (%+v) — the grace window ended", 5*HealthTTL, e)
	}
}

// Constraint (4), verified not assumed: StatusCached NEVER probes — the
// listing paths answer from cached state only, so a dashboard poll can never
// turn into a dial (and the #312 verdict rules cannot leak into it through
// the back door). Green on base AND fix by design; a future edit that makes
// the listing path probe dies on the hit count and the elapsed bound.
func TestHealthStatusCachedNeverProbes(t *testing.T) {
	f := newSlowHealthFixture(t)
	// Armed trap: IF anything probed, it would cost ≥ this delay and bump
	// the hit counter.
	f.delay.Store(int64(300 * time.Millisecond))
	hc := NewHealthCache()
	hc.mu.Lock()
	hc.entries[2] = HealthEntry{Online: true, At: time.Now().Add(-10 * HealthTTL)} // stale last-known
	hc.mu.Unlock()
	bs := []store.Backend{
		{ID: 1, BaseURL: f.srv.URL, Enabled: true},  // never probed
		{ID: 2, BaseURL: f.srv.URL, Enabled: true},  // stale-but-known
		{ID: 3, BaseURL: f.srv.URL, Enabled: false}, // disabled (live fact)
		{ID: 4, BaseURL: "peer://9", Enabled: true}, // synthetic: channel, no probe
	}
	hc.Synthetic = func(store.Backend) bool { return true }

	start := time.Now()
	st := hc.StatusCached(bs)
	elapsed := time.Since(start)

	if n := f.hits.Load(); n != 0 {
		t.Errorf("StatusCached fired %d probe(s) — the listing path must NEVER probe (#312 constraint 4)", n)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("StatusCached took %v — it answers from cache, no probe budget is ever spent", elapsed)
	}
	if !st[1].Online {
		t.Errorf("never-probed = %+v, want the optimistic online", st[1])
	}
	if !st[2].Online {
		t.Errorf("stale entry = %+v, want the last-known online verdict", st[2])
	}
	if st[3].Online || st[3].Err != "backend disabled" {
		t.Errorf("disabled = %+v, want offline with the disabled note", st[3])
	}
	if !st[4].Online {
		t.Errorf("synthetic = %+v, want the live channel verdict (online)", st[4])
	}
}
