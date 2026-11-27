// Ticket #39 hardening tests (conn.go): the bounded routeInflight delivery
// (a stalled request consumer drops the channel with an honest reason
// instead of head-of-line-blocking the pump until the liveness teardown
// misattributes a dead peer) and the pong deadline stamped at the ping's
// WIRE time rather than its enqueue time.
package fed

import (
	"bytes"
	"context"
	"io"
	"log"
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

// A healthy peer that is BUSY RECEIVING (a full out-queue of large frames
// that cannot hit the wire because the peer's socket buffer is drained
// late) and quiet must survive: the pong watch starts when the ping hits
// the wire, not when it was queued behind the backlog. With the old
// enqueue-stamped deadline the watch fires at ping-enqueue+PongTimeout —
// before the peer ever received the ping — and closes a healthy channel
// ("pong timeout" misattribution).
//
// Deterministic shape: the writer blocks on the unread socket (30 MiB
// queued, the kernel buffers a fraction), so the ping enqueued at the
// first tick is still unwritten when the old deadline would have fired.
// The test then releases the reader; the pong lands after the old
// deadline but well inside the write-stamped one.
func TestPongDeadlineStampedAtWireNotEnqueue(t *testing.T) {
	ws, client := wsPair(t)
	conn := NewConn(ws, Options{
		Log:          log.New(io.Discard, "", 0),
		PingInterval: 1000 * time.Millisecond,
		PongTimeout:  600 * time.Millisecond,
	})
	go conn.Serve(context.Background())
	client.SetReadLimit(ReadLimit)

	// Backlog big enough that the writer is still blocked when the ping
	// is enqueued (queue cap is 64; keep it under so Send never blocks).
	blob := make([]byte, 512<<10)
	for i := 0; i < 60; i++ {
		if err := conn.Send(&ResBody{T: TResBody, ID: "filler", Data: blob}); err != nil {
			t.Fatal(err)
		}
	}
	// One inbound shortly BEFORE the first ping tick: the idle-liveness
	// check (PingInterval+PongTimeout = 1.6 s of silence) must not be what
	// decides this test — only the pong watch can fire first.
	time.Sleep(900 * time.Millisecond)
	wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := client.Write(wctx, websocket.MessageText, []byte(`{"t":"pong"}`)); err != nil {
		t.Fatal(err)
	}
	cancel()
	// Past the OLD deadline (first tick at 1 s + 600 ms): with the bug the
	// channel is already dead here.
	time.Sleep(800 * time.Millisecond)
	if conn.Closed() {
		t.Fatal("healthy peer's channel closed while the ping sat behind the out-queue")
	}

	// Release the reader: it drains the backlog, pongs the ping. The
	// write-stamped watch sees the pong (inbound after the ping's write).
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		ctx := context.Background()
		for {
			rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
			_, data, err := client.Read(rctx)
			rcancel()
			if err != nil {
				return
			}
			if bytes.HasPrefix(data, []byte(`{"t":"ping"}`)) {
				wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = client.Write(wctx, websocket.MessageText, []byte(`{"t":"pong"}`))
				cancel()
			}
		}
	}()
	time.Sleep(1500 * time.Millisecond)
	if conn.Closed() {
		t.Fatal("channel closed after the pong arrived — deadline was not stamped at wire time")
	}
	conn.Close(websocket.StatusNormalClosure, "done")
	select {
	case <-readDone:
	case <-time.After(waitTimeout):
		t.Fatal("client reader did not exit")
	}
}
