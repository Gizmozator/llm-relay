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
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
	"llm-relay/internal/tlscert"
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
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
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

// [33] Mirror of decodeWith's t-check onto the id. The attack-scan fix
// changed HOW the spoof is closed: the peek fast path now BAILS on
// duplicate-id frames, so Peek resolves them with the same last-wins
// verdict as the full parse. The crafted
// {"t":"cancel","id":"decoy","id":"victim"} is therefore handled exactly as
// its full-parse content — a cancel for "victim", which the peer could have
// sent as {"t":"cancel","id":"victim"} directly. The security property is
// unchanged: no frame is ever delivered under an identity that disagrees
// with its decoded body — the old first-wins/last-wins SPLIT was the spoof,
// and consistency removes it at the source. The pump's peeked-vs-parsed id
// guard stays in place as defense in depth for any stale-peek caller.
func TestServeResolvesDuplicateIDLastWins(t *testing.T) {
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
	// The frame resolves last-wins: it arrives as a plain cancel for
	// "victim" — identical to what the peer could send honestly — and is
	// never delivered under the first-wins id "decoy".
	select {
	case id := <-seen:
		if id != "victim" {
			t.Fatalf("duplicate-id frame arrived as %q, want last-wins %q", id, "victim")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("duplicate-id frame was neither resolved nor dropped")
	}
	if strings.Contains(buf.String(), "peeked id") {
		t.Fatalf("consistent frame tripped the id-divergence guard:\n%s", buf.String())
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

// [ocr #48-high] A failed RELAYED-origin Send must report through
// pushHubCatalog's accumulator (the shadowed-ok bug made it a silent no-op,
// so pushAll skipped the re-arm for exactly this path). The lever: origin 5
// advertises a model the JSON encoder cannot render (NaN bench), so the
// relayed frame's Send fails while the destination channel itself stays
// healthy and the hub's own frame still delivers — the partial-push case.
func TestCatalogRelaySendFailureRearms(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// Destination peer 6: a live channel whose writer forwards to a wsPair
	// client the test reads (no Serve needed — Send only queues, the writer
	// drains).
	srv, client := wsPair(t)
	dest := NewConn(srv, hardenOpts())
	mgr.hub.register(&entry{conn: dest, info: PeerInfo{PeerID: 6}})
	mgr.cats.mu.Lock()
	mgr.cats.spoke[5] = []CatalogModel{{Name: "m", BenchTokPerS: math.NaN()}}
	armed := mgr.cats.timer != nil
	mgr.cats.mu.Unlock()
	if armed {
		t.Fatal("debounce already armed before the push")
	}
	mgr.cats.pushAll()
	mgr.cats.mu.Lock()
	armed = mgr.cats.timer != nil
	mgr.cats.mu.Unlock()
	if !armed {
		t.Fatal("failed relayed send did not re-arm the debounce (shadowed ok?)")
	}
	// The hub's own frame still went out (partial push, not abort) and it is
	// the ONLY frame: the relayed one failed at encode, before the wire.
	deadline := time.Now().Add(10 * time.Second)
	for got := false; !got; {
		if time.Now().After(deadline) {
			t.Fatal("hub's own frame never arrived")
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, data, err := client.Read(rctx)
		rcancel()
		if err != nil {
			continue
		}
		f, err := Decode(data)
		if err != nil {
			continue
		}
		cat, ok := f.(*Catalog)
		if !ok {
			continue
		}
		if cat.Origin != 0 {
			t.Fatalf("relayed frame reached the wire: origin %d", cat.Origin)
		}
		got = true
	}
}

// [ocr #48-medium] Consecutive failed pushes double the retry delay from the
// debounce up to pushRetryMax (a persistent failure must not retry at the
// edit-coalescing cadence forever); a fully delivered push ends the streak.
func TestCatalogFailureBackoffGrowsAndResets(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: 100 * time.Millisecond})
	defer mgr.Close()
	cc := mgr.cats
	want := 200 * time.Millisecond
	for i := 0; i < 5; i++ {
		cc.rearmAfterFailure()
		cc.mu.Lock()
		got := cc.retry
		cc.mu.Unlock()
		if got != want {
			t.Fatalf("backoff step %d: retry=%v, want %v", i, got, want)
		}
		want *= 2
	}
	// Capped: a streak longer than the cap never exceeds it.
	cc.mu.Lock()
	cc.retry = 40 * time.Second
	cc.mu.Unlock()
	cc.rearmAfterFailure()
	cc.mu.Lock()
	capped := cc.retry
	cc.mu.Unlock()
	if capped != pushRetryMax {
		t.Fatalf("backoff cap: retry=%v, want %v", capped, pushRetryMax)
	}
	// A fully delivered push (hub role, nobody online = nothing failed)
	// clears the streak: the next isolated failure starts at the debounce.
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	cc.pushAll()
	cc.mu.Lock()
	after := cc.retry
	cc.mu.Unlock()
	if after != 0 {
		t.Fatalf("successful push did not reset the backoff: retry=%v", after)
	}
}

// [ocr #48-low7] The transit pump's requester-death handle must come from
// the SAME Conn it sends to: a second registry lookup can land on a
// reconnect that slipped in between, pairing the dying channel with the NEW
// channel's open Done — the death branch would never fire.
func TestFromDonePairsWithCapturedConn(t *testing.T) {
	hub := NewHub(nil, hardenOpts(), "hub", "v")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wsA, _ := wsPair(t)
	a := NewConn(wsA, hardenOpts())
	go a.Serve(ctx)
	hub.register(&entry{conn: a, info: PeerInfo{PeerID: 9}})
	from := hub.connFor(9)
	if from != a {
		t.Fatal("connFor did not return the registered Conn")
	}
	done := from.Done()
	// The requester reconnects: the registry now holds a fresh channel…
	wsB, _ := wsPair(t)
	b := NewConn(wsB, hardenOpts())
	go b.Serve(ctx)
	hub.register(&entry{conn: b, info: PeerInfo{PeerID: 9}})
	// …and the ORIGINAL channel dies. The captured Done observes it; the
	// registry re-resolves to the live replacement (the two-lookup window).
	a.Close(websocket.StatusNormalClosure, "gone")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("captured Done did not fire when its own Conn died")
	}
	select {
	case <-hub.connDone(9):
		t.Fatal("registry lookup resolved to the replacement — a second lookup would miss the death")
	default:
	}
}

// [ocr #48-low8] The dialer's post-connect push goroutine must be covered by
// stop(): Manager.Close's teardown guarantee is that no DB access outlives
// it, and an escaped push races the sql.DB close. Lever: hold pushMu so the
// redial's push parks at its first line; Close must then block until the
// push is released.
func TestDialerStopWaitsForCatalogPush(t *testing.T) {
	drop := make(chan struct{})
	mux := http.NewServeMux()
	mux.Handle("GET /federation/v1/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		ack, _ := Encode(&HelloAck{T: THelloAck, Proto: Protocol, Name: "h", Version: "v"})
		if err := c.Write(ctx, websocket.MessageText, ack); err != nil {
			return
		}
		<-drop
		_ = c.Close(websocket.StatusGoingAway, "bye")
	}))
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	d := scanDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: srv.URL, HubToken: "tok",
		HubPin: tlscert.Fingerprint(srv.Certificate().Raw),
	}); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour,
		BackoffMin: 50 * time.Millisecond, BackoffMax: 200 * time.Millisecond})
	defer mgr.Close()
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	waitConnected := func(what string, holdsPush bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for connected, _, _ := mgr.SpokeStatus(); !connected; {
			if time.Now().After(deadline) {
				if holdsPush {
					mgr.cats.pushMu.Unlock() // else the deferred Close wedges
				}
				t.Fatalf("spoke channel never came up (%s)", what)
			}
			time.Sleep(20 * time.Millisecond)
			connected, _, _ = mgr.SpokeStatus()
		}
	}
	waitConnected("baseline", false)
	// Hold pushMu: every post-connect push now parks before touching the DB
	// or the channel. Drop the live channel: the redial's push parks.
	mgr.cats.pushMu.Lock()
	close(drop)
	waitConnected("redial", true)
	// setSpokeConn (what SpokeStatus reports) runs synchronously before the
	// push goroutine is launched, so "connected" means the parked push
	// exists; the margin covers the goroutine reaching pushMu.
	time.Sleep(150 * time.Millisecond)
	closed := make(chan struct{})
	go func() { mgr.Close(); close(closed) }()
	select {
	case <-closed:
		mgr.cats.pushMu.Unlock()
		t.Fatal("Manager.Close returned while the post-connect catalog push was still in flight (untracked goroutine)")
	case <-time.After(300 * time.Millisecond):
	}
	mgr.cats.pushMu.Unlock()
	select {
	case <-closed:
	case <-time.After(20 * time.Second):
		t.Fatal("Close never returned after the push was released")
	}
}

// Leak scan (ocr #48 round): the SPOKE lifecycle — dialer, its tracked
// post-connect push (#48-low8), hub pumps — must not leave goroutines
// behind across connect/Close cycles.
func TestHarden48LeakScanSpoke(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /federation/v1/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		ack, _ := Encode(&HelloAck{T: THelloAck, Proto: Protocol, Name: "h", Version: "v"})
		if err := c.Write(ctx, websocket.MessageText, ack); err != nil {
			return
		}
		for { // hold until the spoke closes its side
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}))
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	time.Sleep(300 * time.Millisecond) // let stragglers from earlier tests die
	base := runtime.NumGoroutine()
	for i := 0; i < 3; i++ {
		d := scanDB(t)
		if err := store.PutFederationSettings(d, store.FederationSettings{
			Role: store.FedRoleSpoke, HubURL: srv.URL, HubToken: "tok",
			HubPin: tlscert.Fingerprint(srv.Certificate().Raw),
		}); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
			PingInterval: time.Hour, PongTimeout: time.Hour,
			BackoffMin: 50 * time.Millisecond, BackoffMax: 100 * time.Millisecond})
		if err := mgr.Reload(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for connected, _, _ := mgr.SpokeStatus(); !connected; {
			if time.Now().After(deadline) {
				t.Fatal("spoke never connected")
			}
			time.Sleep(20 * time.Millisecond)
			connected, _, _ = mgr.SpokeStatus()
		}
		mgr.Close()
		_ = d.Close()
	}
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > base+2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base+2 {
		buf := make([]byte, 1<<16)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutine leak: baseline %d, after 3 spoke lifecycles %d\n%s", base, n, buf)
	}
}
