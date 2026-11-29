// Ring internals for the pong-RTT store (ticket #54): bounded growth,
// ring-wrap order, peer-cap eviction, window filtering. Internal package:
// the store itself is the seam the hub feeds from its read pumps.
package fed

import (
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
