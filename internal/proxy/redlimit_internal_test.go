// Internal tests for the red gate's concurrency contract (ticket #26
// review): the caches must never do DB work under the gate mutex, and
// concurrent misses for one user must collapse into ONE ledger walk —
// N simultaneous requests from a red user may not stampede N heavy
// FedUserTotals query families onto the 4-conn pool.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

func TestRedVerdictSingleflight(t *testing.T) {
	d := testfixture.Migrated(t, "sf.db")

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
	d := testfixture.Migrated(t, "panic-cfg.db")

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
	d := testfixture.Migrated(t, "panic-verdict.db")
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
	d := testfixture.Migrated(t, "stall.db")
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
	d := testfixture.Migrated(t, "cfgmove.db")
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
	d := testfixture.Migrated(t, "cool.db")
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
	d := testfixture.Migrated(t, "leak.db")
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

// #204: a timed-out red-limit check must give its pooled connection back,
// not leave a helper goroutine parked on the wedged pool. Pre-fix the bound
// was callBounded's wall-clock race alone: the runner failed open on
// schedule, but the goroutine it abandoned sat in a bare store call with
// nothing able to cancel it, holding one of the pool's four connections
// until the store happened to finish. Four of those and the pool is gone —
// the feedback loop where slower checks time out more, hold more connections
// and time out even more. The fix gives the flight its own deadline-bound
// context, so the queued (or running) query stops AT the deadline and the
// connection returns.
//
// The pin is the accumulation itself: a one-connection pool held by an open
// tx for the whole loop, eight checks that each outlive their deadline, and
// a goroutine census afterwards. Every helper of a timed-out check must be
// gone by the time its verdict returns; eight that never left are the
// pre-fix shape, and the census counts them.
func TestRedTimedOutChecksReleaseTheirConnections(t *testing.T) {
	d := testfixture.Migrated(t, "wedged204.db")
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Wedge the pool: one connection, held by a tx that stays open for the
	// whole loop — every check query can do is queue for it.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	oldTO, oldCool := redStoreTimeout, redTimeoutCooldown
	redStoreTimeout = 80 * time.Millisecond
	redTimeoutCooldown = time.Nanosecond // re-arm every iteration: eight doomed flights
	defer func() {
		redStoreTimeout, redTimeoutCooldown = oldTO, oldCool
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	g := newRedGate(d)
	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	runtime.GC()
	base := runtime.NumGoroutine()
	const cycles = 8
	for i := 0; i < cycles; i++ {
		if retry, blocked := g.verdict(user, cfg); blocked || retry != 0 {
			t.Fatalf("cycle %d: wedged check = (%v,%v), want fail-open (0,false)", i, retry, blocked)
		}
		time.Sleep(50 * time.Millisecond) // the cancelled helper must be gone by now
	}
	time.Sleep(200 * time.Millisecond) // drain
	runtime.GC()
	if n := runtime.NumGoroutine(); n > base+4 {
		t.Errorf("goroutines after %d timed-out checks on a wedged pool = %d, baseline %d — "+
			"%d helpers are still parked on the pool: the deadline bounds the waiter, not the "+
			"query (#204)", cycles, n, base, n-base)
	}

	// And the pool recovers cleanly once the wedge is removed: the next
	// check runs, answers honestly (an empty ledger is not red) and does not
	// queue behind anything the timed-out flights left behind.
	tx.Rollback()
	done := make(chan bool, 1)
	go func() {
		_, blocked := g.verdict(user, cfg)
		done <- blocked
	}()
	select {
	case blocked := <-done:
		if blocked {
			t.Error("recovered check reported blocked on an empty ledger")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pool never recovered after the wedge was removed — a timed-out " +
			"check is still holding or queuing for its connection (#204)")
	}
}

// #204, the trap the fix must not fall into: the deadline belongs to the
// FLIGHT (the singleflight runner), never to the gate and never to any
// waiter. A gate-level context would be created once and expire once — the
// first timeout would poison every later check for the process's lifetime,
// turning a fail-open path into a fail-open-forever one. This drives two
// sequential flights past one deadline: the first stalls and fails open,
// the second runs against a healthy store and MUST get its honest verdict.
//
// Honest about what it is: a per-flight deadline is the NEW behaviour, so
// this test also passes against the pre-fix code (which had no context to
// poison at all). It is the pin that keeps the fix from regressing into
// the shared-context shape — it fails if the deadline ctx is hoisted out
// of runCheck — not fail-first evidence for #204 itself.
func TestRedCheckDeadlineBelongsToTheFlight(t *testing.T) {
	d := testfixture.Migrated(t, "flight204.db")
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Seeded debt so an honest check BLOCKS: limit 0 EUR, 5 EUR consumed.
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

	oldTO, oldCool := redStoreTimeout, redTimeoutCooldown
	redStoreTimeout = 150 * time.Millisecond
	redTimeoutCooldown = time.Nanosecond // the second flight may re-arm immediately
	defer func() {
		redStoreTimeout, redTimeoutCooldown = oldTO, oldCool
		redCheckProbe = nil
	}()

	// Flight one stalls past the deadline: the probe parks like a query
	// wedged on conn acquisition, ignoring ctx exactly as a bare store call
	// would. The entered handshake is the happens-before edge with the
	// deferred probe reset.
	entered := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	redCheckProbe = func() {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}

	g := newRedGate(d)
	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	done := make(chan [2]any, 1)
	go func() {
		retry, blocked := g.verdict(user, cfg)
		done <- [2]any{retry, blocked}
	}()
	<-entered
	select {
	case res := <-done:
		if res[1].(bool) || res[0].(time.Duration) != 0 {
			t.Errorf("stalled flight = %v, want fail-open (0,false)", res)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("flight one did not fail open at its deadline")
	}
	close(release)

	// Outlive the first flight's deadline by a margin, then fly again: the
	// second runner gets a FRESH deadline and the healthy store answers.
	// A ctx hoisted to the gate would already be expired here, and the
	// second check would fail open like the first — the poisoned-verdict
	// shape this test exists to refuse.
	time.Sleep(300 * time.Millisecond)
	second := make(chan [2]any, 1)
	go func() {
		retry, blocked := g.verdict(user, cfg)
		second <- [2]any{retry, blocked}
	}()
	select {
	case res := <-second:
		if !res[1].(bool) || res[0].(time.Duration) <= 0 {
			t.Errorf("second flight = %v, want blocked with a retry — the deadline must "+
				"belong to the flight, not the gate or an earlier timeout (#204)", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second flight hung — the runner after a timeout never came back")
	}
}

// scan2 #52: RedCheckUser runs store.UserByID — a bare *sql.DB read with no
// context — per transit frame. Under pool exhaustion it would park the
// transit frame indefinitely instead of failing open like the other red
// reads. The bounded-call wrapper must release it at the deadline.
func TestRedCheckUserPoolExhaustionFailsOpen(t *testing.T) {
	d := testfixture.Migrated(t, "exh.db")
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

// #218: the re-tag must keep BOTH the sentinel class and the underlying
// cause reachable. The cooldown keys off errors.Is(err, errBoundedTimeout),
// and the wrapped cause — which pass of the ledger walk failed, which
// driver error surfaced it — is only recoverable through the chain. The
// #204 line wrapped the cause with %v, which left it as text in the log
// line and nothing else: errors.Is/As could not see it.
type retagDriverErr struct{ pass string }

func (e *retagDriverErr) Error() string { return "driver failed in pass " + e.pass }

func TestRetagDeadlineKeepsClassAndCause(t *testing.T) {
	// The shape a cancelled query leaves behind: the flight's deadline plus
	// a typed driver error from the pass that was running when it fired.
	storeErr := fmt.Errorf("query usage_ledger: %w: %w", context.DeadlineExceeded, &retagDriverErr{pass: "peer totals"})
	tagged := retagDeadline(storeErr)

	if !errors.Is(tagged, errBoundedTimeout) {
		t.Errorf("re-tag lost the bounded-timeout class — the cooldown would not arm: %v", tagged)
	}
	if !errors.Is(tagged, context.DeadlineExceeded) {
		t.Errorf("the deadline cause is unreachable through the chain (#218): %v", tagged)
	}
	var target *retagDriverErr
	if !errors.As(tagged, &target) {
		t.Errorf("the typed driver cause is unreachable through the chain (#218): %v", tagged)
	} else if target.pass != "peer totals" {
		t.Errorf("errors.As recovered the wrong error: %+v", target)
	}
	// The log text must not move: the fail-open line prints this value with
	// %v, and keeping the log class is half of what the re-tag is for.
	if want := errBoundedTimeout.Error() + ": " + storeErr.Error(); tagged.Error() != want {
		t.Errorf("log text moved: got %q, want %q", tagged.Error(), want)
	}
}

// #218: the #204 comment claimed a cancelled context kills a check that
// ignores it. Go cannot kill a goroutine — an ignored-ctx call keeps
// holding its pooled connection until it finishes on its own, which is
// exactly what this file's own callBounded/redStoreTimeout comments say.
// Source-pin so the overstatement cannot come back and the caveat cannot
// be dropped (features_test.go's read-the-source pattern).
func TestRedLimitCommentDoesNotOverstateCancel(t *testing.T) {
	b, err := os.ReadFile("redlimit.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "is killed when the runner gives up") {
		t.Error("the #204 comment overstates cancel again: Go cannot kill a goroutine (#218)")
	}
	if !strings.Contains(s, "Cancelling does NOT kill") {
		t.Error("the non-cancellable caveat is gone — it must sit next to the deadline comment (#218)")
	}
}

// #292: the settings-block read must bound itself the way #204 bounded the
// ledger walk. Pre-fix the only bound was callBounded's wall-clock race:
// the runner failed open on schedule, but the helper goroutine it
// abandoned sat in a bare db.Query queued for a connection — the wall
// clock freed the WAITER, not the QUERY, and the queue replayed against
// the pool exactly when it recovered. The flight's own deadline ctx stops
// the queued read at the deadline (database/sql honors ctx during conn
// acquisition — stdlib, driver-independent), so the helper is gone when
// the call returns.
//
// The pin is the census itself: a one-connection pool held by an open tx
// for the whole loop, six config() calls that each outlive their deadline
// (fail-open every time — the outcome must not move), and a goroutine
// count afterwards. Plus a recovery leg: with the wedge removed the next
// flight must get a FRESH deadline and answer honestly — a ctx hoisted to
// the gate would already be expired there (the #204 poisoned-verdict
// shape), which is the second direction this pin refuses.
//
// Honest about what it is: against the pre-fix code the census leg is the
// fail-first evidence (six helpers park and the count reddens); the
// recovery leg also passes pre-fix (no ctx to poison) — it guards the
// fix from regressing into the shared-context shape, the same honest
// disclosure TestRedCheckDeadlineBelongsToTheFlight carries.
func TestRedConfigTimeoutReleasesItsHelper(t *testing.T) {
	d := testfixture.Migrated(t, "cfgwedge292.db")

	// Seed a known block so the recovery leg can prove an honest answer.
	if err := store.PutFedRedLimitConfig(d, store.FedRedLimitConfig{
		Limit: 42, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}

	// Wedge the pool: one connection, held by a tx that stays open for the
	// whole loop — every settings read can do is queue for it.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	oldTO, oldTTL := redStoreTimeout, RedTTL
	redStoreTimeout = 80 * time.Millisecond
	// A negative TTL makes the cache never valid: EVERY cycle must fly its
	// own read (a positive TTL would let the later cycles hit the previous
	// cycle's cached ok=false entry within milliseconds of the publish —
	// the first version of this pin did exactly that and censused one
	// helper instead of six).
	RedTTL = -time.Millisecond
	defer func() {
		redStoreTimeout, RedTTL = oldTO, oldTTL
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	g := newRedGate(d)
	runtime.GC()
	base := runtime.NumGoroutine()
	const cycles = 6
	for i := 0; i < cycles; i++ {
		if _, ok := g.config(); ok {
			t.Fatalf("cycle %d: wedged settings read answered ok=true — the fail-open contract moved", i)
		}
	}
	time.Sleep(200 * time.Millisecond) // helpers released at the deadline must be gone by now
	runtime.GC()
	if n := runtime.NumGoroutine(); n > base+2 {
		t.Errorf("goroutines after %d timed-out settings reads on a wedged pool = %d, baseline %d — "+
			"%d helpers are still parked in the bare read: the wall clock bounds the waiter, not the query (#292)",
			cycles, n, base, n-base)
	}

	// Recovery leg: the wedge is removed, the next flight runs under a fresh
	// deadline and must answer honestly with the seeded block.
	tx.Rollback()
	done := make(chan bool, 1)
	go func() {
		cfg, ok := g.config()
		_ = cfg
		done <- ok
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Error("recovered settings read failed — the flight after a timeout never got its honest answer (#292)")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pool never recovered after the wedge was removed — a timed-out settings read is still queuing for its connection (#292)")
	}
}

// #292, the healthy direction of the singleflight interaction: N concurrent
// misses on the settings block collapse into ONE real read, and every
// waiter receives the SAME published entry — the flight (and its ctx) is
// shared by construction, never per-waiter, which is the property the
// adjudication rests on when it says a waiter cannot fail the read for
// the others. Green at birth against the pre-fix code too (the collapse
// predates the ctx — the honest disclosure TestRedCheckDeadlineBelongsToTheFlight
// carries); its teeth are protecting the conversion from regressing into a
// stampede and pinning the published-entry integrity. Shape mirrors
// TestRedVerdictSingleflight.
func TestRedConfigSingleflightSharesOneRead(t *testing.T) {
	d := testfixture.Migrated(t, "cfgsf292.db")
	if err := store.PutFedRedLimitConfig(d, store.FedRedLimitConfig{
		Limit: 42, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow7D}); err != nil {
		t.Fatal(err)
	}

	g := newRedGate(d)
	const n = 8
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	// The first REAL read announces itself and holds the slot inside the
	// bounded call; every other caller has already arrived at config() by
	// then, so with dedupe intact they all park on the runner's channel
	// and exactly ONE read ever runs. With the collapse broken, calls == n.
	redConfigProbe = func() {
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
	}
	defer func() { redConfigProbe = nil }()

	var wg sync.WaitGroup
	arrived := make(chan struct{}, n)
	results := make(chan store.FedRedLimitConfig, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			arrived <- struct{}{}
			cfg, ok := g.config()
			if !ok {
				t.Errorf("settings waiter got ok=false on a healthy store")
			}
			results <- cfg
		}()
	}
	for i := 0; i < n; i++ {
		<-arrived
	}
	<-started // the one runner is inside the read, holding the slot
	close(release)
	wg.Wait()
	close(results)

	if got := calls.Load(); got != 1 {
		t.Fatalf("settings reads = %d, want 1 (stampede: the settings singleflight broke)", got)
	}
	for cfg := range results {
		if cfg.Limit != 42 || cfg.Unit != store.FedRedUnitEUR || cfg.Window != store.FedRedWindow7D {
			t.Errorf("waiter received %+v, want the seeded block — the published entry diverged per waiter", cfg)
		}
	}
	g.mu.Lock()
	slot := g.cfgCall
	g.mu.Unlock()
	if slot != nil {
		t.Error("cfgCall slot left registered after the flight — later callers would park forever")
	}
}

// #292 fix-forward (review item): the verdict cooldown arms off the ERROR
// CLASS, and the class is decided INSIDE the bounded call — the #204/#218
// re-tag turns a store-side context.DeadlineExceeded into errBoundedTimeout
// so the publish defer's errors.Is sees the stall class and arms g.cool[id].
// This pin drives runCheck DIRECTLY with a check whose injected
// context.DeadlineExceeded lands IMMEDIATELY and asserts the arm.
//
// Why the injected error makes the select ordering STRUCTURAL: callBounded
// races fn's result against a redStoreTimeout wall (default 10 s). The
// injected error returns microseconds after the helper spawns, so the done
// channel lands long before the wall can — the race is decided, not
// scheduled. The pin is doubly safe: on the shipped code BOTH orderings
// arm the cooldown (done-win → the re-tagged class; the absurd ≥10 s
// freeze in which the wall wins → errBoundedTimeout straight from
// callBounded), so its verdict never rests on elapsed time. On the M6
// mutant (the runCheck re-tag dropped) the done-win path hands the defer a
// RAW context.DeadlineExceeded, errors.Is(err, errBoundedTimeout) fails,
// cool[id] stays unarmed — and every subsequent request during a sustained
// stall spawns a fresh doomed runner, the #40 feedback loop
// TestRedTimeoutCooldownSuppressesRunners documents. The real-stall census
// runs showed the wall winning 6/6: the deadline-first inversion this pin
// exercises is rare, structurally possible, and unreachable by any
// wedge-based test (those always let the wall win).
//
// Zero sleeps, zero timers, zero randomness in the verdict: the existence
// of g.cool[id] on a freshly built gate can only have been set by THIS
// call. The companion assertions (fail-open answer, closed channel, cleared
// slot) are the sibling pins' wedge hygiene, timing-free.
func TestRedDeadlineErrorArmsTheCooldown(t *testing.T) {
	d := testfixture.Migrated(t, "cooldownarm292.db")
	g := newRedGate(d)

	const id = int64(777)
	ch := make(chan struct{})
	g.mu.Lock()
	g.inflight[id] = ch // registered the way verdictKeyed does before the flight
	g.mu.Unlock()

	retry, blocked := g.runCheck(id,
		store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D},
		ch,
		func(ctx context.Context) (bool, time.Duration, error) {
			return false, 0, context.DeadlineExceeded // the flight's deadline aborted the query
		})
	if retry != 0 || blocked {
		t.Errorf("deadline-aborted check = (%v,%v), want fail-open (0,false)", retry, blocked)
	}
	select {
	case <-ch:
	default:
		t.Error("waiters' channel not closed — the flight wedged instead of publishing its failure")
	}
	g.mu.Lock()
	_, armed := g.cool[id]
	inflight := len(g.inflight)
	g.mu.Unlock()
	if !armed {
		t.Fatal("a context.DeadlineExceeded out of the store call did NOT arm the cooldown: " +
			"errors.Is(err, errBoundedTimeout) failed on the raw class — a sustained stall would " +
			"spawn a fresh doomed runner per request (#40 class; guarded by the #204/#218 re-tag)")
	}
	if inflight != 0 {
		t.Errorf("inflight slot left registered after the failed flight (%d)", inflight)
	}
}
