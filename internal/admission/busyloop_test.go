// Busy-loop regression probes (review round, ticket #33): armTimerLocked
// must never arm a deadline that is already in the past. The window-expiry
// deadline (lastPrioEnd+IdleWindow) was considered whenever armed() was
// true — and armed() stays true while a priority stream runs no matter how
// stale lastPrioEnd is. A past deadline arms d=0, the one-shot fires
// immediately, timerFired re-evaluates unchanged state, re-arms d=0 → a
// sustained spin that burns CPU and hammers the single global Manager
// mutex (contending admission for EVERY model). Detection: process CPU
// time over a 1 s wall-clock sleep — a healthy parked queue sleeps (~0),
// a spin burns ~1 s.
//
// Ported from the reviewer's repros (/tmp/t33-adm/busyloop{,2}_test.go).

package admission

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// cpuSpent measures process CPU (user+sys) consumed during a wall-clock
// sleep.
func cpuSpent(t *testing.T, d time.Duration) time.Duration {
	t.Helper()
	var ru0, ru1 syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru0)
	time.Sleep(d)
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru1)
	add := func(a, b syscall.Timeval) time.Duration {
		return time.Duration(b.Sec-a.Sec)*time.Second + time.Duration(b.Usec-a.Usec)*time.Microsecond
	}
	return add(ru0.Utime, ru1.Utime) + add(ru0.Stime, ru1.Stime)
}

// Scenario A (stale lastPrioEnd): owner request ends, the idle window fully
// expires, a NEW owner request starts, a batch request queues behind it.
func TestBusyLoopStaleWindowA(t *testing.T) {
	idle := 100 * time.Millisecond
	m := New(Knobs{IdleWindow: idle, Holdback: 0, MaxWait: 30 * time.Second, RetryAfter: time.Second})
	s := Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}
	ctx := context.Background()

	rel1, err := m.Acquire(ctx, s, 7) // first owner stream
	if err != nil {
		t.Fatal(err)
	}
	rel1()                                   // ends -> lastPrioEnd set
	time.Sleep(3*idle + 20*time.Millisecond) // window fully expires

	rel2, err := m.Acquire(ctx, s, 7) // new owner stream: runningPrio=1, lastPrioEnd stale
	if err != nil {
		t.Fatal(err)
	}
	go m.Acquire(ctx, s, 1) // batch queues behind it -> armTimerLocked
	time.Sleep(50 * time.Millisecond)
	if q, _ := m.Snapshot(1); q != 1 {
		t.Fatalf("batch waiter not queued: queued=%d", q)
	}
	spent := cpuSpent(t, time.Second)
	t.Logf("scenario A: CPU spent over 1s wall = %v", spent)
	rel2()
	if spent > 200*time.Millisecond {
		t.Fatalf("BUSY LOOP: burned %v CPU in 1s of idle wall time", spent)
	}
}

// Scenario B (the designed pattern): the owner's NEXT request arrives inside
// the idle tail and runs past the tail's expiry — the exact "consecutive
// owner requests" case the idle window exists for.
func TestBusyLoopStaleWindowB(t *testing.T) {
	idle := 300 * time.Millisecond
	m := New(Knobs{IdleWindow: idle, Holdback: 0, MaxWait: 60 * time.Second, RetryAfter: time.Second})
	s := Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}
	ctx := context.Background()

	rel1, err := m.Acquire(ctx, s, 7)
	if err != nil {
		t.Fatal(err)
	}
	rel1() // tail arms until T0+idle
	time.Sleep(idle / 2)
	rel2, err := m.Acquire(ctx, s, 7) // next owner request INSIDE the tail, runs past it
	if err != nil {
		t.Fatal(err)
	}
	go m.Acquire(ctx, s, 1)                 // batch queues
	time.Sleep(idle + 100*time.Millisecond) // tail expiry passes -> spin window
	spent := cpuSpent(t, time.Second)
	t.Logf("scenario B: CPU spent over 1s wall = %v", spent)
	rel2()
	if spent > 200*time.Millisecond {
		t.Fatalf("BUSY LOOP: burned %v CPU in 1s of idle wall time", spent)
	}
}

// Minimal trigger: NO batch traffic at all. Owner request 1 ends, owner
// request 2 starts inside the idle tail and runs past its expiry. The tail
// expiry timer fires while runningPrio>0 -> armed() stays true -> the stale
// lastPrioEnd+IdleWindow deadline is in the past -> d=0 -> spin until the
// second stream ends.
func TestBusyLoopNoWaiter(t *testing.T) {
	idle := 200 * time.Millisecond
	m := New(Knobs{IdleWindow: idle, Holdback: 0, MaxWait: 60 * time.Second, RetryAfter: time.Second})
	s := Spec{ModelID: 1, ConcurrencyLimit: 1, FastpassMode: ModeOwner, OwnerUserID: 7}
	ctx := context.Background()
	rel1, err := m.Acquire(ctx, s, 7)
	if err != nil {
		t.Fatal(err)
	}
	rel1()
	time.Sleep(idle / 2)
	rel2, err := m.Acquire(ctx, s, 7) // second owner stream crosses the tail expiry
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(idle + 100*time.Millisecond)
	spent := cpuSpent(t, time.Second)
	t.Logf("no-waiter scenario: CPU over 1s wall = %v", spent)
	rel2()
	if spent > 200*time.Millisecond {
		t.Fatalf("BUSY LOOP with zero queued waiters: %v CPU in 1s", spent)
	}
}
