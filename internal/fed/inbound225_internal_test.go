// #225: the hub-spoke receive path (onReq) dispatched `go serveFrame` /
// `go transitFrame` with NO inbound acquire while the peering path
// (onPeerReq, #46 M6) has always guarded itself with Conn.TryAcquireInbound
// — a valid-token spoke that pipelines Req frames faster than they are
// served piles unbounded serve/transit goroutines (each a DB owner lookup,
// possibly an upstream generation) against the hub's pool. These pins
// pipeline RAW Req frames on ONE channel — past the sender-side politeness
// cap a real spoke's own OpenRequest enforces, i.e. exactly the buggy or
// compromised peer the receiver-side cap exists for — and demand the busy
// answer for the excess on BOTH dispatch arms. Remove the acquire from
// either arm and TestOnReqCapsBothDispatches dies (the excess is served,
// not refused); make the acquire blocking and it dies on the collection
// budget (the pump wedges and no busy answer ever arrives).
package fed

import (
	"context"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

// busyCapMark is the discriminating fragment of the busy answer both
// dispatch arms must give when the inbound cap is full.
const busyCapMark = "in-flight cap"

// TestOnReqCapsBothDispatches fires seven Req frames at a conn whose
// inbound cap is two: two serve-arm slot holders (parked in a blocking
// handler), one excess serve frame and four excess transit frames
// (positive and negative target bands). Everything past the cap must come
// back as a busy ResEnd with the refused id — never as spawned work.
func TestOnReqCapsBothDispatches(t *testing.T) {
	d := t39DB(t)
	owner, err := store.CreateUser(d, "spoke-owner", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuf{}
	hub := NewHub(d, Options{Log: log.New(buf, "", 0)}, "hub", "v")
	ws, client := wsPair(t)
	client.SetReadLimit(ReadLimit)
	const capN = 2
	opts := hardenOpts()
	opts.InflightCap = capN
	c := NewConn(ws, opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)
	hub.register(&entry{conn: c, info: PeerInfo{PeerID: peer.ID}})

	// The two holds: a serve handler that parks forever (so the served
	// slots never free mid-burst) and a red gate that parks the transit
	// frames after they acquired. Both are released in cleanup.
	releaseServe := make(chan struct{})
	gateHold := make(chan struct{})
	entered := make(chan struct{}, 8)
	var conc, maxConc atomic.Int32
	m := &Manager{db: d, hub: hub, opts: Options{Log: log.New(buf, "", 0)},
		served:  map[string]context.CancelFunc{},
		transit: map[string]*transitRoute{},
		redGate: func(int64) (time.Duration, bool) {
			<-gateHold
			return time.Hour, true
		}}
	m.AttachServe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := conc.Add(1)
		for {
			o := maxConc.Load()
			if n <= o || maxConc.CompareAndSwap(o, n) {
				break
			}
		}
		entered <- struct{}{}
		<-releaseServe
	}))
	c.On(TReq, func(c *Conn, f Frame) { m.onReq(c, peer, 0, f) })
	// LIFO: these run before wsPair's transport teardown, so every parked
	// goroutine unwinds while the conn is still alive.
	t.Cleanup(func() { close(releaseServe); close(gateHold) })

	// Wire order IS the load: the pump dispatches serially and the acquire
	// is inline in onReq, so frames 1-2 take the slots and every frame
	// after them is decided before the next byte is read.
	frames := []struct {
		id     string
		target int64
	}{
		{"s1", 0}, {"s2", 0}, {"s3", 0},
		{"p1", 7}, {"p2", 7},
		{"n1", -3}, {"n2", -3},
	}
	for _, fr := range frames {
		data, err := Encode(&Req{T: TReq, ID: fr.id, TargetPeer: fr.target,
			Method: "POST", Path: "/v1/chat/completions", Body: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = client.Write(wctx, websocket.MessageText, data)
		wcancel()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Collect: exactly the five excess frames must answer with the busy
	// ResEnd, and NOTHING else may arrive on the wire while the cap holds
	// (the two holders are parked; a single stray frame is a dispatch that
	// ran past the cap). Budget: 5 s overall, and two consecutive
	// half-second silences end the wait — generous against scheduling
	// hiccups mid-burst, yet a wedged pump (blocking acquire) or an
	// uncapped tree (nothing ever answers busy) still fails in ~1 s.
	want := map[string]bool{"s3": true, "p1": true, "p2": true, "n1": true, "n2": true}
	got := map[string]bool{}
	budget := time.Now().Add(5 * time.Second)
	silent := 0
	for len(got) < len(want) && time.Now().Before(budget) && silent < 2 {
		f, ok := nextFrame(client, 500*time.Millisecond)
		if !ok {
			silent++
			continue
		}
		silent = 0
		re, isEnd := f.(*ResEnd)
		if !isEnd {
			t.Fatalf("frame %T on the wire during the cap window: only the busy ResEnd may answer an over-cap dispatch, but one ran past the cap", f)
		}
		if !strings.Contains(re.Error, busyCapMark) {
			t.Fatalf("frame %s answered %q, want the busy in-flight-cap refusal: an over-cap dispatch was served instead of refused", re.ID, re.Error)
		}
		if !want[re.ID] {
			t.Fatalf("busy refusal for %s: the refused id is not one of the over-cap frames", re.ID)
		}
		got[re.ID] = true
	}
	if len(got) != len(want) {
		missing := []string{}
		for id := range want {
			if !got[id] {
				missing = append(missing, id)
			}
		}
		t.Fatalf("only %d/%d over-cap frames got the busy answer (missing %v): the hub-spoke receive path is uncapped on at least one dispatch arm", len(got), len(want), missing)
	}
	// Silence after the fifth refusal: the two slot holders are parked, so
	// no frame may follow while the cap holds.
	if f, ok := nextFrame(client, 300*time.Millisecond); ok {
		t.Fatalf("frame %T arrived after the cap answered in full: work spawned past the cap", f)
	}
	// Exactly the cap's worth of serve dispatches ran, and never more than
	// the cap at once (the holders park, so both numbers settle).
	if n := len(entered); n != capN {
		t.Errorf("serve dispatches entered the handler %d times, want %d (the cap)", n, capN)
	}
	if mc := maxConc.Load(); mc > capN {
		t.Errorf("serve concurrency reached %d over an inbound cap of %d", mc, capN)
	}
}

// TestTryAcquireInboundClosedConnRefuses is the CONTRACT pin behind the
// C.50 re-check: a closed conn never hands out a serving slot and never
// leaks a token. It is NOT fail-first — the race window the post-acquire
// re-check closes (close landing between the pre-check and the claim) is
// unreachable from outside a select, the same standing #138's OpenRequest
// re-check shipped in with (conn.go's own comment is the proof); the
// re-check's guard is the mirrored shape + review. What the pin kills is
// the WHOLE closed-handling machinery — pre-check, re-check, the claim
// select's closed case and the token hand-back together — not any single
// component: each lone drop was probed and SURVIVES, the redundant parts
// still answering false on a dead conn (that redundancy is exactly why the
// re-check ships reasoned-only). It does lock the token accounting
// (len(inSem) returns to zero on release).
func TestTryAcquireInboundClosedConnRefuses(t *testing.T) {
	ws, _ := wsPair(t)
	opts := hardenOpts()
	opts.InflightCap = 2
	c := NewConn(ws, opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)

	rel, ok := c.TryAcquireInbound()
	if !ok || rel == nil {
		t.Fatal("a live conn with a free slot must hand out an inbound token")
	}
	rel()
	rel() // the returned release is once-guarded: no double-drain
	if n := len(c.inSem); n != 0 {
		t.Fatalf("inSem holds %d tokens after release, want 0", n)
	}

	c.Close(websocket.StatusNormalClosure, "test")
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("conn never died after Close")
	}
	for i := 0; i < 4; i++ {
		if rel, ok := c.TryAcquireInbound(); ok {
			rel()
			t.Fatalf("attempt %d on a CLOSED conn handed out a serving slot", i)
		}
	}
	if n := len(c.inSem); n != 0 {
		t.Fatalf("the closing window leaked %d inbound tokens", n)
	}
}

// TestRefundInboundSlotCannotBlock is the hang-detector pin behind the
// round-2 finding on #225: the re-check's token hand-back used to be a
// plain `<-c.inSem` — an unconditional receive on a buffered channel
// whose tokens are fungible. A concurrent release consuming the slot the
// re-check meant to hand back leaves that receive with nothing to take:
// it parks forever, ON THE READ PUMP, stalling dispatch and pong
// draining until the pinger tears a live channel down as "dead".
//
// Why the pin drives the extracted helper directly: the re-check branch
// is only reachable when the Conn closes between the pre-check and the
// claim select — a sub-microsecond window no outside driver can force
// deterministically (the pre-check short-circuits every already-closed
// call, and the whole function otherwise returns in microseconds). So
// the pin pins the two testable properties separately and deterministically:
//  1. the refund OPERATION cannot block on a drained channel — this is
//     where the old code hung (mutant-proven: reverting the helper body
//     to a bare `<-c.inSem` fails this pin on the bound below); and
//  2. TryAcquireInbound as a whole returns promptly on a conn that is
//     both closed and drained (regression fence against a future
//     re-inline of a blocking op).
//
// The wiring between them — the re-check calling the helper — is one
// visible line in the diff; everything reachable from outside is pinned.
func TestRefundInboundSlotCannotBlock(t *testing.T) {
	ws, _ := wsPair(t)
	opts := hardenOpts()
	opts.InflightCap = 1
	c := NewConn(ws, opts)

	// Occupy the single slot through the real acquire path …
	rel, ok := c.TryAcquireInbound()
	if !ok || rel == nil {
		t.Fatalf("fresh conn refused the first inbound slot (ok=%v)", ok)
	}
	// … then steal its element beyond accounting: physically zero in
	// inSem while the captured release still owes one back. This is the
	// pathological world a stray drainer can create. NB: rel is never
	// called below — on a drained channel its own receive would block,
	// which is exactly the hazard class this pin fences.
	select {
	case <-c.inSem:
	default:
		t.Fatalf("the acquire path left no element in inSem to steal")
	}

	close(c.closed)

	const hangBound = 10 * time.Second // a HANG bound, never a perf margin
	done := make(chan struct{})
	go func() { defer close(done); c.refundInboundSlot() }()
	select {
	case <-done:
	case <-time.After(hangBound):
		t.Fatalf("refundInboundSlot blocked on a drained inSem: a stolen " +
			"slot must never wedge the caller (the read pump with it)")
	}

	// Regression fence: the whole function stays prompt on a conn that
	// is both closed and drained, whatever branch the claim select picks.
	acq := make(chan struct{})
	go func() { defer close(acq); _, _ = c.TryAcquireInbound() }()
	select {
	case <-acq:
	case <-time.After(hangBound):
		t.Fatalf("TryAcquireInbound blocked on a closed+drained conn")
	}
}
