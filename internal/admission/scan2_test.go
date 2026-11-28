// Regression tests for the scan-2 Go fix batch: the disconnect path must
// drain waiters the departure newly admits (#4), and scheduleEnd must stay
// on the wall clock across a DST fall-back (#5).
package admission

import (
	"context"
	"testing"
	"time"
)

// [4] The last batch waiter disconnecting makes the priority head
// admissible — the slot cap holds the head only while batch waits — but
// nothing drained it: the head sat until its deadline and ate a spurious
// ErrQueueTimeout while a slot stood free.
func TestDisconnectDrainsNewlyAdmissibleHead(t *testing.T) {
	m := testMgr(Knobs{IdleWindow: 5 * time.Second, Holdback: 5 * time.Second})
	s := Spec{ModelID: 1, ConcurrencyLimit: 2, FastpassSlots: 1,
		FastpassMode: ModeOwner, OwnerUserID: 7}
	p0 := mustAcquire(t, m, s, 7)
	p0()                          // priority ends: holdback starts (window armed via the idle tail)
	p1 := mustAcquire(t, m, s, 7) // running=1, runningPrio=1
	b0 := mustAcquire(t, m, s, 1) // running=2 (full)

	bctx, cancelB1 := context.WithCancel(context.Background())
	defer cancelB1()
	b1 := make(chan attempt, 1)
	go func() {
		rel, err := m.Acquire(bctx, s, 1)
		b1 <- attempt{rel, err}
	}()
	expectWaiting(t, b1, 30*time.Millisecond)

	p2 := make(chan attempt, 1)
	go func() {
		rel, err := m.AcquireWait(context.Background(), s, 7, 400*time.Millisecond)
		p2 <- attempt{rel, err}
	}()
	expectWaiting(t, p2, 30*time.Millisecond)

	// A slot frees: the prio head stays blocked (cap reached while batch
	// waits) and the batch head stays held back — nothing moves yet.
	b0()
	expectWaiting(t, p2, 50*time.Millisecond)

	// The batch waiter disconnects: the prio head is admissible NOW.
	cancelB1()
	if at := <-b1; at.err == nil {
		t.Fatal("b1 was queued, expected ctx error")
	}
	rel := waitAcquired(t, p2, 150*time.Millisecond)
	p1()
	rel()
}

// [5] scheduleEnd must return the WALL-CLOCK window end. Built as
// local-midnight + an absolute duration it slides off the wall clock on a
// DST fall-back day (inSchedule stays true until 17:00 wall while endT
// lands on 16:00 EST), and the past deadline arms a d=0 timer that
// re-fires for the whole repeated hour.
func TestScheduleEndWallClockAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata not available:", err)
	}
	// 2026-11-01 is the US fall-back day (02:00 EDT -> 01:00 EST);
	// 16:30 EST is inside the window and unambiguous.
	now := time.Date(2026, 11, 1, 16, 30, 0, 0, ny)
	end, ok := scheduleEnd("08:00-17:00", now)
	if !ok {
		t.Fatal("16:30 is inside 08:00-17:00")
	}
	if !end.After(now) {
		t.Fatalf("end %v must stay after now (Add slid off the wall clock)", end)
	}
	if h, mn := end.Hour(), end.Minute(); h != 17 || mn != 0 {
		t.Fatalf("end = %v, want 17:00 wall", end)
	}
	// Wrap window: the evening arm ends tomorrow at the wall-clock end.
	now2 := time.Date(2026, 11, 1, 23, 30, 0, 0, ny)
	end2, ok := scheduleEnd("22:00-06:00", now2)
	if !ok {
		t.Fatal("23:30 is inside 22:00-06:00")
	}
	if !end2.After(now2) || end2.Day() != 2 || end2.Hour() != 6 {
		t.Fatalf("wrap end = %v, want Nov 2 06:00 EST", end2)
	}
}
