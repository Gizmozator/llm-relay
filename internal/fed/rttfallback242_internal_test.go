// RTT sample attribution when a ping falls back to the data lane (#242).
//
// Mechanism under test: Send puts pings on the ctrl lane when it has room
// and falls back to the DATA lane when ctrl is full; the writer drains
// ctrl FIRST, so a fallback ping sitting behind bulk data can be overtaken
// by a later ctrl ping on the wire. The peer's pongs then answer in ITS
// pong-send order, which need not match our pingQ (write) order — a FIFO
// pop pairs the wrong pair and the RTT ring gets a fabricated sample.
// Metrics-only: liveness runs on pongWatch, never on samples.
//
// Determinism (#268 discipline): no writer, pinger or read-pump goroutine
// runs here — the fixture is a manually built Conn (rtt_internal_test.go
// precedent) and the TEST acts as the writer through explicit writeFrame
// calls, so the wire order of the two pings is chosen, not raced. Pongs
// are delivered by calling recordPongRTT directly — the exact call the
// read pump makes on a *Pong (conn.go, Serve's pong arm). The frames
// written to the real websocket pair are tens of bytes into an unread but
// empty socket buffer, so writeFrame cannot stall. Zero sleeps, zero
// wall-clock windows: every verdict is a structural count or a containment
// inequality between test-observed instants.
package fed

import (
	"io"
	"log"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// laneFallbackFixture builds a Conn on a real WS pair with an RTT sink
// capturing every recorded sample. The peer end is never read from or
// written to: the test owns both lanes and the wire order.
func laneFallbackFixture(t *testing.T) (*Conn, *[]time.Duration) {
	t.Helper()
	ws, _ := wsPair(t)
	var samples []time.Duration
	c := &Conn{
		ws: ws,
		opts: Options{
			Log:          log.New(io.Discard, "", 0),
			PingInterval: time.Hour, // the pinger goroutine does not run; belt-and-braces
			PongTimeout:  time.Hour, // no armed watch may fire mid-test
			WriteTimeout: 30 * time.Second,
			RTT:          func(d time.Duration) { samples = append(samples, d) },
		},
		out:      make(chan rawFrame, 64),
		ctrl:     make(chan rawFrame, 8),
		handlers: map[string]Handler{},
		inflight: map[string]*inflightRoute{},
		sem:      make(chan struct{}, MaxInflight),
		inSem:    make(chan struct{}, MaxInflight),
		closed:   make(chan struct{}),
		dead:     make(chan struct{}),
	}
	t.Cleanup(func() { c.Close(websocket.StatusNormalClosure, "test done") })
	return c, &samples
}

// fillCtrl wedges the control lane at capacity (scan3 precedent: rawFrame{}
// placeholders, nothing drains them — the test is the writer).
func fillCtrl(t *testing.T, c *Conn) {
	t.Helper()
	for i := 0; i < cap(c.ctrl); i++ {
		c.ctrl <- rawFrame{}
	}
}

// takeCtrlPing drains n placeholders that sit AHEAD of the next ctrl-lane
// frame (ctrl is FIFO) and returns that frame, asserting it carries the
// pong-deadline marker.
func takeCtrlPing(t *testing.T, c *Conn, placeholders int) rawFrame {
	t.Helper()
	for i := 0; i < placeholders; i++ {
		if rf := <-c.ctrl; rf.pongDeadline {
			t.Fatal("placeholder surfaced with the pong-deadline marker — lane premise collapsed")
		}
	}
	rf := <-c.ctrl
	if !rf.pongDeadline {
		t.Fatal("ctrl-lane frame lost its pong-deadline marker")
	}
	return rf
}

// TestRttFallbackPingDisturbsWindow is the #242 fail-first pin: a ping that
// rode the data-lane fallback voids the pending RTT window, and pongs landing
// in an order our queue cannot vouch for produce NO samples — while liveness
// (the pong watch) stays armed and a clean post-recovery ping still records.
//
// Wire order here is ping#2 THEN ping#1 (ctrl preemption over the backlog),
// and the pongs answer in send order — pong#1 first: the mirrored-peer
// shape where the far end's own pong path reordered under its own backup.
// Pre-fix, FIFO pops the stale head and fabricated samples land.
func TestRttFallbackPingDisturbsWindow(t *testing.T) {
	c, samples := laneFallbackFixture(t)
	fillCtrl(t, c)

	// ping#1: ctrl full → falls back to the data lane, behind the backlog.
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf1 := <-c.out
	if !rf1.pongDeadline {
		t.Fatal("data-lane ping lost its pong-deadline marker")
	}

	// Free one ctrl slot (the writer's drain, simulated) and send ping#2:
	// it rides the control lane and PREEMPTS the backlog — on the wire
	// ping#2 crosses before ping#1.
	<-c.ctrl
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	// cap-1 placeholders still sit ahead of ping#2 in the FIFO lane.
	rf2 := takeCtrlPing(t, c, cap(c.ctrl)-1)

	// The test is the writer: ctrl first, then the overtaken backlog ping.
	if !c.writeFrame(rf2) {
		t.Fatal("overtaking ping failed to write")
	}
	if !c.writeFrame(rf1) {
		t.Fatal("fallback ping failed to write")
	}

	// Red anchor R1: the fallback write voids the window — no stamp may
	// survive it. Pre-fix both write stamps sit in the queue.
	c.mu.Lock()
	nq := len(c.pingQ)
	c.mu.Unlock()
	if nq != 0 {
		t.Errorf("window holds %d pending stamps after the fallback ping crossed the wire, want 0 — stale stamps survive a lane fallback", nq)
	}

	// Control C2 (green pre-fix by design): liveness is untouched by the
	// fix — a fallback ping still arms the pong watch when it hits the wire.
	if w := c.pongWatch.Load(); w == nil {
		t.Error("fallback ping did not arm the pong watch — liveness must not depend on the RTT window")
	}

	// Red anchor R2: the disturbed window delivers its pongs; not one may
	// be FIFO-paired into a sample. Pre-fix, pong#1 pops ping#2's stamp
	// (fabricated, inflated) and pong#2 pops ping#1's.
	c.recordPongRTT()
	c.recordPongRTT()
	if len(*samples) != 0 {
		t.Fatalf("disturbed window recorded %d samples (%v), want 0 — a pong was paired across a lane fallback", len(*samples), *samples)
	}

	// Control C1 (green pre-fix by design): recovery records again. Ctrl
	// is empty now; ping#3 rides the control lane cleanly.
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf3 := takeCtrlPing(t, c, 0)
	if !c.writeFrame(rf3) {
		t.Fatal("recovery ping failed to write")
	}
	before := len(*samples)
	c.recordPongRTT()
	if len(*samples) != before+1 || (*samples)[before] <= 0 {
		t.Fatalf("recovery: samples %v (delta %d), want exactly 1 positive sample for the clean ping's pong", *samples, len(*samples)-before)
	}
}

// TestRttFallbackRecoveryKeepsOnlyCleanStamps pins the recovery half of the
// window semantics: after a fallback ping disturbed the window and its pong
// was dropped, the NEXT clean ping is stamped at its own wire time and is
// the only stamp the window holds. Pre-fix the disturbed ping's stamp
// survives and a sample is recorded for the dropped pong.
func TestRttFallbackRecoveryKeepsOnlyCleanStamps(t *testing.T) {
	c, samples := laneFallbackFixture(t)
	fillCtrl(t, c)

	// One fallback ping crosses the wire: it disturbs the window.
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf1 := <-c.out
	if !rf1.pongDeadline {
		t.Fatal("data-lane ping lost its pong-deadline marker")
	}
	if !c.writeFrame(rf1) {
		t.Fatal("fallback ping failed to write")
	}

	// The disturbed window's pong lands: dropped, never sampled.
	c.recordPongRTT()
	if len(*samples) != 0 {
		t.Fatalf("disturbed window recorded %d samples (%v), want 0", len(*samples), *samples)
	}

	// Recovery: a clean ctrl-lane ping crosses; capture the write window
	// and require the queue to hold EXACTLY that ping's wire stamp. First
	// free a ctrl slot — the placeholders still wedge the lane.
	<-c.ctrl
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	rf2 := takeCtrlPing(t, c, cap(c.ctrl)-1)
	if !c.writeFrame(rf2) {
		t.Fatal("recovery ping failed to write")
	}
	after := time.Now()

	c.mu.Lock()
	nq := len(c.pingQ)
	var head time.Time
	if nq == 1 {
		head = c.pingQ[0]
	}
	c.mu.Unlock()
	if nq != 1 {
		t.Fatalf("recovery window holds %d stamps, want exactly 1 (the recovery ping's wire stamp only)", nq)
	}
	if head.Before(before) || head.After(after) {
		t.Errorf("window stamp %v falls outside the recovery write [%v, %v] — not the recovery ping's wire time", head, before, after)
	}
}

// TestRttPoisonSuppressesPendingPairing pins the suppression at the unit
// level (#242 fix phase), both halves: a CLEAN production write adds no
// stamp while the window is poisoned, and a poisoned window drops the next
// pong even when a stamp sits in the queue — the drop must not depend on
// the queue happening to be empty (the production writer keeps it empty
// while poisoned; the seam proves the guarantee is unconditional).
func TestRttPoisonSuppressesPendingPairing(t *testing.T) {
	c, samples := laneFallbackFixture(t)
	fillCtrl(t, c)

	// Pre-state: one CLEAN ping crosses first and leaves its stamp queued,
	// so the fallback's window-clear has something observable to void.
	<-c.ctrl
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf0 := takeCtrlPing(t, c, cap(c.ctrl)-1)
	if !rf0.pongDeadline {
		t.Fatal("clean ping lost its pong-deadline marker")
	}
	if !c.writeFrame(rf0) {
		t.Fatal("clean ping failed to write")
	}
	c.mu.Lock()
	nq := len(c.pingQ)
	c.mu.Unlock()
	if nq != 1 {
		t.Fatalf("pre-state: queue holds %d stamps, want exactly 1 (the clean ping's)", nq)
	}

	// Refill ctrl to capacity, then a fallback ping poisons the window.
	for i := 0; i < cap(c.ctrl); i++ {
		c.ctrl <- rawFrame{}
	}
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf1 := <-c.out
	if !rf1.pongDeadline {
		t.Fatal("data-lane ping lost its pong-deadline marker")
	}
	if !c.writeFrame(rf1) {
		t.Fatal("fallback ping failed to write")
	}
	c.mu.Lock()
	poisoned, nq := c.rttPoisoned, len(c.pingQ)
	c.mu.Unlock()
	if !poisoned || nq != 0 {
		t.Fatalf("after the fallback write: poisoned=%v stamps=%d, want true/0 — the window-clear must void the clean ping's stamp", poisoned, nq)
	}

	// Skip-stamp arm: a clean ping crossing while the window is poisoned
	// adds no stamp — its pong could otherwise be eaten by a pong answering
	// an older, already-voided ping.
	<-c.ctrl // free a slot so the clean ping rides ctrl, not the full lane
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	rf2 := takeCtrlPing(t, c, cap(c.ctrl)-1)
	if !rf2.pongDeadline {
		t.Fatal("clean ping lost its pong-deadline marker")
	}
	if !c.writeFrame(rf2) {
		t.Fatal("clean ping failed to write")
	}
	c.mu.Lock()
	nq = len(c.pingQ)
	c.mu.Unlock()
	if nq != 0 {
		t.Fatalf("clean write during the poisoned window added %d stamps, want 0", nq)
	}

	// Drop arm: force a stamp into the poisoned window through the seam
	// (models "a written ping left a stamp" bypassing the skip) and deliver
	// the pong — suppression must hold regardless of how the stamp got
	// there. A ~2s-old stamp would land as a huge sample if paired.
	c.armPongWatchAt(time.Now().Add(-2 * time.Second))
	c.recordPongRTT()
	if len(*samples) != 0 {
		t.Fatalf("poisoned window paired a stamp despite the poison: %d samples (%v)", len(*samples), *samples)
	}
	c.mu.Lock()
	poisoned, nq = c.rttPoisoned, len(c.pingQ)
	c.mu.Unlock()
	if poisoned || nq != 0 {
		t.Fatalf("after the dropped pong: poisoned=%v stamps=%d, want false/0 (the drop lifts the mark and clears defensively)", poisoned, nq)
	}
}
