// Scan-3 hardening round (ticket #138), transit pump: the requester-death
// cancel must reach a peering-link target, and the target-death handle must
// belong to the Conn that owns the request channel.
package fed

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// [scan-3 high] The requester-death cancel must route through sendToTarget:
// req.TargetPeer may be negative (a peering link, -linkID), and hub.Send
// resolves only the spoke registry — it answers ErrNotOnline for a link
// target, the cancel is dropped, and the partner keeps generating (and is
// metered) for a requester that is already gone.
func TestTransitCancelToLinkTargetRoutesViaSendToTarget(t *testing.T) {
	mgr := NewManager(scanDB(t), &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	// The link channel: a bare Conn with no writer goroutine, so whatever
	// the cancel send queues stays readable on out.
	link := &Conn{out: make(chan rawFrame, 4), ctrl: make(chan rawFrame, 8),
		closed: make(chan struct{}), opts: Options{Log: log.New(io.Discard, "", 0)}}
	mgr.setPeerLinkConn(7, link, "partner", "v")
	// Drop it before Close: the teardown closes every link Conn, and this
	// bare one has no socket to close (the notices slow-peer test's rule).
	defer mgr.clearPeerLinkConn(7, link)
	req := &Req{T: TReq, ID: "r1", TargetPeer: -7}
	fromDone := make(chan struct{})
	close(fromDone) // the requester died
	go mgr.pumpTransit(nil, 9, req, nil, make(chan struct{}), fromDone,
		&transitMeter{}, func() {})
	select {
	case rf := <-link.out:
		f, err := Decode(rf.data)
		if err != nil {
			t.Fatalf("decode queued frame: %v", err)
		}
		if c, ok := f.(*Cancel); !ok || c.ID != "r1" {
			t.Fatalf("link received %v, want cancel for r1", f)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the link channel never received the requester-death cancel (hub.Send on a negative target?)")
	}
}

// [scan-3 medium] The transit pump's target-death handle must come from the
// SAME Conn that owns the request channel (the requester side already pairs
// this way, ocr #48-low7): a second registry lookup can land on a reconnect
// that replaced the channel, pairing the dead ch with the NEW channel's
// open Done — the death branch would never fire and the pump would leak.
func TestTargetDonePairsWithOpenedConn(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wsA, _ := wsPair(t)
	a := NewConn(wsA, hardenOpts())
	go a.Serve(ctx)
	mgr.hub.register(&entry{conn: a, info: PeerInfo{PeerID: 9}})
	_, rel, target, err := mgr.openOnTarget(9, "r1")
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if target != a {
		t.Fatal("openOnTarget did not return the Conn it opened on")
	}
	done := target.Done()
	// The target reconnects: the registry now holds a fresh channel…
	wsB, _ := wsPair(t)
	b := NewConn(wsB, hardenOpts())
	go b.Serve(ctx)
	mgr.hub.register(&entry{conn: b, info: PeerInfo{PeerID: 9}})
	// …and the ORIGINAL channel — the one that owns ch — dies. The paired
	// Done observes it; a registry re-resolve sees the live replacement
	// (the two-lookup window the pairing closes).
	a.Close(websocket.StatusNormalClosure, "gone")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("paired Done did not fire when its own Conn died")
	}
	select {
	case <-mgr.hub.connDone(9):
		t.Fatal("registry lookup resolved to the replacement — a second lookup would miss the death")
	default:
	}
}
