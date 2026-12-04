// Queue-core tests (ticket #33): pure in-memory, no HTTP. Durations are the
// env-tunable knobs shrunk to test size (the spec's "short env-tuned
// durations" option — a fake clock and real timers would desync).
package admission

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type attempt struct {
	rel func()
	err error
}

// startAcquire launches a non-blocking Acquire; the channel reports the
// outcome exactly once.
func startAcquire(m *Manager, spec Spec, uid int64) <-chan attempt {
	ch := make(chan attempt, 1)
	go func() {
		rel, err := m.Acquire(context.Background(), spec, uid)
		ch <- attempt{rel, err}
	}()
	return ch
}

// mustAcquire waits for a successful acquire (test fails on error/timeout).
func mustAcquire(t *testing.T, m *Manager, spec Spec, uid int64) func() {
	t.Helper()
	return waitAcquired(t, startAcquire(m, spec, uid), 3*time.Second)
}

func waitAcquired(t *testing.T, a <-chan attempt, d time.Duration) func() {
	t.Helper()
	select {
	case at := <-a:
		if at.err != nil {
			t.Fatalf("acquire failed: %v", at.err)
		}
		return at.rel
	case <-time.After(d):
		t.Fatal("expected acquire to be released, still waiting")
	}
	return nil
}

// expectWaiting asserts the attempt has NOT completed within d.
func expectWaiting(t *testing.T, a <-chan attempt, d time.Duration) {
	t.Helper()
	select {
	case at := <-a:
		t.Fatalf("expected still queued, got err=%v released=%v", at.err, at.rel != nil)
	case <-time.After(d):
	}
}

// waitQueued blocks until the model's waiting depth reaches n. startAcquire
// spawns a goroutine, so two startAcquire calls race for the lock — this is
// the only way to PROVE the enqueue order before asserting FIFO behaviour.
func waitQueued(t *testing.T, m *Manager, modelID int64, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if q, _ := m.Snapshot(modelID); q >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued depth never reached %d", n)
		}
		time.Sleep(time.Millisecond)
	}
}

// expectErr waits for a specific rejection.
func expectErr(t *testing.T, a <-chan attempt, want error) {
	t.Helper()
	select {
	case at := <-a:
		if !errors.Is(at.err, want) {
			t.Fatalf("err=%v want %v", at.err, want)
		}
		if at.rel != nil {
			at.rel()
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected error %v, nothing arrived", want)
	}
}

func testMgr(k Knobs) *Manager {
	if k.MaxWait == 0 {
		k.MaxWait = 5 * time.Second
	}
	if k.RetryAfter == 0 {
		k.RetryAfter = time.Second
	}
	return New(k)
}

func spec(limit int64) Spec {
	return Spec{ModelID: 1, ConcurrencyLimit: limit}
}

// ---- AC: concurrency_limit = 0 + fast-pass off → pass-through ----------

func TestGateDisabledPassthrough(t *testing.T) {
	m := testMgr(Knobs{})
	s := spec(0) // no gate, mode off
	rels := []func(){}
	for i := 0; i < 8; i++ {
		rels = append(rels, mustAcquire(t, m, s, 1))
	}
	if q, armed := m.Snapshot(1); q != 0 || armed {
		t.Fatalf("pass-through must not queue: queued=%d armed=%v", q, armed)
	}
	for _, r := range rels {
		r()
	}
}

// ---- AC: limit N: request N+1 waits, starts when a slot frees, FIFO ----

func TestFIFOWaitAndRelease(t *testing.T) {
	m := testMgr(Knobs{})
	s := spec(2)
	a := mustAcquire(t, m, s, 1)
	b := mustAcquire(t, m, s, 1)
	c := startAcquire(m, s, 1)
	waitQueued(t, m, 1, 1) // c's enqueue is confirmed before d arrives
	d := startAcquire(m, s, 1)
	waitQueued(t, m, 1, 2)
	if q, _ := m.Snapshot(1); q != 2 {
		t.Fatalf("queued=%d want 2", q)
	}
	a()
	rc := waitAcquired(t, c, time.Second) // FIFO: C (arrived first) goes first
	expectWaiting(t, d, 50*time.Millisecond)
	b()
	rd := waitAcquired(t, d, time.Second)
	rc()
	rd()
	if q, _ := m.Snapshot(1); q != 0 {
		t.Fatalf("queued=%d want 0 after drain", q)
	}
}

// ---- AC: queue depth defaults to the gate limit; QUEUE_MAX_WAITING
// overrides; full → ErrQueueFull; priority exempt from the cap ----------

func TestQueueFullDefaultDepth(t *testing.T) {
	m := testMgr(Knobs{})
	s := spec(1) // depth defaults to 1
	a := mustAcquire(t, m, s, 1)
	b := startAcquire(m, s, 1) // fills the depth-1 waiting room
	expectWaiting(t, b, 50*time.Millisecond)
	c := startAcquire(m, s, 1)
	expectErr(t, c, ErrQueueFull)
	a()
	waitAcquired(t, b, time.Second)
}

func TestQueueFullMaxWaitingOverride(t *testing.T) {
	m := testMgr(Knobs{MaxWaiting: 3})
	s := spec(1)
	a := mustAcquire(t, m, s, 1)
	waiting := []<-chan attempt{}
	for i := 0; i < 3; i++ {
		w := startAcquire(m, s, 1)
		expectWaiting(t, w, 30*time.Millisecond)
		waiting = append(waiting, w)
	}
	expectErr(t, startAcquire(m, s, 1), ErrQueueFull)
	a()
	for _, w := range waiting {
		rel := waitAcquired(t, w, 2*time.Second)
		rel()
	}
}

func TestPriorityExemptFromDepth(t *testing.T) {
	m := testMgr(Knobs{})
	s := Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}
	a := mustAcquire(t, m, s, 1)
	b := startAcquire(m, s, 1) // batch fills the depth-1 room
	expectWaiting(t, b, 50*time.Millisecond)
	// A priority request still enqueues (front class) when the queue is full.
	o := startAcquire(m, s, 7)
	expectWaiting(t, o, 50*time.Millisecond)
	if q, _ := m.Snapshot(1); q != 2 {
		t.Fatalf("queued=%d want 2 (priority never 429s)", q)
	}
	a()
	// The priority head releases first.
	ro := waitAcquired(t, o, time.Second)
	ro()
	rb := waitAcquired(t, b, time.Second)
	rb()
}

// ---- AC: wait timeout → ErrQueueTimeout --------------------------------

func TestWaitTimeout(t *testing.T) {
	m := testMgr(Knobs{MaxWait: 120 * time.Millisecond})
	s := spec(1)
	a := mustAcquire(t, m, s, 1)
	b := startAcquire(m, s, 1)
	expectErr(t, b, ErrQueueTimeout)
	a()
	// The expired waiter left the queue: a fresh request now takes the slot.
	c := startAcquire(m, s, 1)
	waitAcquired(t, c, time.Second)
}

// ---- AC: client abort while queued → removed, no slot leak -------------

func TestClientAbortRemovesWaiter(t *testing.T) {
	m := testMgr(Knobs{})
	s := spec(1)
	a := mustAcquire(t, m, s, 1)
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan attempt, 1)
	go func() {
		rel, err := m.Acquire(ctx, s, 1)
		gone <- attempt{rel, err}
	}()
	expectWaiting(t, gone, 60*time.Millisecond)
	if q, _ := m.Snapshot(1); q != 1 {
		t.Fatalf("queued=%d want 1", q)
	}
	cancel()
	at := <-gone
	if !errors.Is(at.err, context.Canceled) {
		t.Fatalf("err=%v want context.Canceled", at.err)
	}
	if at.rel != nil {
		t.Fatal("aborted waiter must not hold a slot")
	}
	if q, _ := m.Snapshot(1); q != 0 {
		t.Fatalf("queued=%d want 0 after abort", q)
	}
	// No ghost ahead of the next arrival: it waits only for A's slot.
	c := startAcquire(m, s, 1)
	expectWaiting(t, c, 50*time.Millisecond)
	a()
	waitAcquired(t, c, time.Second)
}

// ---- AC: owner fast-pass overtakes queued batch; allowlist extends -----

func TestOwnerFastPassOvertakes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		spec    Spec
		ownerID int64
		prioID  int64
		off     bool
	}{
		{"owner", Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}, 7, 7, false},
		{"allowlist", Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeAllowlist, OwnerUserID: 7,
			FastpassUserIDs: []int64{9}}, 7, 9, false},
		{"off-mode", Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOff, OwnerUserID: 7}, 7, 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// MaxWaiting above the test's waiting depth so the off-mode
			// case (owner is plain batch there) is not rejected by the
			// depth cap — the depth cap has its own tests.
			m := testMgr(Knobs{MaxWaiting: 5})
			a := mustAcquire(t, m, tc.spec, 1) // batch occupies the only slot
			b := startAcquire(m, tc.spec, 1)   // batch queued first
			expectWaiting(t, b, 40*time.Millisecond)
			o := startAcquire(m, tc.spec, tc.prioID) // priority arrives later
			expectWaiting(t, o, 40*time.Millisecond)
			a()
			if tc.off {
				// Fast-pass off: strict FIFO — the earlier batch request wins.
				rb := waitAcquired(t, b, time.Second)
				rb()
				ro := waitAcquired(t, o, time.Second)
				ro()
				return
			}
			ro := waitAcquired(t, o, time.Second) // priority jumps the batch queue
			ro()
			rb := waitAcquired(t, b, time.Second)
			rb()
		})
	}
}

// ---- AC: two simultaneous priority requests keep arrival order ---------

func TestPriorityFIFONoReversal(t *testing.T) {
	m := testMgr(Knobs{})
	s := Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}
	a := mustAcquire(t, m, s, 1)
	p1 := startAcquire(m, s, 7)
	waitQueued(t, m, 1, 1) // p1's enqueue is confirmed before p2 arrives
	p2 := startAcquire(m, s, 7)
	waitQueued(t, m, 1, 2)
	a()
	r1 := waitAcquired(t, p1, time.Second)
	// p1 got the slot first. Release it: p2 (the later arrival) must be
	// next — if the order had been reversed, p1 would never have been the
	// one to acquire at all.
	r1()
	r2 := waitAcquired(t, p2, time.Second)
	r2()
}

// ---- AC: fastpass_slots P: batch head over priority head at the cap;
// spill when the batch queue is empty; no preemption; P=0 unlimited -----

func TestPriorityCapBatchHeadAtCap(t *testing.T) {
	m := testMgr(Knobs{Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 3, FastpassMode: ModeOwner, OwnerUserID: 7, FastpassSlots: 1}
	o1 := mustAcquire(t, m, s, 7) // priority running (P=1 reached)
	b1 := mustAcquire(t, m, s, 1)
	b2 := mustAcquire(t, m, s, 1) // running = 3 = limit
	o2 := startAcquire(m, s, 7)   // priority queued at the cap
	expectWaiting(t, o2, 30*time.Millisecond)
	b3 := startAcquire(m, s, 1) // batch queued behind
	expectWaiting(t, b3, 30*time.Millisecond)
	b1() // a BATCH slot frees while the cap is still held by o1
	// Release picks the BATCH head over the priority head: batch keeps
	// limit − P slots under a priority flood.
	rb3 := waitAcquired(t, b3, time.Second)
	expectWaiting(t, o2, 60*time.Millisecond)
	rb3()
	// Now the batch queue is empty again: the priority head may spill.
	ro2 := waitAcquired(t, o2, time.Second)
	ro2()
	o1()
	b2()
}

func TestPrioritySpillWhenBatchEmpty(t *testing.T) {
	m := testMgr(Knobs{Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 3, FastpassMode: ModeOwner, OwnerUserID: 7, FastpassSlots: 1}
	o1 := mustAcquire(t, m, s, 7)
	b1 := mustAcquire(t, m, s, 1)
	b2 := mustAcquire(t, m, s, 1)
	o2 := startAcquire(m, s, 7)
	expectWaiting(t, o2, 30*time.Millisecond)
	o1()
	// Batch queue empty → the priority head spills beyond P into the free
	// slot (idle capacity serves someone).
	ro2 := waitAcquired(t, o2, time.Second)
	// Spilled streams are NOT preempted when batch returns: a new batch
	// request must wait for a slot, o2 keeps running.
	b3 := startAcquire(m, s, 1)
	expectWaiting(t, b3, 60*time.Millisecond)
	ro2()
	waitAcquired(t, b3, time.Second)
	b1()
	b2()
}

func TestPriorityCapZeroUnlimited(t *testing.T) {
	m := testMgr(Knobs{Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 2, FastpassMode: ModeOwner, OwnerUserID: 7, FastpassSlots: 0}
	o1 := mustAcquire(t, m, s, 7)
	o2 := mustAcquire(t, m, s, 7) // P=0: both priority streams run
	o3 := startAcquire(m, s, 7)
	expectWaiting(t, o3, 40*time.Millisecond) // only the total limit binds
	o1()
	r3 := waitAcquired(t, o3, time.Second)
	o2()
	r3()
}

// ---- AC: priority window arms on a priority request and holds the idle
// tail past its end, gating the dynamic limit only; schedule gates arming -

func TestDynamicLimitArmsAndRecovers(t *testing.T) {
	idle := 200 * time.Millisecond
	m := testMgr(Knobs{IdleWindow: idle, Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 4, FastpassLimit: 2, FastpassMode: ModeOwner, OwnerUserID: 7}
	// Unarmed: the permanent limit N=4 rules. Three batch streams run.
	b1 := mustAcquire(t, m, s, 1)
	b2 := mustAcquire(t, m, s, 1)
	b3 := mustAcquire(t, m, s, 1)
	// The owner shows up: admitted (priority, running), window ARMS →
	// effective limit drops to X=2. No preemption: 4 > 2 keeps running.
	o := mustAcquire(t, m, s, 7)
	if _, armed := m.Snapshot(1); !armed {
		t.Fatal("window must arm on a priority request")
	}
	// Beyond X nothing new is admitted while armed.
	x1 := startAcquire(m, s, 1)
	expectWaiting(t, x1, 60*time.Millisecond)
	// The owner finishes; the idle tail keeps the window armed (reduced
	// limit stands between the owner's consecutive requests).
	o()
	if _, armed := m.Snapshot(1); !armed {
		t.Fatal("window must hold the idle tail past the priority end")
	}
	expectWaiting(t, x1, 40*time.Millisecond) // still squeezed to X (running 3 > 2)
	// Batch drains toward X as streams finish: running must drop BELOW X
	// for the waiter to enter (X=2 admits at running < 2).
	b1()
	b2()
	rx1 := waitAcquired(t, x1, time.Second)
	// Tail expiry disarms: limit returns to N=4 and the wake-up releases
	// the queue (X→N recovery on the same timer machinery).
	x2 := startAcquire(m, s, 1)
	expectWaiting(t, x2, 30*time.Millisecond) // running 3 > X=2
	time.Sleep(idle + 150*time.Millisecond)
	if _, armed := m.Snapshot(1); armed {
		t.Fatal("window must disarm after the idle tail")
	}
	rx2 := waitAcquired(t, x2, time.Second)
	rx1()
	rx2()
	b3()
}

func TestScheduleGatesArming(t *testing.T) {
	// A window that excludes now: starts 2 h ahead (mod 24 h), 1 h long.
	now := time.Now()
	start := (now.Hour() + 2) % 24
	end := (now.Hour() + 3) % 24
	sched := fmt.Sprintf("%02d:%02d-%02d:%02d", start, now.Minute(), end, now.Minute())
	m := testMgr(Knobs{Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 4, FastpassLimit: 1,
		FastpassMode: ModeOwner, OwnerUserID: 7, FastpassSchedule: sched}
	// Outside the schedule the owner is ordinary batch: no arming, and the
	// dynamic limit never applies (limit stays N=4, not X=1).
	var rels []func()
	for i := 0; i < 3; i++ {
		rels = append(rels, mustAcquire(t, m, s, 1))
	}
	o := mustAcquire(t, m, s, 7) // admitted as batch (out of schedule)
	if _, armed := m.Snapshot(1); armed {
		t.Fatal("window must never arm outside the daily schedule")
	}
	o()
	for _, r := range rels {
		r()
	}
}

// ---- AC: holdback — freed slots go only to priority for the holdback;
// with none arriving, normal FIFO resumes; empty queue: no change --------

func TestHoldbackReservesForPriority(t *testing.T) {
	hold := 250 * time.Millisecond
	m := testMgr(Knobs{IdleWindow: 5 * time.Second, Holdback: hold})
	s := Spec{ModelID: 1, ConcurrencyLimit: 2, FastpassMode: ModeOwner, OwnerUserID: 7}
	o := mustAcquire(t, m, s, 7)
	b := mustAcquire(t, m, s, 1) // full
	b2 := startAcquire(m, s, 1)  // queued
	expectWaiting(t, b2, 30*time.Millisecond)
	o() // slot frees — holdback starts (window armed via the idle tail)
	expectWaiting(t, b2, 60*time.Millisecond)
	// A priority request arriving during holdback is admitted immediately
	// (enqueue is an event; admission evaluated on the spot).
	p := startAcquire(m, s, 7)
	rel := waitAcquired(t, p, 100*time.Millisecond)
	rel()
	// With no further priority arrival, normal FIFO release resumes when
	// the holdback expires.
	expectWaiting(t, b2, 30*time.Millisecond)
	time.Sleep(hold + 100*time.Millisecond)
	waitAcquired(t, b2, time.Second)
	b()
}

// A batch request ARRIVING during the holdback — while the batch list
// happens to be empty — must not consume the slot reserved for the owner
// (#137): the arrival fast path and drainLocked share the holdback check, so
// the arrival queues and is released when the holdback expires. (The old
// behavior admitted it immediately, defeating the reservation under
// continuous batch traffic.)
func TestHoldbackBlocksBatchArrival(t *testing.T) {
	hold := 250 * time.Millisecond
	m := testMgr(Knobs{IdleWindow: 5 * time.Second, Holdback: hold})
	s := Spec{ModelID: 1, ConcurrencyLimit: 2, FastpassMode: ModeOwner, OwnerUserID: 7}
	o := mustAcquire(t, m, s, 7)
	o() // slot frees — holdback starts (window armed via the idle tail)
	b := startAcquire(m, s, 1)
	expectWaiting(t, b, hold/2)
	// With no priority arrival, the batch waiter is released when the
	// holdback expires (a priority arrival during holdback is covered by
	// TestHoldbackReservesForPriority).
	time.Sleep(hold)
	waitAcquired(t, b, time.Second)
}

// The holdback reserves a freed slot for priority traffic — but when the
// priority head is blocked by the slot cap while the limit has room, it
// structurally cannot take the slot. Idling it for the full Holdback wastes
// the reservation while BOTH classes wait (#137): the batch head must go
// through instead.
func TestHoldbackPrioStuckOnCapReleasesBatch(t *testing.T) {
	hold := 5 * time.Second // long: the batch release must NOT wait for it
	m := testMgr(Knobs{IdleWindow: 30 * time.Second, Holdback: hold})
	// limit 2, P 1: two priority streams both run (the cap is a batch
	// guarantee, not a wall — the second spilled in while batch was empty).
	s := Spec{ModelID: 1, ConcurrencyLimit: 2, FastpassMode: ModeOwner,
		FastpassLimit: 2, FastpassSlots: 1, OwnerUserID: 7}
	a := mustAcquire(t, m, s, 7) // prio 1
	b := mustAcquire(t, m, s, 7) // prio 2 — at the cap, admitted (batch empty)
	c := startAcquire(m, s, 1)   // batch queues (limit full)
	waitQueued(t, m, 1, 1)
	d := startAcquire(m, s, 7) // prio queues behind the cap
	waitQueued(t, m, 1, 2)
	a() // frees a slot; holdback starts; prio head d is stuck on the cap
	waitAcquired(t, c, 500*time.Millisecond)
	expectWaiting(t, d, 50*time.Millisecond) // d still waits (limit full again)
	b()                                      // now d's slot opens
	waitAcquired(t, d, time.Second)
}

// ---- AC: concurrency_limit = 0 + fastpass_limit = X: unlimited while
// unarmed, queue + X cap while armed; window close releases ALL queued ----

func TestDynamicGateWithoutPermanentGate(t *testing.T) {
	idle := 150 * time.Millisecond
	m := testMgr(Knobs{IdleWindow: idle, Holdback: 0})
	s := Spec{ModelID: 1, ConcurrencyLimit: 0, FastpassLimit: 2,
		FastpassMode: ModeOwner, OwnerUserID: 7}
	// Unarmed: unlimited pass-through — many streams run.
	var batch []func()
	for i := 0; i < 5; i++ {
		batch = append(batch, mustAcquire(t, m, s, 1))
	}
	// The owner shows up → armed → squeeze to X=2: new batch queues.
	o := mustAcquire(t, m, s, 7)
	q1 := startAcquire(m, s, 1)
	waitQueued(t, m, 1, 1) // q1's enqueue is confirmed before q2 arrives
	q2 := startAcquire(m, s, 1)
	waitQueued(t, m, 1, 2)
	// Batch drains toward X as running streams finish: enough must free so
	// running drops below X (the owner counts against X too).
	for i := 0; i < 5; i++ {
		batch[i]()
	}
	rx1 := waitAcquired(t, q1, time.Second) // running = o + q1 = X → q2 stays
	expectWaiting(t, q2, 40*time.Millisecond)
	// The owner finishes; the idle tail keeps the window armed, so the
	// freed slot goes to the queued batch head (still squeezed to X).
	o()
	rx2 := waitAcquired(t, q2, time.Second)
	// Two more queue while the armed squeeze holds at X=2.
	q3 := startAcquire(m, s, 1)
	q4 := startAcquire(m, s, 1)
	expectWaiting(t, q3, 30*time.Millisecond)
	expectWaiting(t, q4, 20*time.Millisecond)
	// Window close with concurrency_limit = 0: queueing turns OFF and every
	// queued request releases at once (the engine's own queue absorbs it).
	time.Sleep(idle + 150*time.Millisecond)
	rq3 := waitAcquired(t, q3, time.Second)
	rq4 := waitAcquired(t, q4, time.Second)
	rx1()
	rx2()
	rq3()
	rq4()
}

// ---- misc invariants ----------------------------------------------------

func TestReleaseIdempotent(t *testing.T) {
	m := testMgr(Knobs{})
	s := spec(1)
	rel := mustAcquire(t, m, s, 1)
	rel()
	rel() // double release must not free a phantom slot
	b := startAcquire(m, s, 1)
	waitAcquired(t, b, time.Second)
}

func TestRestartClearsQueues(t *testing.T) {
	// A restart = a fresh Manager: no queues, no windows, no slots survive.
	m1 := testMgr(Knobs{})
	mustAcquire(t, m1, spec(1), 1)
	m2 := testMgr(Knobs{})
	if q, armed := m2.Snapshot(1); q != 0 || armed {
		t.Fatal("fresh manager must start empty")
	}
	mustAcquire(t, m2, spec(1), 1) // full capacity available again
}

// ---- Reviewer round 1: AcquireWait (shared walk budget, finding 3) -------

// AcquireWait bounds one waiter with an explicit budget: shorter than
// MaxWait it expires early, 0 means "admit now or not at all", and the
// knob stays the cap. The proxy's group walk uses it to share ONE MaxWait
// clock across all candidates.
func TestAcquireWaitBudget(t *testing.T) {
	m := testMgr(Knobs{MaxWait: 10 * time.Second})
	s := spec(1)
	rel := mustAcquire(t, m, s, 1) // gate 1: everyone else queues
	start := time.Now()
	if _, err := m.AcquireWait(context.Background(), s, 2, 60*time.Millisecond); !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("budgeted wait: err=%v want ErrQueueTimeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("budgeted wait ran %v, budget was 60ms", d)
	}
	start = time.Now()
	if _, err := m.AcquireWait(context.Background(), s, 2, 0); !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("zero budget: err=%v want ErrQueueTimeout", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("zero budget waited %v", d)
	}
	// A free slot is still admitted immediately, budget 0 included.
	rel()
	rel2, err := m.AcquireWait(context.Background(), s, 2, 0)
	if err != nil {
		t.Fatalf("zero budget with a free slot: %v", err)
	}
	rel2()
}

// With shared walk budgets a LATER arrival can hold an EARLIER deadline
// than an older waiter, so neither the timer arming nor the expiry scan may
// trust list order any more: the late waiter must expire on its own
// deadline, not at the head's.
func TestAcquireWaitLaterArrivalEarlierDeadline(t *testing.T) {
	m := testMgr(Knobs{MaxWait: 10 * time.Second, MaxWaiting: 5})
	s := spec(1)
	rel := mustAcquire(t, m, s, 1)
	long := startAcquire(m, s, 2) // full MaxWait deadline (~10s)
	waitQueued(t, m, 1, 1)
	start := time.Now()
	if _, err := m.AcquireWait(context.Background(), s, 3, 80*time.Millisecond); !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("late short-budget waiter: err=%v want ErrQueueTimeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("late waiter rode the head's deadline (%v)", d)
	}
	rel()
	relLong := waitAcquired(t, long, 3*time.Second)
	relLong()
}

// ---- Reviewer round 1: batch Snapshots (findings 9/10) -------------------

// Snapshots is the one-lock batch view; userID = 0 counts every waiter, a
// non-zero id only that user's — the live drill-down subtracts
// `active − queued` from one user scope, never a row-total from a
// user-scoped count.
func TestSnapshotsUserScoped(t *testing.T) {
	m := testMgr(Knobs{MaxWaiting: 5})
	s := spec(1)
	relRun := mustAcquire(t, m, s, 100) // user 100 holds the slot
	a := startAcquire(m, s, 200)
	waitQueued(t, m, 1, 1)
	b := startAcquire(m, s, 300)
	waitQueued(t, m, 1, 2)

	all := m.Snapshots([]int64{1, 99}, 0)
	if all[1].Queued != 2 {
		t.Fatalf("all-users depth %d want 2", all[1].Queued)
	}
	if _, ok := all[99]; ok {
		t.Fatal("untouched row present in snapshot")
	}
	if one := m.Snapshots([]int64{1}, 200); one[1].Queued != 1 {
		t.Fatalf("user 200 depth %d want 1", one[1].Queued)
	}
	if none := m.Snapshots([]int64{1}, 100); none[1].Queued != 0 {
		t.Fatalf("running user's queued count %d want 0", none[1].Queued)
	}
	relRun()
	relA := waitAcquired(t, a, 3*time.Second)
	relA()
	relB := waitAcquired(t, b, 3*time.Second)
	relB()
}
