// Ticket #39 hardening tests (conn.go): the bounded routeInflight delivery
// (a stalled request consumer drops the channel with an honest reason
// instead of head-of-line-blocking the pump until the liveness teardown
// misattributes a dead peer) and the pong deadline stamped at the ping's
// WIRE time rather than its enqueue time. #268 re-expressed that second
// pin's verdicts against timestamps the test measures itself, so CPU
// contention cannot flip them; the law it guards is unchanged.
package fed

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A consumer that registered a request id but never drains its channel must
// take the channel down quickly (PongTimeout grace) instead of parking the
// shared read pump until the pinger's ~PingInterval+PongTimeout teardown.
// PingInterval is set to an hour here: if the OLD unbounded send is
// restored, nothing closes the channel within the test bound and this fails.
func TestStalledRequestConsumerDropsChannel(t *testing.T) {
	ws, client := wsPair(t)
	conn := NewConn(ws, Options{
		Log:          log.New(io.Discard, "", 0),
		PingInterval: time.Hour,
		PongTimeout:  150 * time.Millisecond,
	})
	go conn.Serve(context.Background())

	if _, _, err := conn.OpenRequest("r1"); err != nil {
		t.Fatal(err)
	}
	// Nobody reads r1's channel: the per-request buffer (32 frames) fills
	// and the 33rd delivery is the one that would block the pump forever.
	wctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	for i := 0; i <= 32; i++ {
		if err := client.Write(wctx, websocket.MessageText,
			[]byte(`{"t":"res_body","id":"r1","data":"eA=="}`)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-conn.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stalled consumer never took the channel down (pump head-of-line-blocked)")
	}
	if !conn.Closed() {
		t.Error("conn not closed after the stall grace")
	}
}

// pinQuietReader drains a pinned fixture's client side: it records the
// instant the ping crosses the wire, blocks until released, then keeps
// draining SILENTLY (no frame is ever written back) until the channel dies.
// err is valid only after <-done (the channel close orders it).
type pinQuietReader struct {
	observed chan time.Time
	release  chan struct{}
	once     sync.Once
	done     chan struct{}
	err      error
}

func (r *pinQuietReader) unblock() { r.once.Do(func() { close(r.release) }) }

func startPinQuietReader(t *testing.T, client *websocket.Conn) *pinQuietReader {
	t.Helper()
	r := &pinQuietReader{
		observed: make(chan time.Time, 1),
		release:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	go func() {
		defer close(r.done)
		ctx := context.Background()
		for {
			rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
			_, data, err := client.Read(rctx)
			rcancel()
			if err != nil {
				r.err = err
				return
			}
			if bytes.HasPrefix(data, []byte(`{"t":"ping"}`)) {
				r.observed <- time.Now()
				<-r.release // quiet mode: drain to EOF, never pong
			}
		}
	}()
	t.Cleanup(r.unblock)
	return r
}

// pinCloseReason extracts the close reason a terminal read error carries
// (mirrors hub_test.go's closeReason idiom; the internal package cannot see
// the fed_test helper).
func pinCloseReason(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Reason
	}
	return ""
}

// A healthy peer that is BUSY RECEIVING (a full out-queue of large frames
// that cannot hit the wire because the peer's socket buffer is drained
// late) and quiet must survive: the pong watch starts when the ping hits
// the wire, not when it was queued behind the backlog. With the old
// enqueue-stamped deadline the watch fires at ping-enqueue+PongTimeout —
// before the peer ever received the ping — and closes a healthy channel
// ("pong timeout" misattribution).
//
// Deterministic shape (#268 re-expression): the wedge is structural, not
// a timing bet — the kernel socket buffers cap at a few MiB (tcp_wmem max
// on this fleet = 4 MiB) while the filler queues ~42 MB on the wire behind
// a peer that reads nothing, so the writer is guaranteed to stall
// mid-backlog and stay stalled until the test releases it. Every verdict
// below compares timestamps the test itself measured — enqAt (the pin is
// issued), relAt (the wedge is released), obsAt (the client observes the
// ping), and the stamp (production's own wire time, read from the RTT
// queue while the client is paused before any pong) — as inequalities
// between ordered events, never as fixed wall-clock windows: scheduler
// delay shifts the phases together without flipping a verdict. The single
// real-time assumption left is the law itself: an answering peer must do
// so within PongTimeout of the wire stamp (phase C), and a silent peer
// must die exactly that deadline after the stamp (phase B).
//
// Phases: A the unwritten ping arms nothing and closes nothing (kills an
// enqueue-stamped deadline); B the released-but-silent peer dies at
// stamp+PongTimeout, but never inside half the grace (kills a dead or
// zero-grace watchdog); C the answered peer rides through the fire time
// the silent phase faced (kills an inbound-ignoring watchdog).
func TestPongDeadlineStampedAtWireNotEnqueue(t *testing.T) {
	const (
		pinPongTimeout = 600 * time.Millisecond                  // the original pin's law constant, unchanged
		pinWriteBudget = 60 * time.Second                        // test-side WriteTimeout headroom (production default untouched): a wedged frame deadline can never be the env coupling
		pinHold        = 3*pinPongTimeout + 500*time.Millisecond // wedge hold ≫ any enqueue-anchored deadline
		pinStep        = 10 * time.Millisecond
		pinDeathSlack  = 3 * time.Second // poll slack above wire+PongTimeout to detect the death
		pinRescueSlack = 2 * time.Second // poll slack above observation+PongTimeout for the survival proof
	)
	blob := make([]byte, 512<<10) // unchanged from the original pin: 60 frames × ~700 KB on the wire ≈ 42 MB

	type pinned struct {
		conn   *Conn
		client *websocket.Conn
		enqAt  time.Time // the pin was issued here
		relAt  time.Time // the wedge was released here (right after the hold)
	}
	// armWedge builds a Conn whose writer is stalled behind the backlog,
	// issues ONE test-deadlined ping, and holds it there for pinHold.
	// PingInterval is an hour: the liveness pinger is off, every ping in
	// this test is test-issued at a measured instant, and the idle-liveness
	// law (a separate law, pinned elsewhere — e.g. hub_test.go) cannot
	// intersect these phases.
	armWedge := func() pinned {
		ws, client := wsPair(t)
		conn := NewConn(ws, Options{
			Log:          log.New(io.Discard, "", 0),
			PingInterval: time.Hour,
			PongTimeout:  pinPongTimeout,
			WriteTimeout: pinWriteBudget,
			// The no-op RTT sink (ticket #54) exposes production's own
			// wire stamps in pingQ for direct assertion — observability
			// without a new production hook.
			RTT: func(time.Duration) {},
		})
		go conn.Serve(context.Background())
		client.SetReadLimit(ReadLimit)
		for i := 0; i < 60; i++ {
			if err := conn.Send(&ResBody{T: TResBody, ID: "filler", Data: blob}); err != nil {
				t.Fatal(err)
			}
		}
		enqAt := time.Now()
		if err := conn.Send(&Ping{T: TPing}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(pinHold)
		return pinned{conn: conn, client: client, enqAt: enqAt, relAt: time.Now()}
	}

	// ---- phases A+B: one wedged fixture, judged twice ----
	p := armWedge()

	// Phase A — while the ping is off the wire, nothing may be armed,
	// queued away, or closed. An enqueue-stamped variant arms at p.enqAt
	// and dies at p.enqAt+PongTimeout, long before this check lands (the
	// hold is ≥ 3× the law constant, and sleeps never end early).
	if p.conn.Closed() {
		t.Fatalf("phase-A: channel closed %v after the ping was enqueued, while the ping never reached the wire — deadline is enqueue-stamped",
			p.relAt.Sub(p.enqAt))
	}
	if w := p.conn.pongWatch.Load(); w != nil {
		t.Error("phase-A: pong watch armed while the ping sat unwritten behind the backlog")
	}
	if n := len(p.conn.ctrl); n != 1 {
		t.Errorf("phase-A: control lane holds %d frames, want 1 (the unwritten ping) — wedge premise collapsed", n)
	}
	if n := len(p.conn.out); n == 0 {
		t.Error("phase-A: backlog fully drained — wedge premise collapsed (the kernel absorbed the whole filler)")
	}

	// Release the wedge and watch the ping cross the wire. The reader
	// pauses right after the observation, before writing anything: the
	// fixture stays silent exactly as the law's quiet-peer case demands.
	rd := startPinQuietReader(t, p.client)
	var obsAt time.Time
	select {
	case obsAt = <-rd.observed:
	case <-time.After(waitTimeout):
		t.Fatal("phase-B: the ping never crossed the wire after release")
	}

	// Production's own wire stamp, readable now: with the client paused
	// before any pong, pingQ holds exactly this ping's write stamp.
	p.conn.mu.Lock()
	var stamp time.Time
	n := len(p.conn.pingQ)
	if n == 1 {
		stamp = p.conn.pingQ[0]
	}
	p.conn.mu.Unlock()
	if n != 1 {
		t.Fatalf("phase-B: RTT queue holds %d stamps, want exactly 1", n)
	}
	// The load-bearing inequality chain — the re-expressed verdict. The
	// stamp must fall between the release (the writer could not have
	// written the ping before the reader started draining) and the
	// observation (the client cannot have seen it before the server
	// wrote it). An enqueue-stamped variant places the stamp at p.enqAt —
	// a full hold BEFORE the release — and fails both the floor and the
	// margin, with no wall-clock luck involved.
	if stamp.Before(p.relAt) {
		t.Errorf("phase-B: wire stamp %v precedes the wedge release %v (enqueue was %v) — deadline is enqueue-stamped",
			stamp, p.relAt, p.enqAt)
	}
	if d := stamp.Sub(p.enqAt); d < pinHold-pinStep {
		t.Errorf("phase-B: stamp landed %v after enqueue, want ≥ %v — the ping must have sat unwritten for the whole hold",
			d, pinHold-pinStep)
	}
	if stamp.After(obsAt) {
		t.Errorf("phase-B: wire stamp %v postdates the client observation %v — impossible ordering", stamp, obsAt)
	}

	// Phase B — silence past the stamp must still die, but only after the
	// grace: at half a PongTimeout past the observation the channel must
	// still be alive. The earliest lawful death is stamp+PongTimeout,
	// which cannot precede obsAt+PongTimeout/2 while the observation lags
	// the stamp by less than half the budget (same-host handoff: µs–ms).
	rd.unblock() // drain the backlog to EOF, silently
	graceEnd := obsAt.Add(pinPongTimeout / 2)
	for time.Now().Before(graceEnd) {
		if p.conn.Closed() {
			t.Fatalf("phase-B: channel died inside the PongTimeout grace (≤ %v past the wire observation) — grace not honored",
				pinPongTimeout/2)
		}
		time.Sleep(pinStep)
	}
	deathBy := obsAt.Add(pinPongTimeout + pinDeathSlack)
	diedAt := time.Time{}
	for {
		if p.conn.Closed() {
			diedAt = time.Now()
			break
		}
		if time.Now().After(deathBy) {
			t.Fatal("phase-B: the silent peer never hit the pong deadline — the watchdog failed to fire")
		}
		time.Sleep(pinStep)
	}
	select {
	case <-rd.done:
	case <-time.After(waitTimeout):
		t.Fatal("phase-B: client reader did not exit after the watchdog close")
	}
	if got := websocket.CloseStatus(rd.err); got != websocket.StatusPolicyViolation {
		t.Errorf("phase-B: close status = %v (%v), want PolicyViolation", got, rd.err)
	}
	if got := pinCloseReason(rd.err); got != "pong timeout" {
		t.Errorf("phase-B: close reason = %q, want %q", got, "pong timeout")
	}
	t.Logf("phase-B measurements: stamp-enqueue=%v, observation-to-death=%v (law constant %v, slack %v)",
		stamp.Sub(p.enqAt), diedAt.Sub(obsAt), pinPongTimeout, pinDeathSlack)

	p.conn.Close(websocket.StatusNormalClosure, "done") // idempotent after the watchdog close
	select {
	case <-p.conn.Done():
	case <-time.After(waitTimeout):
		t.Error("phase-B: read pump did not exit")
	}

	// ---- phase C: the answered peer survives the fire time ----
	// Fresh fixture: same wedge, same law; this client answers the ping
	// the instant it sees it. The watch still fires at stamp'+PongTimeout
	// ≤ obsAt'+PongTimeout — inside the survival window below — but the
	// inbound rescue landed long before, so the channel must ride through
	// obsAt'+PongTimeout+slack. The only speed assumption is the law
	// itself: answer within PongTimeout of the wire stamp. An
	// inbound-ignoring watchdog dies here, an answered peer notwithstanding.
	q := armWedge()
	obsC := make(chan time.Time, 1)
	doneC := make(chan struct{})
	go func() {
		defer close(doneC)
		ctx := context.Background()
		for {
			rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
			_, data, err := q.client.Read(rctx)
			rcancel()
			if err != nil {
				return
			}
			if bytes.HasPrefix(data, []byte(`{"t":"ping"}`)) {
				select {
				case obsC <- time.Now():
				default:
				}
				wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = q.client.Write(wctx, websocket.MessageText, []byte(`{"t":"pong"}`))
				cancel()
			}
		}
	}()
	var obsAtC time.Time
	select {
	case obsAtC = <-obsC:
	case <-time.After(waitTimeout):
		t.Fatal("phase-C: the ping never crossed the wire")
	}
	rescueEnd := obsAtC.Add(pinPongTimeout + pinRescueSlack)
	for time.Now().Before(rescueEnd) {
		if q.conn.Closed() {
			t.Fatalf("phase-C: the answered peer's channel closed inside the rescue window — a timely inbound did not stop the watch")
		}
		time.Sleep(pinStep)
	}
	t.Logf("phase-C measurements: rode through obs+%v with the watch firing at stamp'+%v ≤ obs'+%v",
		pinPongTimeout+pinRescueSlack, pinPongTimeout, pinPongTimeout)

	q.conn.Close(websocket.StatusNormalClosure, "done")
	select {
	case <-doneC:
	case <-time.After(waitTimeout):
		t.Fatal("phase-C: client reader did not exit")
	}
	select {
	case <-q.conn.Done():
	case <-time.After(waitTimeout):
		t.Error("phase-C: read pump did not exit")
	}
}
