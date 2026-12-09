// #235: the ticket's claimed defect is REFUTED against the real source, and
// this file pins the refutation so a future wiring change cannot silently
// resurrect the hazard.
//
// The claim: RoundTripFed opens the sender-side in-flight slot (tun.open)
// BEFORE io.ReadAll(io.LimitReader(req.Body, …)) with no context/deadline,
// so a local client that opens a request and dribbles body bytes pins a slot
// forever — ~16 of them exhausting the channel's federation capacity for
// everyone.
//
// The CODE SHAPE is real (tunnel.go: the open does precede the read), but the
// REACHABILITY claim is false. Every request that reaches RoundTripFed
// carries a FULLY BUFFERED body, so the open→read window is O(memory) and no
// network stall can occur inside it:
//
//   - the sole production caller is proxy's schemeDispatch
//     (internal/proxy/fedserving.go), fed by the group walk, which builds the
//     forwarded request with bytes.NewReader(fwdBody) (internal/proxy/
//     proxy.go, Forward section) — and fwdBody comes from handle()'s
//     PRE-ROUTING io.ReadAll(io.LimitReader(r.Body, maxBody+1));
//   - EVERY endpoint handler funnels into that same handle() (Chat,
//     Completions, Responses, Messages, Embeddings, Images, ImageEdits,
//     ImageVariations, Speech, Transcriptions, Translations, Moderations);
//   - the dashboard chat rebuilds from buffered bytes (chatidentity.go),
//   - the fed serve side rebuilds from wire-frame bytes (serve.go),
//   - hub transit pumps frames directly — no http.Request at all,
//   - discovery/health probes are GETs with nil bodies; the remote seam
//     (remote/client.go) and the admin bench (api/admin.go) share the same
//     bytes.NewReader discipline.
//
// A dribbling client therefore stalls in handle()'s OWN body read — BEFORE
// any federation slot exists. That is the ordinary server-wide slowloris
// exposure of a box that deliberately carries no ReadTimeout (SSE must
// survive; the comment at cmd/llm-relay/main.go is the authority), NOT
// fed-capacity exhaustion: the wedged client holds its goroutine, its socket
// and (in production) rate/shed entries, and ZERO tunneled-request slots.
// The claimed recovery story ("recovery requires the HTTP layer to notice")
// inverts the truth: the HTTP layer is exactly where the stall lives, and it
// never touched a slot.
//
// The two pins below encode the disproof:
//
//  1. TestDrippingBodyCannotExhaustFedSlots — the ticket's own scenario
//     through the REAL channel pair: MaxInflight clients each push ONE body
//     byte and stall. While they hang, MaxInflight honest chats must ALL be
//     served (the cap oracle: under the claimed mechanism the drippers hold
//     every sender slot and the burst comes back 502), the hub engine must
//     see ZERO attacker frames, and every dripper must complete normally the
//     moment its body finishes. If a future refactor ever routes a LIVE,
//     not-yet-complete request body into the tunnel read (handle() growing
//     lazy/streaming, a new caller passing r.Body straight through), the
//     oracle arm turns RED — that tripwire is this file's reason to exist.
//  2. TestLiveBodyWouldPinSenderSlots — the isolated contract: hand
//     RoundTripFed a body that never completes and the slots ARE pinned (the
//     cap refuses the next open with ErrTooManyInflight). This proves the
//     hazard is real IF the caller contract breaks, and smoke-proves the
//     release accounting hands every slot back exactly once when the stalled
//     reads finally end (the conn-level done func is sync.Once-guarded,
//     conn.go OpenRequest — double-drain is impossible by construction; the
//     probe here only catches a LEAKED slot, not a theoretical over-release).
//
// Consequence for the ticket's fail-first law: the prescribed RED ("slot held
// forever" on the pre-fix tree) cannot be produced through any shipped path —
// the PREMISSISE fails, not the tree. Both pins are green on the unmodified
// tree by design; the sensitivity demonstration (a slow-tunnel-read mutant
// turning pin 1 RED) is recorded in the #235 report, not committed.
package fed_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// ------------------------------------------------------------ pin 1: e2e

// dripBody is an attacker's request body: it delivers the FIRST byte of a
// well-formed chat JSON and then goes silent until released — after which
// the rest arrives and the body ends. That single delivered byte is the
// ticket's fail-first shape ("writes ONE body byte, stalls past the idle
// bound"); there is no idle bound to stall past, and that is the point.
type dripBody struct {
	payload string
	mu      sync.Mutex
	sent    int
	started *atomic.Int32
	release <-chan struct{}
}

func (b *dripBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	sent := b.sent
	b.mu.Unlock()
	if sent == 0 {
		n := copy(p, b.payload)
		if n > 0 {
			n = 1 // exactly one byte, then silence
			b.started.Add(1)
		}
		b.mu.Lock()
		b.sent += n
		b.mu.Unlock()
		if n > 0 {
			return n, nil
		}
		return 0, nil // empty p: io semantics allow it, retry next round
	}
	if sent >= len(b.payload) {
		return 0, io.EOF
	}
	// Silent since the first byte: block until the test releases the flood.
	<-b.release
	n := copy(p, b.payload[sent:])
	b.mu.Lock()
	b.sent += n
	b.mu.Unlock()
	return n, nil
}

func (b *dripBody) Close() error { return nil }

// TestDrippingBodyCannotExhaustFedSlots is the #235 refutation witness:
// through the real hub-spoke wire, MaxInflight clients streaming ONE body
// byte each cannot consume a single sender-side tunnel slot.
func TestDrippingBodyCannotExhaustFedSlots(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	// The engine delays 300 ms so the honest burst genuinely OCCUPIES sender
	// slots (a loaded channel, not an idle one) while the drippers hang.
	e := newEngine(t, "dripwit", 300*time.Millisecond)
	hub.shareLocalEngine("dripwit", e)

	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "dripwit materialized on the spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='dripwit' AND b.base_url LIKE 'hub://%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: the borrowed row is born gated

	// Control: one well-fed request sails through — the path serves AT ALL
	// before the attack is measured (the #225 well-behaved-peer discipline).
	if resp, body := spoke.chat("dripwit", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-dripwit") {
		t.Fatalf("control chat = %d %s, want 200 from the hub's engine", resp.StatusCode, body)
	}
	baseHits := e.hits.Load()

	const payload = `{"model":"dripwit","messages":[{"role":"user","content":"hello there friend"}]}`
	const n = fed.MaxInflight // the claimed total wedge: one per sender slot
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var started atomic.Int32
	results := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest("POST", spoke.srv.URL+"/v1/chat/completions",
				&dripBody{payload: payload, started: &started, release: release})
			if err != nil {
				results <- -1
				return
			}
			req.Header.Set("Authorization", "Bearer "+spoke.key)
			req.Header.Set("Content-Type", "application/json")
			resp, err := spoke.client.Do(req)
			if err != nil {
				results <- -1
				return
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			results <- resp.StatusCode
		}()
	}
	// Whatever the assertions below do, the attackers must be released before
	// the harness tears down: httptest.Server.Close waits for outstanding
	// requests, and a dripper still stalled would hang cleanup (LIFO: this
	// cleanup runs BEFORE the relays' own).
	t.Cleanup(func() { unblock(); wg.Wait() })

	// Synchronization witness: every attacker's first byte has been pulled by
	// the client transport. NOTE the determinism argument — an attacker can
	// only ever hold a sender slot AFTER passing handle()'s pre-routing body
	// read (same goroutine, strictly ordered), which a stalled body never
	// does. So however scheduling interleaves from here, the capacity oracle
	// below measures what the ticket claims is measurable.
	poll(t, "all drippers connected", func() bool { return int(started.Load()) == n })

	// The cap oracle: MaxInflight honest chats — the most a sender-side cap
	// can carry — must ALL be served while every dripper hangs. Under the
	// claimed mechanism the drippers hold all n slots and the burst is
	// refused (ErrTooManyInflight → 502 via the walk); in reality they hold
	// zero, because their bytes never reach the tunnel.
	const honest = fed.MaxInflight
	var bwg sync.WaitGroup
	var ok, bad atomic.Int32
	for i := 0; i < honest; i++ {
		bwg.Add(1)
		go func() {
			defer bwg.Done()
			resp, body := spoke.chat("dripwit", "")
			if resp.StatusCode == 200 && strings.Contains(string(body), "from-dripwit") {
				ok.Add(1)
			} else {
				bad.Add(1)
			}
		}()
	}
	bwg.Wait()
	if bad.Load() != 0 || ok.Load() != honest {
		t.Fatalf("%d honest chats under %d stalled drippers: ok=%d bad=%d — a body-starved client is holding tunnel slots, which #235 refuted for this wiring", honest, n, ok.Load(), bad.Load())
	}
	// The witness: the hub's engine saw EXACTLY the honest burst — zero
	// attacker frames ever crossed the channel, i.e. RoundTripFed never even
	// opened a slot for a dripper.
	if delta := e.hits.Load() - baseHits; delta != int32(honest) {
		t.Errorf("hub engine saw %d hits during the honest burst (want %d): attacker traffic reached the tunnel", delta, honest)
	}
	// Nobody completed before the release (structural — their bodies cannot
	// finish — but sampling costs nothing and a violation would mean the
	// handlers answered without a body).
	if len(results) != 0 {
		t.Errorf("%d dripper(s) completed before their body was released", len(results))
	}

	// Release the flood: every dripper's body completes and must sail through
	// the FULL path — resolve, walk, tunnel, serve — proving the stall was
	// pure body starvation at the handler and nothing in the tunnel was ever
	// waiting on these requests.
	unblock()
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatalf("drippers never completed after release — the tunnel read wedged on something other than the body")
	}
	for i := 0; i < n; i++ {
		if st := <-results; st != 200 {
			t.Errorf("dripper %d finished with %d, want 200 once its body arrived", i, st)
		}
	}
	if delta := e.hits.Load() - baseHits; delta != int32(honest+n) {
		t.Errorf("hub engine saw %d hits total (want %d): the accounting of served requests drifted", delta, honest+n)
	}
}

// ------------------------------------------------------------ pin 2: unit

// deadBody never completes: its first Read announces arrival (the slot is
// already held by then — tun.open precedes the read) and then blocks until
// released, ending the body with EOF. It models the caller contract
// RoundTripFed's safety depends on: a body that is NOT yet complete when the
// slot opens.
type deadBody struct {
	started *atomic.Int32
	once    sync.Once
	release <-chan struct{}
}

func (b *deadBody) Read(p []byte) (int, error) {
	b.once.Do(func() { b.started.Add(1) })
	<-b.release
	return 0, io.EOF
}

func (b *deadBody) Close() error { return nil }

// TestLiveBodyWouldPinSenderSlots characterizes the ISOLATED contract: if a
// caller ever handed RoundTripFed a live, incomplete body, the open→read
// window would pin exactly the slots the ticket describes (the 17th open is
// refused), and — the accounting smoke — every slot comes back exactly once
// when the stalled reads finally end. Green today because production callers
// buffer first (see the file header); it exists so the hazard stays QUANTIFIED
// and the contract's load-bearing status stays visible.
func TestLiveBodyWouldPinSenderSlots(t *testing.T) {
	// The stub far side answers every Req with an immediate ResEnd error, so
	// a RoundTripFed whose body completes unwinds deterministically.
	stub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		ack, _ := fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: fed.Protocol,
			Name: "stub", Version: "v"})
		if err := c.Write(ctx, websocket.MessageText, ack); err != nil {
			return
		}
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			f, err := fed.Decode(data)
			if err != nil {
				continue
			}
			if rq, ok := f.(*fed.Req); ok {
				end, _ := fed.Encode(&fed.ResEnd{T: fed.TResEnd, ID: rq.ID, Error: "stub served"})
				if err := c.Write(ctx, websocket.MessageText, end); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(stub.Close)

	d := migratedDB(t)
	logs := &safeBuf{}
	mgr := fed.NewManager(d, &fed.Options{
		Log: log.New(logs, "", 0), BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond, PingInterval: time.Hour, PongTimeout: time.Hour,
	})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: stub.URL, HubToken: "fed-tok", HubPin: pinOf(stub),
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	conns, err := store.ListDialableHubConnections(d)
	if err != nil || len(conns) != 1 {
		t.Fatalf("dialable connections: %v (%v)", conns, err)
	}
	deadline := time.Now().Add(fedWaitTimeout)
	for connected, _, _ := mgr.SpokeStatus(); !connected; {
		if time.Now().After(deadline) {
			t.Logf("manager logs:\n%s", logs.String())
			t.Fatal("spoke channel never came up")
		}
		time.Sleep(20 * time.Millisecond)
		connected, _, _ = mgr.SpokeStatus()
	}
	url := fmt.Sprintf("hub://c%d/v1/chat/completions", conns[0].ID)

	const n = fed.MaxInflight
	release := make(chan struct{})
	var started atomic.Int32
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest("POST", url, &deadBody{started: &started, release: release})
			if err != nil {
				errs <- err
				return
			}
			_, err = mgr.RoundTripFed(req)
			errs <- err
		}()
	}
	poll(t, "all stalled reads entered the tunnel", func() bool { return int(started.Load()) == n })

	// The hazard, quantified: with all n slots pinned by incomplete bodies,
	// the next open is refused — ErrTooManyInflight, the dial-class signal
	// the group walk fails over on.
	probe := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("POST", url, strings.NewReader(`{"model":"m"}`))
		_, err := mgr.RoundTripFed(req)
		probe <- err
	}()
	select {
	case err := <-probe:
		if !errors.Is(err, fed.ErrTooManyInflight) {
			t.Fatalf("cap probe under %d stalled reads = %v, want ErrTooManyInflight", n, err)
		}
	case <-time.After(fedWaitTimeout):
		t.Fatal("cap probe never answered while n stalled reads held every slot")
	}

	// Release: every stalled read completes, is answered (the stub's serving
	// error) and gives its slot back.
	close(release)
	doneCh := make(chan struct{})
	go func() { wg.Wait(); close(doneCh) }()
	select {
	case <-doneCh:
	case <-time.After(fedWaitTimeout):
		t.Fatal("stalled reads never unwound after release")
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err == nil || errors.Is(err, fed.ErrTooManyInflight) ||
			!strings.Contains(err.Error(), "stub served") {
			t.Errorf("stalled caller %d ended with %v, want the stub's serving error", i, err)
		}
	}

	// Accounting smoke: after n stalled completions the channel still admits
	// a fresh open. A LEAKED slot would surface here (n leaks = cap again);
	// an over-release is unpinnable at this altitude — conn.go's done func is
	// sync.Once-guarded, so the sem can never double-drain.
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"model":"m"}`))
	res := make(chan error, 1)
	go func() { _, err := mgr.RoundTripFed(req); res <- err }()
	select {
	case err := <-res:
		if errors.Is(err, fed.ErrTooManyInflight) {
			t.Errorf("post-release open refused (%v) — slot accounting drifted", err)
		}
	case <-time.After(fedWaitTimeout):
		t.Error("post-release open never answered")
	}
}
