// Internal tests for the red gate's concurrency contract (ticket #26
// review): the caches must never do DB work under the gate mutex, and
// concurrent misses for one user must collapse into ONE ledger walk —
// N simultaneous requests from a red user may not stampede N heavy
// FedUserTotals query families onto the 4-conn pool.
package proxy

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestRedVerdictSingleflight(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/sf.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutFedRedLimitConfig(d, store.FedRedLimitConfig{
		Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: u.ID, ModelID: 1,
		Endpoint: "chat", FedDirection: "consumed", CostTotal: 5_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	h := New(d, nil, false) // the recorder is not on the redCheck path

	// The probe turns the runner's ledger walk into a stall it holds the
	// singleflight slot inside: the first caller announces itself and
	// waits for release. Every other goroutine has already arrived at
	// redCheck by then, so with dedupe intact they all park on the
	// runner's channel and exactly ONE real check ever runs. With dedupe
	// broken every goroutine runs its own check → calls == N.
	const n = 16
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	redCheckProbe = func() {
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
	}
	defer func() { redCheckProbe = nil }()

	var wg sync.WaitGroup
	arrived := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			arrived <- struct{}{}
			retry, blocked := h.redCheck(user)
			if !blocked || retry <= 0 {
				t.Errorf("red user not blocked (retry=%v)", retry)
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-arrived
	}
	<-started // the runner is inside the walk, holding the slot
	close(release)
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("ledger walks = %d, want 1 (stampede: per-user dedupe broken)", got)
	}
	// The published verdict is shared: a later request reads the cache
	// (no new walk) and still sees the block.
	if _, blocked := h.redCheck(user); !blocked {
		t.Fatal("cached verdict must still block")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cached read ran a second walk (calls=%d)", got)
	}
}

// A panicking store call must never wedge the singleflight: the runner's
// channel is closed and its map entry cleared on EVERY exit (defer), so
// later requests re-run the check instead of parking on a dead runner
// forever. A panic is a failed check: fail open, do not cache.
func TestRedConfigPanicDoesNotWedge(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/panic-cfg.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	g := newRedGate(d)
	redConfigProbe = func() { panic("boom: settings store on fire") }
	defer func() { redConfigProbe = nil }()

	// The panic must not escape, and the caller fails open (ok=false).
	if _, ok := g.config(); ok {
		t.Fatal("panicking settings read must fail open (ok=false)")
	}
	g.mu.Lock()
	slot := g.cfgCall
	g.mu.Unlock()
	if slot != nil {
		t.Fatal("cfgCall slot left registered after panic: later callers would park forever")
	}
	// A later call must land without hanging (the failed read is cached for
	// the TTL): proof the waiters' channel was closed and the slot cleared.
	done := make(chan bool, 1)
	go func() { _, ok := g.config(); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Error("second panicking read reported ok=true")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config() wedged after the first panic")
	}
}

func TestRedVerdictPanicDoesNotWedge(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/panic-verdict.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	g := newRedGate(d)
	redCheckProbe = func() { panic("boom: ledger walk on fire") }
	defer func() { redCheckProbe = nil }()

	cfg := store.FedRedLimitConfig{Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	// The panic must not escape and the request fails open (not blocked).
	if retry, blocked := g.verdict(user, cfg); blocked || retry != 0 {
		t.Fatalf("panicking check must fail open, got retry=%v blocked=%v", retry, blocked)
	}
	g.mu.Lock()
	inflight := len(g.inflight)
	g.mu.Unlock()
	if inflight != 0 {
		t.Fatalf("inflight slot left registered after panic (%d): waiters would park forever", inflight)
	}
	// The next request becomes a fresh runner (probe panics again) and must
	// land without hanging.
	done := make(chan bool, 1)
	go func() { _, blocked := g.verdict(user, cfg); done <- blocked }()
	select {
	case blocked := <-done:
		if blocked {
			t.Error("panicking check reported blocked; fail-open violated")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("verdict() wedged after the first panic")
	}
	// A panic must not publish a verdict: the cache stays empty so the next
	// healthy run recomputes honestly.
	g.mu.Lock()
	cached := len(g.verdicts)
	g.mu.Unlock()
	if cached != 0 {
		t.Errorf("panicking check cached a verdict (%d entries)", cached)
	}
}

// #40 (finding 16): a stalled store call (pool exhaustion — the queries
// take a bare *sql.DB and cannot be cancelled) must not hang the runner
// and its waiters forever. The bounded call fails the check open at the
// deadline and frees the singleflight slot.
func TestRedStoreCallTimeoutFailsOpen(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/stall.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	old := redStoreTimeout
	redStoreTimeout = 100 * time.Millisecond
	defer func() { redStoreTimeout = old }()

	g := newRedGate(d)
	// The probe stands in for a query wedged on conn acquisition: it parks
	// until the test releases it (production would keep waiting for the
	// pool; the GATE must not). The entered handshake is also the test's
	// happens-before edge with the helper goroutine's read of the probe
	// hook — without it the deferred hook reset below races the parked
	// goroutine under -race.
	entered := make(chan struct{})
	release := make(chan struct{})
	redCheckProbe = func() { close(entered); <-release }
	defer func() { redCheckProbe = nil }()

	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	done := make(chan [2]any, 1)
	go func() {
		retry, blocked := g.verdict(user, cfg)
		done <- [2]any{retry, blocked}
	}()
	<-entered // the walk is now wedged inside the store call
	var res [2]any
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("verdict() hung on a stalled store call — the timeout bound is not working")
	}
	close(release) // let the abandoned helper finish (it lands nowhere: done is buffered)
	if res[1].(bool) || res[0].(time.Duration) != 0 {
		t.Errorf("stalled check = %v, want fail-open (0,false)", res)
	}
	g.mu.Lock()
	inflight := len(g.inflight)
	cached := len(g.verdicts)
	g.mu.Unlock()
	if inflight != 0 {
		t.Errorf("inflight slot left after timeout (%d): waiters would park", inflight)
	}
	if cached != 0 {
		t.Errorf("timed-out check cached a verdict (%d)", cached)
	}
}

// #40 (finding 15): a verdict computed under an OLD settings block must
// not be published as fresh. If config() moves (refresh lands) while the
// ledger walk runs, caching the old-cfg verdict with at=now would enforce
// the wrong limit/unit/window for a full RedTTL after the change.
func TestRedVerdictNotPublishedAfterCfgMove(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cfgmove.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	g := newRedGate(d)
	oldCfg := store.FedRedLimitConfig{Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	g.cfg = &redCfgEntry{cfg: oldCfg, ok: true, at: time.Now()}

	// Mid-walk, the settings block moves (simulating the refresh that a
	// concurrent config() miss would publish): the runner still computes
	// under oldCfg, but must NOT cache the result.
	redCheckProbe = func() {
		g.mu.Lock()
		g.cfg = &redCfgEntry{
			cfg: store.FedRedLimitConfig{Limit: 500, Unit: store.FedRedUnitTokens, Window: store.FedRedWindow7D},
			ok:  true, at: time.Now(),
		}
		g.mu.Unlock()
	}
	defer func() { redCheckProbe = nil }()

	retry, blocked := g.verdict(user, oldCfg)
	// This request still gets its honest answer (at most one late).
	_ = retry
	_ = blocked
	g.mu.Lock()
	cached := len(g.verdicts)
	g.mu.Unlock()
	if cached != 0 {
		t.Errorf("stale-cfg verdict was cached (%d entries) — it would stand a full RedTTL after the change", cached)
	}
}

// #40 (ocr round, finding 10): after a check timeout the user's runner
// must stay cooled down. Without the cooldown, a sustained pool stall
// clears the singleflight slot on every timeout and EVERY request spawns
// a fresh doomed runner + abandoned goroutine — the wedge becomes a
// goroutine/query generator.
func TestRedTimeoutCooldownSuppressesRunners(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cool.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	oldTO := redStoreTimeout
	redStoreTimeout = 50 * time.Millisecond
	defer func() { redStoreTimeout = oldTO }()
	oldCool := redTimeoutCooldown
	redTimeoutCooldown = time.Hour // one long cooldown for the whole test
	defer func() { redTimeoutCooldown = oldCool }()

	g := newRedGate(d)
	var calls atomic.Int64
	release := make(chan struct{})
	redCheckProbe = func() {
		calls.Add(1)
		<-release // stand in for a query wedged on conn acquisition
	}
	defer func() { redCheckProbe = nil }()

	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	// First verdict: runner arms, stalls, times out fail-open.
	if retry, blocked := g.verdict(user, cfg); blocked || retry != 0 {
		t.Errorf("stalled check = (%v,%v), want fail-open (0,false)", retry, blocked)
	}
	// Second verdict: cooled down — answers immediately WITHOUT arming a
	// new runner (the probe count must stay at one).
	done := make(chan [2]any, 1)
	go func() {
		retry, blocked := g.verdict(user, cfg)
		done <- [2]any{retry, blocked}
	}()
	select {
	case res := <-done:
		if res[1].(bool) || res[0].(time.Duration) != 0 {
			t.Errorf("cooled verdict = %v, want fail-open (0,false)", res)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("cooled verdict did not return immediately — the runner re-armed")
	}
	close(release) // let the stalled first runner finish (its result lands nowhere)
	if got := calls.Load(); got != 1 {
		t.Errorf("store probe calls = %d, want exactly 1 (cooldown must not re-arm)", got)
	}
	g.mu.Lock()
	inflight := len(g.inflight)
	cached := len(g.verdicts)
	g.mu.Unlock()
	if inflight != 0 {
		t.Errorf("inflight slot left after timeout (%d)", inflight)
	}
	if cached != 0 {
		t.Errorf("timed-out check cached a verdict (%d)", cached)
	}
}

// Leak scan (#40 ocr round): the timeout path abandons the helper goroutine
// only for as long as the store stays wedged — once the stall clears, the
// helper completes and nothing accumulates. Twenty stall/release cycles
// must land back at the baseline goroutine count.
func TestRedTimeoutNoGoroutineLeak(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/leak.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	oldTO := redStoreTimeout
	redStoreTimeout = 30 * time.Millisecond
	defer func() { redStoreTimeout = oldTO }()
	oldCool := redTimeoutCooldown
	redTimeoutCooldown = time.Nanosecond // cooldown irrelevant here
	defer func() { redTimeoutCooldown = oldCool }()

	g := newRedGate(d)
	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	runtime.GC()
	base := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		release := make(chan struct{})
		entered := make(chan struct{})
		redCheckProbe = func() { <-release; close(entered) }
		g.verdict(user, cfg) // times out; helper parks on release
		close(release)       // store "unblocks": the abandoned helper finishes
		<-entered            // helper left the probe: no read of the global races the next write
	}
	redCheckProbe = nil
	time.Sleep(200 * time.Millisecond) // let released helpers drain
	runtime.GC()
	if n := runtime.NumGoroutine(); n > base+5 {
		t.Errorf("goroutines after 20 stall/release cycles = %d, baseline %d — helpers leaked", n, base)
	}
}

// scan2 #52: RedCheckUser runs store.UserByID — a bare *sql.DB read with no
// context — per transit frame. Under pool exhaustion it would park the
// transit frame indefinitely instead of failing open like the other red
// reads. The bounded-call wrapper must release it at the deadline.
func TestRedCheckUserPoolExhaustionFailsOpen(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/exh.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: d, red: newRedGate(d)}

	// Wedge the pool: one connection allowed, held open by an in-flight
	// transaction — the transit user read can never get a conn.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	old := redStoreTimeout
	redStoreTimeout = 150 * time.Millisecond
	defer func() {
		redStoreTimeout = old
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	done := make(chan [2]any, 1)
	go func() {
		retry, blocked := h.RedCheckUser(u.ID)
		done <- [2]any{retry, blocked}
	}()
	select {
	case res := <-done:
		if res[1].(bool) || res[0].(time.Duration) != 0 {
			t.Errorf("stalled transit user read = %v, want fail-open (0,false)", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RedCheckUser parked on the exhausted pool — the bounded read is not working")
	}

	// ocr round: the next frame during the cooldown must fail open
	// IMMEDIATELY — no fresh helper may park on the pool per transit frame
	// (that abandoned queue is what replays against the pool exactly when
	// it recovers). redStoreTimeout is 150 ms here, so any real attempt
	// would measurably exceed the 50 ms budget.
	start := time.Now()
	if retry, blocked := h.RedCheckUser(u.ID); retry != 0 || blocked {
		t.Errorf("cooled transit check = %v/%v, want fail-open (0,false)", retry, blocked)
	}
	if el := time.Since(start); el > 50*time.Millisecond {
		t.Errorf("cooled transit check took %v — the cooldown did not skip the doomed query", el)
	}
}
