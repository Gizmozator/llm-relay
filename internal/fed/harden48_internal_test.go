// Internal (package fed) regression tests for the scan-2 hardening batch
// (#48): the debounce-timer identity guard, the failed-push re-arm, the
// bounded catalog send, the ping/pong control lane, deterministic
// ErrClosed, the duplicate-id dispatch guard, the onStatus guards, the
// transit panic guards, the captured requester-death handle, the over-cap
// tunnel abort, Close's pump quiesce, and the setPeerOnline lock.
package fed

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

func hardenOpts() Options {
	return Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour}
}

// syncBuf is a log sink a running pump goroutine may write to while the
// test reads it (plain bytes.Buffer would race under -race).
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// [27] The debounce callback must clear cc.timer only when its own arm is
// still the current one. Timer.Stop returns false once the callback has
// started, so a changed() landing in that window installs a newer arm — an
// unconditional nil orphaned it (fires later, untracked, unstoppable).
func TestCatalogFireKeepsNewerTimer(t *testing.T) {
	mgr := NewManager(scanDB(t), &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	cc := mgr.cats
	cc.changed() // T1 (would fire in an hour — never during the test)
	cc.mu.Lock()
	stale := cc.timerGen
	cc.mu.Unlock()
	if stale == 0 {
		t.Fatal("changed() did not bump the debounce generation")
	}
	// The race window: T1 has fired and its callback is between the fire
	// and its cc.mu acquisition; a new change lands and arms T2 (T1's
	// Stop returns false — the callback already started).
	cc.changed()
	cc.mu.Lock()
	fresh := cc.timerGen
	cc.mu.Unlock()
	if fresh == stale {
		t.Fatal("second changed() did not advance the debounce generation")
	}
	// The stale callback finally runs: it must NOT clear the newer arm.
	cc.fire(stale)
	cc.mu.Lock()
	armed, cur := cc.timer != nil, cc.timerGen
	cc.mu.Unlock()
	if !armed || cur != fresh {
		t.Fatal("stale callback orphaned the live timer (cc.timer lost the newer arm)")
	}
	// The current arm's own callback still clears it.
	cc.fire(fresh)
	cc.mu.Lock()
	armed = cc.timer != nil
	cc.mu.Unlock()
	if armed {
		t.Fatal("the current callback did not clear cc.timer")
	}
}

// [28] A push that could not deliver everything (a read failed, a Send
// failed) must re-arm the debounce: without this the receivers keep the
// previous catalog until some UNRELATED change triggers a push, so a
// transient DB blip leaves the catalog wrong forever.
func TestCatalogPushRearmsOnFailure(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// One live peer channel so pushAll reaches the per-peer push at all.
	ws, _ := wsPair(t)
	conn := NewConn(ws, hardenOpts())
	go conn.Serve(context.Background())
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 5}})
	// Every per-peer read now fails (the shareable list rides the models
	// table; the group read may fail too — either way the push is partial).
	if _, err := d.Exec(`DROP TABLE models`); err != nil {
		t.Fatal(err)
	}
	mgr.cats.pushAll()
	mgr.cats.mu.Lock()
	armed := mgr.cats.timer != nil
	mgr.cats.mu.Unlock()
	if !armed {
		t.Fatal("a failed push was dropped without re-arming the debounce")
	}
}

// [29] SendTimeout bounds the queue wait so one stalled destination cannot
// hold the catalog pushMu hostage; a dead Conn still wins immediately.
func TestSendTimeoutGivesUpOnFullQueue(t *testing.T) {
	c := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	c.out <- rawFrame{} // full, nobody drains (no writer running)
	start := time.Now()
	if err := c.SendTimeout(&Catalog{T: TCatalog}, 50*time.Millisecond); err == nil {
		t.Fatal("SendTimeout accepted a full data queue")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("SendTimeout did not bound the wait: %v", d)
	}
	close(c.closed)
	if err := c.SendTimeout(&Catalog{T: TCatalog}, time.Second); !errors.Is(err, ErrClosed) {
		t.Fatalf("SendTimeout on a closed Conn: %v, want ErrClosed", err)
	}
}

// [30] Ping/pong ride a control lane the writer drains first: with the data
// queue full the read pump's pong reply must not block (a stalled pump
// lets lastInbound go stale and our own pinger closes a live-but-slow
// peer). Bulk data still backpressures normally.
func TestPongBypassesFullOutQueue(t *testing.T) {
	c := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	c.out <- rawFrame{} // data lane full, no writer draining it
	done := make(chan error, 1)
	go func() { done <- c.Send(&Pong{T: TPong}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("pong send failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pong blocked behind the full data queue (no control lane)")
	}
	if err := c.Send(&Ping{T: TPing}); err != nil {
		t.Fatal(err)
	}
	// Both control frames landed on the ctrl lane, pong first; only the
	// ping carries the pong-watch marker.
	if rf := <-c.ctrl; rf.pongDeadline {
		t.Error("pong must not carry the pong-deadline marker")
	}
	if rf := <-c.ctrl; !rf.pongDeadline {
		t.Error("ping must carry the pong-deadline marker")
	}
	// Bulk data still queues (blocking) on the data lane.
	blocked := make(chan error, 1)
	go func() { blocked <- c.Send(&Catalog{T: TCatalog}) }()
	select {
	case <-blocked:
		t.Fatal("data frame did not block behind the full data queue")
	case <-time.After(100 * time.Millisecond):
	}
}

// [31] With a free slot AND a dead Conn both ready, the old single select
// picked at random and could surface ErrTooManyInflight for a Conn that is
// simply gone. Closed must win deterministically.
func TestOpenRequestClosedConnIsDeterministicallyErrClosed(t *testing.T) {
	ws, _ := wsPair(t)
	c := NewConn(ws, hardenOpts())
	c.Close(websocket.StatusNormalClosure, "done")
	for i := 0; i < 500; i++ {
		if _, _, err := c.OpenRequest("x"); !errors.Is(err, ErrClosed) {
			t.Fatalf("OpenRequest on a closed Conn returned %v (attempt %d)", err, i)
		}
	}
}

// [33] Mirror of decodeWith's t-check onto the id: the peek routes on the
// FIRST "id" while encoding/json lets a duplicate key win, so
// {"t":"cancel","id":"decoy","id":"victim"} must never reach onCancel with
// id=victim.
func TestServeDropsDuplicateIDSpoof(t *testing.T) {
	server, client := wsPair(t)
	buf := &syncBuf{}
	c := NewConn(server, Options{Log: log.New(buf, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	seen := make(chan string, 4)
	c.On(TCancel, func(_ *Conn, f Frame) { seen <- f.(*Cancel).ID })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)
	wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
	defer wcancel()
	if err := client.Write(wctx, websocket.MessageText,
		[]byte(`{"t":"cancel","id":"decoy","id":"victim"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-seen:
		t.Fatalf("crafted duplicate-id frame reached the handler with id %q", id)
	case <-time.After(500 * time.Millisecond):
	}
	if !strings.Contains(buf.String(), "peeked id") {
		t.Fatalf("no drop logged:\n%s", buf.String())
	}
	// Honest frames are untouched.
	if err := client.Write(wctx, websocket.MessageText,
		[]byte(`{"t":"cancel","id":"ok1"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-seen:
		if id != "ok1" {
			t.Fatalf("honest frame arrived with id %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("honest cancel frame was dropped")
	}
}

// [40] onStatus carries the same role/channel guard onCatalog runs: a
// dying channel's queued frame must not flip rows after a role transition
// or on a replaced channel.
func TestOnStatusGuardsRoleAndChannel(t *testing.T) {
	d := scanDB(t)
	buf := &syncBuf{}
	mgr := NewManager(d, &Options{Log: log.New(buf, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	c := &Conn{closed: make(chan struct{})}
	// Standalone: a status frame must not reach the materializer.
	mgr.onStatus(c, 7, &Status{T: TStatus, PeerID: 3, Online: true})
	if !strings.Contains(buf.String(), "no longer spoke") {
		t.Fatalf("status on a non-spoke was not dropped:\n%s", buf.String())
	}
	// Spoke, but the channel is not the registered one (replaced): drop.
	// The role is stamped directly (not via Reload) so no dialer starts
	// and nothing else writes the log buffer concurrently.
	role := store.FedRoleSpoke
	mgr.roleVal.Store(&role)
	mgr.onStatus(c, 7, &Status{T: TStatus, PeerID: 3, Online: true})
	if !strings.Contains(buf.String(), "replaced channel") {
		t.Fatalf("status on a replaced channel was not dropped:\n%s", buf.String())
	}
}

// [41] transitFrame runs outside dispatch's recover and parses peer data:
// a panic must answer the requester honestly and unwind the route + the
// target slot, not take the process down. The nil db makes the
// attribution read panic exactly like an unguarded parse would.
func TestTransitFrameRecoverAnswersRequester(t *testing.T) {
	buf := &syncBuf{}
	hub := NewHub(nil, Options{Log: log.New(buf, "", 0)}, "hub", "v")
	ws, _ := wsPair(t)
	target := NewConn(ws, hardenOpts())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go target.Serve(ctx)
	hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
	m := &Manager{hub: hub, opts: Options{Log: log.New(buf, "", 0)},
		served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
	m.transitFrame(9, 1, &Req{T: TReq, ID: "r1", TargetPeer: 7,
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
	if !strings.Contains(buf.String(), "transit r1 panicked") {
		t.Fatalf("no recover logged:\n%s", buf.String())
	}
	if m.takeTransit("r1") != nil {
		t.Fatal("transit route left behind after the panic")
	}
	if _, _, err := hub.OpenRequest(7, "r1"); err != nil {
		t.Fatalf("target in-flight slot not released: %v", err)
	}
}

// [41] The pump's own guard: a panic mid-pump (here: meterTransit hitting
// the nil db) ends the stream with an error frame + a Cancel to the target
// and still runs the cleanup defer.
func TestTransitPumpRecover(t *testing.T) {
	buf := &syncBuf{}
	hub := NewHub(nil, Options{Log: log.New(buf, "", 0)}, "hub", "v")
	tws, _ := wsPair(t)
	target := NewConn(tws, hardenOpts())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go target.Serve(ctx)
	hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
	rws, _ := wsPair(t)
	from := NewConn(rws, hardenOpts())
	go from.Serve(ctx)
	hub.register(&entry{conn: from, info: PeerInfo{PeerID: 9}})
	m := &Manager{hub: hub, opts: Options{Log: log.New(buf, "", 0)},
		served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
	_, release, err := hub.OpenRequest(7, "r1") // hold the target slot
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan Frame, 4) // the routed frames, driven by this test
	req := &Req{T: TReq, ID: "r1", TargetPeer: 7, Path: "/v1/chat/completions",
		Body: []byte(`{"model":"m"}`)}
	m.registerTransit("r1", 7)
	mt := &transitMeter{path: req.Path, reqBody: req.Body}
	// Usage-carrying body so meterTransit gets past usage extraction and
	// reaches the store read that panics on the nil db.
	ch <- &ResBody{T: TResBody, ID: "r1", Data: []byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`)}
	ch <- &ResEnd{T: TResEnd, ID: "r1"}
	m.pumpTransit(from, 9, req, ch, nil, nil, mt, release) // synchronous
	if !strings.Contains(buf.String(), "transit pump r1 panicked") {
		t.Fatalf("no pump recover logged:\n%s", buf.String())
	}
	if m.takeTransit("r1") != nil {
		t.Fatal("transit route left behind after the pump panic")
	}
	if _, _, err := hub.OpenRequest(7, "r1"); err != nil {
		t.Fatalf("target in-flight slot not released: %v", err)
	}
}

// [43] The requester-death handle is captured ONCE: a requester reconnect
// swaps a fresh open channel into the registry, and a per-iteration
// re-resolve would watch the NEW channel — the death branch would stop
// firing and the target would generate into nobody.
func TestTransitPumpDiesWithOriginalRequesterChannel(t *testing.T) {
	d := scanDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spokeA", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(d, Options{Log: log.New(io.Discard, "", 0)}, "hub", "v")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tws, tclient := wsPair(t)
	target := NewConn(tws, hardenOpts())
	go target.Serve(ctx)
	hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
	rws, _ := wsPair(t)
	old := NewConn(rws, hardenOpts())
	go old.Serve(ctx)
	hub.register(&entry{conn: old, info: PeerInfo{PeerID: peer.ID}})
	m := &Manager{db: d, hub: hub, opts: Options{Log: log.New(io.Discard, "", 0)},
		served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
	m.transitFrame(peer.ID, 1, &Req{T: TReq, ID: "r1", TargetPeer: 7,
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
	// The requester reconnects (register replaces AND kills the old one).
	nws, _ := wsPair(t)
	fresh := NewConn(nws, hardenOpts())
	go fresh.Serve(ctx)
	hub.register(&entry{conn: fresh, info: PeerInfo{PeerID: peer.ID}})
	// The target must see the forwarded req, then the Cancel the pump
	// sends when the ORIGINAL requester channel dies.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("pump never noticed the original requester channel dying " +
				"(connDone re-resolved to the replacement)")
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, data, err := tclient.Read(rctx)
		rcancel()
		if err != nil {
			continue
		}
		f, err := Decode(data)
		if err != nil {
			continue
		}
		if _, ok := f.(*Cancel); ok {
			return
		}
	}
}

// [45] The over-cap ResBody abort must Cancel the far side like the
// pipe-write and ctx.Done aborts do — release() unregisters the id, and
// without the Cancel the peer streams into a dead route.
func TestPumpTunnelOverCapAbortsFarSide(t *testing.T) {
	m := &Manager{opts: Options{Log: log.New(io.Discard, "", 0)}}
	sent := make(chan Frame, 4)
	tun := &tunnel{send: func(f Frame) error { sent <- f; return nil }}
	ch := make(chan Frame, 4)
	pr, pw := io.Pipe()
	go m.pumpTunnel(tun, "r1", ch, func() {}, pw, context.Background())
	ch <- &ResBody{T: TResBody, ID: "r1", Data: make([]byte, MaxBody+1)}
	if _, err := io.ReadAll(pr); err == nil {
		t.Fatal("over-cap chunk reached the consumer without an error")
	}
	select {
	case f := <-sent:
		if _, ok := f.(*Cancel); !ok {
			t.Fatalf("expected a Cancel, got %T", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("over-cap abort closed the pipe without cancelling the far side")
	}
}

// [36] Manager.Close must wait (bounded) for pumps to exit: a pump
// mid-onCatalog writing after Close returns races the shutdown teardown.
func TestManagerCloseQuiescesPumps(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	server, client := wsPair(t)
	c := NewConn(server, hardenOpts())
	inside := make(chan struct{})
	release := make(chan struct{})
	c.On(TStatus, func(*Conn, Frame) { close(inside); <-release })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)
	mgr.hub.register(&entry{conn: c, info: PeerInfo{PeerID: 5}})
	data, err := Encode(&Status{T: TStatus, PeerID: 5})
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
	defer wcancel()
	if err := client.Write(wctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	<-inside
	closed := make(chan struct{})
	go func() { mgr.Close(); close(closed) }()
	select {
	case <-closed:
		close(release)
		t.Fatal("Close returned while a pump was mid-handler (fire-and-forget CloseAll)")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(15 * time.Second):
		t.Fatal("Close never returned after the pump exited")
	}
}

// [37] setPeerOnline (peer-event worker) must serialize with
// materialization: peerBackend's trailing SetBackendEnabled(true) could
// re-enable a backend the worker has just disabled.
func TestSetPeerOnlineSerializesWithMaterialization(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	m.mu.Lock()
	done := make(chan struct{})
	go func() { m.setPeerOnline(7, false); close(done) }()
	select {
	case <-done:
		m.mu.Unlock()
		t.Fatal("setPeerOnline ran without the materializer lock")
	case <-time.After(100 * time.Millisecond):
	}
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("setPeerOnline never completed after the lock was released")
	}
}
