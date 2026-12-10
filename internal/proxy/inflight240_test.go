package proxy

// #240: List and Recent must return a deterministic order when streams share
// a Start timestamp. The dashboard renders one row per stream and re-polls
// every 5 s; an unstable sort keyed on Start alone lets same-second parallel
// streams swap positions between polls with nothing changed server-side —
// exactly the case Stream.ID (the process-local entry counter, added for
// stable React keys in #38) exists to break. The canonical order is
// oldest-start first, ties broken by ID ascending (entry order), on both
// surfaces.
//
// Two legs, both free of sleeps and real-clock dependence:
//
//   - List: the sort input is map-iteration order, randomized per call, so
//     the base mis-orders at random. The leg polls the same static state
//     repeatedly and demands the canonical (User, ID) sequence every time;
//     on the pristine base the tie group's order is a random rotation of
//     the map slots, so a 64-poll sweep fails for the documented reason
//     (house #219 red pattern: the pin asserts the ordering SEMANTICS).
//   - Recent: the sort input is deterministic (the recent slice is
//     append-ordered by End, #85) but finish order need not match entry
//     order. The leg finishes the tie group in REVERSE ID order, so the
//     base's tie order (finish order) is provably wrong on the very first
//     call — a deterministic red, not a flaky one.

import (
	"fmt"
	"testing"
	"time"
)

const tiePolls240 = 64

// pairs240 renders a stream slice as (User, ID) pairs for assertions.
func pairs240(ss []Stream) [][2]any {
	out := make([][2]any, len(ss))
	for i, s := range ss {
		out[i] = [2]any{s.User, s.ID}
	}
	return out
}

func TestInFlightListOrdersSameStartByID(t *testing.T) {
	f := NewInFlight()
	t0 := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)

	// One stream an minute earlier, six sharing one exact Start, one a
	// minute later: the tie group's canonical order is entry order (IDs
	// 2..7), bracketed by the primary Start-ASC order.
	f.EnterAt(Stream{UserID: 1, Model: "m", User: "early"}, t0.Add(-time.Minute))
	for i := 0; i < 6; i++ {
		f.EnterAt(Stream{UserID: 1, Model: "m", User: fmt.Sprintf("tied-%d", i)}, t0)
	}
	f.EnterAt(Stream{UserID: 1, Model: "m", User: "late"}, t0.Add(time.Minute))

	want := [][2]any{
		{"early", int64(1)},
		{"tied-0", int64(2)},
		{"tied-1", int64(3)},
		{"tied-2", int64(4)},
		{"tied-3", int64(5)},
		{"tied-4", int64(6)},
		{"tied-5", int64(7)},
		{"late", int64(8)},
	}
	for poll := 0; poll < tiePolls240; poll++ {
		got := pairs240(f.List(0))
		if len(got) != len(want) {
			t.Fatalf("poll %d: List = %d streams, want %d", poll, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("poll %d: List order = %v, want %v — same-Start streams must break ties on ID (entry order), oldest start first", poll, got, want)
			}
		}
	}
}

func TestInFlightRecentOrdersSameStartByID(t *testing.T) {
	old := recentMemory
	recentMemory = time.Hour
	defer func() { recentMemory = old }()

	f := NewInFlight()
	t0 := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	sEarly := f.EnterAt(Stream{UserID: 1, Model: "m", User: "early"}, t0.Add(-time.Minute))
	sB := f.EnterAt(Stream{UserID: 1, Model: "m", User: "b"}, t0)
	sC := f.EnterAt(Stream{UserID: 1, Model: "m", User: "c"}, t0)
	sD := f.EnterAt(Stream{UserID: 1, Model: "m", User: "d"}, t0)

	// Finish the tie group in REVERSE ID order: the recent slice appends in
	// End order, so an unstable Start-only sort keeps D,C,B inside the tie
	// while the canonical order is B,C,D (ID ascending).
	f.Leave(sD)
	f.Leave(sC)
	f.Leave(sB)
	f.Leave(sEarly)

	want := [][2]any{
		{"early", int64(1)},
		{"b", int64(2)},
		{"c", int64(3)},
		{"d", int64(4)},
	}
	for poll := 0; poll < 8; poll++ {
		got := pairs240(f.Recent(0))
		if len(got) != len(want) {
			t.Fatalf("poll %d: Recent = %d streams, want %d", poll, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("poll %d: Recent order = %v, want %v — same-Start streams must break ties on ID (entry order), not finish order", poll, got, want)
			}
		}
	}
}
