// Ring internals for the pong-RTT store (ticket #54): bounded growth,
// ring-wrap order, peer-cap eviction, window filtering. Internal package:
// the store itself is the seam the hub feeds from its read pumps.
package fed

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func TestRTTRingWrapKeepsCapAndOrder(t *testing.T) {
	old := rttRingCap
	rttRingCap = 4
	defer func() { rttRingCap = old }()

	st := newRTTStore()
	t0 := time.Now().UTC()
	for i := 0; i < 10; i++ {
		st.record(1, t0.Add(time.Duration(i)*time.Second), time.Duration(10+i)*time.Millisecond)
	}
	got := st.snapshotSince(t0.Add(-time.Hour))[1]
	if len(got) != 4 {
		t.Fatalf("ring grew past cap: %d samples", len(got))
	}
	// Oldest three were overwritten: samples 6..9 remain, oldest→newest.
	for i, sm := range got {
		want := time.Duration(16+i) * time.Millisecond
		if sm.RTT != want {
			t.Errorf("sample %d = %v, want %v (order/wrap broken)", i, sm.RTT, want)
		}
	}
}

func TestRTTStoreEvictsIdlestPeer(t *testing.T) {
	old := rttPeersCap
	rttPeersCap = 2
	defer func() { rttPeersCap = old }()

	st := newRTTStore()
	t0 := time.Now().UTC()
	st.record(1, t0, time.Second)
	st.record(2, t0.Add(time.Second), time.Second)
	st.record(1, t0.Add(2*time.Second), time.Second) // peer 1 is now freshest
	st.record(3, t0.Add(3*time.Second), time.Second) // evicts peer 2 (idlest)

	snap := st.snapshotSince(t0.Add(-time.Hour))
	if _, ok := snap[1]; !ok {
		t.Error("peer 1 (recently active) was evicted")
	}
	if _, ok := snap[3]; !ok {
		t.Error("peer 3 (newest) missing")
	}
	if _, ok := snap[2]; ok {
		t.Error("peer 2 (idlest) should have been evicted")
	}
	if len(snap) != 2 {
		t.Errorf("store holds %d rings, want 2 (cap)", len(snap))
	}
}

func TestRTTSnapshotSinceFilters(t *testing.T) {
	st := newRTTStore()
	t0 := time.Now().UTC()
	st.record(1, t0.Add(-time.Hour), time.Millisecond)
	st.record(1, t0, 2*time.Millisecond)
	got := st.snapshotSince(t0.Add(-time.Minute))[1]
	if len(got) != 1 || got[0].RTT != 2*time.Millisecond {
		t.Errorf("snapshotSince leaked old samples: %+v", got)
	}
	if m := st.snapshotSince(t0.Add(time.Hour)); len(m) != 0 {
		t.Errorf("future window returned %d peers, want none", len(m))
	}
}

// ---- #67: single-copy window copy-out ----

// naiveSnapshot is the dumb reference for the property test: a plain FIFO
// per peer (the ring's logical content) filtered element by element — the
// exact output snapshotSince produced before #67, minus the copies.
func naiveSnapshot(fifos map[int64][]RTTSample, since time.Time) map[int64][]RTTSample {
	out := map[int64][]RTTSample{}
	for id, fifo := range fifos {
		var keep []RTTSample
		for _, sm := range fifo {
			if !sm.At.Before(since) {
				keep = append(keep, sm)
			}
		}
		if len(keep) > 0 {
			out[id] = keep
		}
	}
	return out
}

// TestRTTSnapshotSinceMatchesNaiveReference is the #67 property test: over
// random ring states (tiny caps so wraps dominate, random fill levels,
// since positions anywhere on the timeline, and occasional backward time
// steps simulating clock skew) snapshotSince must return exactly what the
// old per-element filter returned — wrapped, unwrapped or partial rings,
// since filtering included.
func TestRTTSnapshotSinceMatchesNaiveReference(t *testing.T) {
	for seed := int64(0); seed < 300; seed++ {
		rng := rand.New(rand.NewSource(seed))
		old := rttRingCap
		rttRingCap = 1 + rng.Intn(9)
		st := newRTTStore()
		ref := map[int64][]RTTSample{}
		t0 := time.Now().UTC()
		for p := 1; p <= 1+rng.Intn(3); p++ {
			id := int64(p)
			at := t0.Add(-time.Duration(rng.Intn(1000)) * time.Second)
			for i := rng.Intn(3*rttRingCap + 2); i > 0; i-- {
				// Mostly forward time; the negative draw simulates a
				// clock-skewed sample landing out of order — the filter
				// must stay honest on those too.
				at = at.Add(time.Duration(rng.Intn(20)-5) * time.Second)
				sm := RTTSample{At: at, RTT: time.Duration(1+rng.Intn(100)) * time.Millisecond}
				st.record(id, sm.At, sm.RTT)
				fifo := append(ref[id], sm)
				if len(fifo) > rttRingCap {
					fifo = fifo[len(fifo)-rttRingCap:]
				}
				ref[id] = fifo
			}
		}
		since := t0.Add(-time.Duration(rng.Intn(1500)) * time.Second)
		got, want := st.snapshotSince(since), naiveSnapshot(ref, since)
		rttRingCap = old
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: snapshotSince(%v) = %v, want %v", seed, since, got, want)
		}
	}
}

// A wrapped ring with `since` landing mid-history: exactly the in-window
// tail survives, oldest→newest, nothing from the overwritten head.
func TestRTTSnapshotSinceWrappedWindow(t *testing.T) {
	old := rttRingCap
	rttRingCap = 8
	defer func() { rttRingCap = old }()

	st := newRTTStore()
	t0 := time.Now().UTC()
	for i := 0; i < 12; i++ { // wraps: samples 4..11 remain
		st.record(1, t0.Add(time.Duration(i)*time.Minute), time.Second)
	}
	got := st.snapshotSince(t0.Add(7*time.Minute + 30*time.Second))
	if len(got) != 1 || len(got[1]) != 4 {
		t.Fatalf("got %v, want one peer with 4 samples (8..11)", got)
	}
	for i, sm := range got[1] {
		if want := t0.Add(time.Duration(8+i) * time.Minute); !sm.At.Equal(want) {
			t.Errorf("sample %d at %v, want %v", i, sm.At, want)
		}
	}
}

// The #67 allocation proof: the copy-out is one allocation per peer no
// matter how full the ring is (the old path allocated the unwrap copy plus
// the append regrowth chain — a count that scales with the ring).
func TestRTTSnapshotSinceSingleAllocation(t *testing.T) {
	var counts []float64
	for _, ringCap := range []int{64, 30240} {
		old := rttRingCap
		rttRingCap = ringCap
		st := newRTTStore()
		t0 := time.Now().UTC()
		for i := 0; i < ringCap; i++ {
			st.record(1, t0.Add(time.Duration(i)*time.Second), time.Millisecond)
		}
		since := t0.Add(-time.Hour) // whole ring in window
		counts = append(counts, testing.AllocsPerRun(10, func() { st.snapshotSince(since) }))
		rttRingCap = old
		// map (hmap + buckets) + the single keep slice — nothing that
		// scales with the sample count.
		if counts[len(counts)-1] > 4 {
			t.Errorf("cap %d: snapshotSince allocates %.1f times per call, want <= 4", ringCap, counts[len(counts)-1])
		}
	}
	if counts[0] != counts[1] {
		t.Errorf("allocation count scales with the ring (cap 64: %.1f, cap 30240: %.1f) — the copy-out materializes the ring again", counts[0], counts[1])
	}
}

// The ocr-round pin for the b == n path: sort.Search only probes midpoints
// (a false probe moves the boundary past it), so with backward skew it can
// conclude "everything out of window" (returns n) while an UNPROBED earlier
// sample is still inside. The straggler scan must cover the whole ring
// there too — the documented any-input guarantee includes this path.
func TestRTTSnapshotSinceStragglerWhenSearchFindsNoBoundary(t *testing.T) {
	st := newRTTStore()
	t0 := time.Now().UTC()
	// Logical seconds: 90,91,92,100,94,95,96,95. For since = 98 s the
	// search probes 4 (94 ✗), 6 (96 ✗), 7 (95 ✗) and returns n = 8 —
	// yet the unprobed index 3 (100) is in window and must survive.
	for _, s := range []int{90, 91, 92, 100, 94, 95, 96, 95} {
		st.record(1, t0.Add(time.Duration(s)*time.Second), time.Second)
	}
	got := st.snapshotSince(t0.Add(98 * time.Second))
	if len(got) != 1 || len(got[1]) != 1 {
		t.Fatalf("b==n straggler dropped: got %v, want the one in-window sample (t0+100s)", got)
	}
	if !got[1][0].At.Equal(t0.Add(100 * time.Second)) {
		t.Errorf("sample = %v, want t0+100s", got[1][0].At)
	}
}

func TestRTTRecordRejectsNonPositive(t *testing.T) {
	st := newRTTStore()
	now := time.Now().UTC()
	st.record(1, now, 0)
	st.record(1, now, -time.Second)
	if m := st.snapshotSince(now.Add(-time.Hour)); len(m) != 0 {
		t.Errorf("zero/negative RTT stored: %+v", m)
	}
}

// The Conn-side FIFO: pongs match pings oldest-first, a stray pong (no
// outstanding ping) produces no sample, and a non-positive duration is
// dropped — the chart must never see a fabricated zero.
func TestConnPongRTTFIFO(t *testing.T) {
	var got []time.Duration
	c := &Conn{opts: Options{
		PongTimeout: time.Hour, // keep the armed watch from firing mid-test
		RTT:         func(d time.Duration) { got = append(got, d) },
	}}
	// Stray pong with no ping: silent.
	c.recordPongRTT()
	if len(got) != 0 {
		t.Fatalf("stray pong produced %d samples", len(got))
	}
	// Two pings, two pongs: matched oldest-first.
	t0 := time.Now().Add(-2 * time.Second)
	c.armPongWatchAt(t0)
	c.armPongWatchAt(t0.Add(time.Second))
	c.recordPongRTT() // ~2 s ago → ~2 s RTT
	c.recordPongRTT() // ~1 s ago → ~1 s RTT
	if len(got) != 2 {
		t.Fatalf("got %d samples, want 2", len(got))
	}
	if got[0] < 1900*time.Millisecond || got[0] > 3*time.Second {
		t.Errorf("first RTT %v, want ~2s (FIFO order)", got[0])
	}
	if got[1] < 900*time.Millisecond || got[1] > 2*time.Second {
		t.Errorf("second RTT %v, want ~1s (FIFO order)", got[1])
	}
	// Drained queue: another pong is again a no-op.
	c.recordPongRTT()
	if len(got) != 2 {
		t.Errorf("pong after drain produced %d samples, want 2", len(got))
	}
}

// armPongWatchAt queues a ping timestamp as if written at at (test seam
// over the wall-clock-only production path).
func (c *Conn) armPongWatchAt(at time.Time) {
	c.mu.Lock()
	c.pingQ = append(c.pingQ, at)
	if len(c.pingQ) > rttQueueCap {
		c.pingQ = c.pingQ[len(c.pingQ)-rttQueueCap:]
	}
	c.mu.Unlock()
}

func TestConnPingQueueBounded(t *testing.T) {
	c := &Conn{opts: Options{PongTimeout: time.Hour, RTT: func(time.Duration) {}}}
	t0 := time.Now()
	for i := 0; i < rttQueueCap+5; i++ {
		c.armPongWatchAt(t0.Add(time.Duration(i) * time.Millisecond))
	}
	if len(c.pingQ) != rttQueueCap {
		t.Fatalf("ping queue grew to %d, want cap %d", len(c.pingQ), rttQueueCap)
	}
	// The survivors are the NEWEST cap entries (oldest dropped).
	if !c.pingQ[0].Equal(t0.Add(5 * time.Millisecond)) {
		t.Errorf("queue kept the oldest entries, want the newest")
	}
}
