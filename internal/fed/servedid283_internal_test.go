// Ticket #283 — the served registry's live-id duplicate refusal, pinned at
// the registration path a peer actually drives (v0.5.2/#228-review anchors,
// re-located on this tree @ 902d48d4):
//
//   - registerServed (serve.go:1274-1283, ticket-era anchor exact) assigned
//     m.served[id] = cancel UNCONDITIONALLY. A second Req re-using a LIVE
//     served id displaced the in-flight entry: a later Cancel frame fired
//     the IMPOSTOR's cancel (onCancel → takeServed, serve.go:1210-1217)
//     while the victim's upstream generation kept running, and whichever
//     twin completed first deleted the shared slot, stranding the other's
//     cancel — the serve-side twin of the C.31 transit hijack #228 fixed.
//   - The #228 decode boundary (conn.go:543, validWireRequestID) already
//     kills the hostile-SHAPE half; what is missing here is ONLY the
//     live-id refusal. The charset is deliberately NOT re-gated inside
//     registerServed (ticket boundary: "do NOT expand").
//   - Empty-id disposition (the ticket's sub-case): the boundary validates
//     only NON-empty ids (its id != "" guard exists for id-less frames
//     like pings), so an id-less Req DOES reach registerServed with "".
//     The "" key is pinned to the same live-id law: first registration
//     owns it while live, every later one is refused (TestRegisterServed-
//     EmptyIDFollowsLiveIDLaw).
//
// The pins compile against the PRE-FIX tree on purpose (fail-first): no
// post-fix symbol is referenced, and every registerServed call IGNORES its
// return value (`_ = m.registerServed(...)`) so the file builds against
// both the pre-fix bool and the post-fix error signature. Go func values
// are not comparable, so the ticket's "incumbent survives, assert pointer
// identity" intent is asserted three ways instead: BEHAVIORALLY (invoking
// the registry's owner fires only the incumbent's effect), STRUCTURALLY
// (one slot, never two), and ARITHMETICALLY (the shutdown WaitGroup owes
// no Done for a refused registration).
//
// Kill expectations (mutation table in the ticket report): dropping the
// dup-probe kills pins 1/2/3/4/6 by name; narrowing the probe's lock scope
// kills pin 3 under -race (unlocked map read) and via its WaitGroup-debt
// oracle whenever the window fires; collapsing the shutdown notice or
// rewording the generic refusal kills pin 6's legs. The nanosecond
// split-lock window itself kills nothing deterministic — disclosed per the
// #228 precedent.
package fed

import (
	"context"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/proxy"
)

// served283Manager is the bare two-registry fixture every other fed pin
// uses: no DB, no hub — the registries and their locks are the subject.
func served283Manager() *Manager {
	return &Manager{opts: Options{Log: log.New(io.Discard, "", 0)},
		served:  map[string]context.CancelFunc{},
		transit: map[string]*transitRoute{}}
}

// raceSameID283 launches k goroutines registering the SAME id with distinct
// self-flagging cancels and joins them all — zero sleeps: the verdicts are
// the joined state, whatever the schedule. It then invokes whatever the
// registry currently holds and reports which racers' flags fired. Each
// goroutine writes only its own flag slot, and the reads below ride after
// the join (happens-before), so the flags need no atomics.
func raceSameID283(m *Manager, id string, k int) (fired []bool, hadOwner bool) {
	fired = make([]bool, k)
	var wg sync.WaitGroup
	wg.Add(k)
	for i := 0; i < k; i++ {
		i := i
		go func() {
			defer wg.Done()
			_ = m.registerServed(id, func() { fired[i] = true })
		}()
	}
	wg.Wait()
	if owner := m.takeServed(id); owner != nil {
		hadOwner = true
		owner()
	}
	return fired, hadOwner
}

// countTrue283 counts the flags a race fired.
func countTrue283(fired []bool) int {
	n := 0
	for _, f := range fired {
		if f {
			n++
		}
	}
	return n
}

// servedWGCounterIsZero283 performs ONE extra Done on the served
// WaitGroup: sync.WaitGroup PANICS on a negative counter, so the recover
// reports whether the counter was already zero — i.e. whether every Add
// ever made has been matched by a Done. A refused duplicate Adds NOTHING,
// so after the sole registrant exits legitimately the counter MUST read
// zero; a non-zero counter means a registration that should have been
// refused slipped an Add in (probe removed) or more than one racer got in
// (lock-scope regression). The panic is the house-documented
// "sync: negative WaitGroup counter" behavior, used here strictly as a
// counter oracle inside a test.
func servedWGCounterIsZero283(m *Manager) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
		}
	}()
	m.servedWg.Done()
	return false
}

// 1) The core law: a second registration under a LIVE served id is
// refused and the incumbent SURVIVES — invoking the registry's owner fires
// the incumbent's cancel and never the impostor's. Pre-fix the second call
// overwrote the slot, so both displacement arms are RED on the pristine
// tree: the hijack observed, the right reason. The lifecycle arm (re-
// register after unregister) passes in both worlds: id reuse once the
// stream is OVER is legitimate and must stay so — exactly #228's twin.
func TestRegisterServedRefusesLiveIDReRegistration(t *testing.T) {
	m := served283Manager()

	const id = "reuse283"
	var incumbentFired, impostorFired bool
	_ = m.registerServed(id, func() { incumbentFired = true })
	_ = m.registerServed(id, func() { impostorFired = true })

	owner := m.takeServed(id)
	if owner == nil {
		t.Fatal("the live served entry vanished from the registry")
	}
	owner() // funcs are not comparable in Go: ownership is asserted by effect
	if !incumbentFired {
		t.Error("the incumbent's cancel is unreachable — the live entry was displaced")
	}
	if impostorFired {
		t.Error("live entry displaced: a Cancel would fire the IMPOSTOR's cancel " +
			"while the incumbent's upstream generation keeps running")
	}
	m.mu.Lock()
	n := len(m.served)
	m.mu.Unlock()
	if n != 1 {
		t.Errorf("registry holds %d entries for one id, want exactly 1", n)
	}

	// Lifecycle guard (green in both worlds): once the stream completes the
	// id is free again.
	m.unregisterServed(id)
	if m.takeServed(id) != nil {
		t.Fatal("unregister left the entry behind")
	}
	var thirdFired bool
	_ = m.registerServed(id, func() { thirdFired = true })
	owner = m.takeServed(id)
	if owner == nil {
		t.Fatal("registration after completion refused — id reuse must stay legal")
	}
	owner()
	if !thirdFired {
		t.Error("the re-registered entry does not fire its own cancel")
	}
}

// 2) The reviewer-quantified harm, driven through the REAL cancel-routing
// entry: onCancel is what the read pump dispatches a peer's Cancel frame
// to (attachChannel, serve.go:66). With a disputed id in the registry, the
// cancel must fire the INCUMBENT and never the impostor. Pre-fix the slot
// holds the impostor, so the hijack arms are RED on the pristine tree.
func TestServedDuplicateCancelRoutesToIncumbent(t *testing.T) {
	m := served283Manager()

	const id = "hijack283"
	var incumbentFired, impostorFired bool
	_ = m.registerServed(id, func() { incumbentFired = true })
	_ = m.registerServed(id, func() { impostorFired = true })

	m.onCancel(&Cancel{T: TCancel, ID: id})

	if !incumbentFired {
		t.Error("the Cancel for a disputed id did not reach the incumbent — " +
			"the victim's upstream keeps generating into a cancelled request")
	}
	if impostorFired {
		t.Error("the Cancel fired the IMPOSTOR's cancel — cancel-routing hijack, " +
			"the harm #283 names")
	}

	// Guard (green in both worlds): an unknown id is a silent no-op — no
	// panic, nobody's cancel fires, the registries stay as they were.
	m.onCancel(&Cancel{T: TCancel, ID: "absent283"})
	if m.takeServed(id) == nil {
		t.Error("the unknown-id Cancel disturbed the registry")
	}
}

// 3) Concurrency: k racers on one live id resolve to the SINGLE incumbent —
// and the WaitGroup accounting proves the refusals Added nothing.
//
// Phase 1 seeds the incumbent first, so the displacement is deterministic
// (the join precedes the ownership read: pre-fix the last racer's insert
// always beats the seed, post-fix no racer can insert at all).
//
// Phase 2 is a free-for-all on a cold registry, repeated over fresh
// managers: its final MAP state converges in both worlds (one slot always
// holds one owner), so its verdicts are the ACCOUNTING oracle (exactly one
// Add per race post-fix; k Adds pre-fix) and the race detector auditing
// the probe's lock scope — an unlocked map read detonates under -race the
// moment one racer's read overlaps another's locked write. The
// nanosecond split-lock window (probe under lock #1, insert under lock
// #2) kills nothing deterministic when the window never fires — the rounds
// shrink its odds, and the residual is disclosed per the #228 precedent.
func TestRegisterServedConcurrentReuseSingleWinner(t *testing.T) {
	// Phase 1 — seeded incumbent survival.
	m := served283Manager()
	const id = "race283"
	var seedFired bool
	_ = m.registerServed(id, func() { seedFired = true })

	fired, hadOwner := raceSameID283(m, id, 7)
	if !hadOwner {
		t.Fatal("the raced id holds no owner — harness bug")
	}
	if !seedFired {
		t.Error("the seeded incumbent was displaced by the race — a later Cancel cannot find it")
	}
	if live := countTrue283(fired); live != 0 {
		t.Errorf("%d racer(s) became the routable owner — concurrent reuse must resolve "+
			"to the single incumbent, never to the last writer", live)
	}

	// Accounting: the seed entered alone and every racer was refused, so the
	// seed's legitimate exit must exhaust the counter — a refused duplicate
	// that Added would leave debt the Close-drain never sees repaid.
	m.unregisterServed(id)
	if !servedWGCounterIsZero283(m) {
		t.Error("the served WaitGroup still owes Dones after the sole registrant exited — " +
			"a refused duplicate Added, breaking the Close-drain balance")
	}

	// Phase 2 — free-for-all rounds, one fresh manager each.
	const freeID = "free283"
	for round := 0; round < 4; round++ {
		m2 := served283Manager()
		fired2, hadOwner2 := raceSameID283(m2, freeID, 6)
		if !hadOwner2 {
			t.Fatalf("round %d: the raced id holds no owner — harness bug", round)
		}
		if n := countTrue283(fired2); n != 1 {
			t.Errorf("round %d: %d racer cancels are routable, want exactly 1", round, n)
		}
		m2.unregisterServed(freeID)
		if !servedWGCounterIsZero283(m2) {
			t.Errorf("round %d: WaitGroup debt after the single winner exited — "+
				"more than one registration got in (lock-scope regression)", round)
		}
	}
}

// 4) The ticket's empty-id sub-case, settled with evidence. The decode
// boundary skips validation for empty ids (its id != "" guard exists for
// id-less frames), so "" DOES reach registerServed — and pre-fix two
// concurrent empty-id Reqs collided on the shared "" slot exactly like any
// other key. Post-fix the "" slot obeys the same live-id law: first
// registration owns it while live, every later one is refused. The
// symmetric upgrade (refusing "" outright, as registerTransit's
// validWireRequestID does) is OUT of this ticket's stated scope and lands
// nowhere here; note also that an id-less request's answer can never route
// back to its requester (routeInflight skips empty ids) — a pre-existing
// protocol reality this ticket leaves untouched.
func TestRegisterServedEmptyIDFollowsLiveIDLaw(t *testing.T) {
	m := served283Manager()

	const id = "" // the empty id IS the slot under test
	var firstFired, secondFired bool
	_ = m.registerServed(id, func() { firstFired = true })
	_ = m.registerServed(id, func() { secondFired = true })

	owner := m.takeServed(id)
	if owner == nil {
		t.Fatal("the empty-id entry vanished from the registry")
	}
	owner()
	if !firstFired {
		t.Error("the first empty-id registration was displaced — the live-id law " +
			"must cover the \"\" slot too")
	}
	if secondFired {
		t.Error("the second empty-id registration became routable — concurrent " +
			"empty-id Reqs collide on the \"\" slot")
	}

	// Concurrent echo: k racers on the "" slot resolve to exactly one winner
	// with balanced accounting (same oracles as pin 3).
	m2 := served283Manager()
	fired, hadOwner := raceSameID283(m2, "", 6)
	if !hadOwner {
		t.Fatal("the raced empty-id slot holds no owner — harness bug")
	}
	if n := countTrue283(fired); n != 1 {
		t.Errorf("%d racer cancels are routable on the empty-id slot, want exactly 1", n)
	}
	m2.unregisterServed("")
	if !servedWGCounterIsZero283(m2) {
		t.Error("the served WaitGroup still owes Dones after the sole empty-id registrant exited")
	}
}

// 5) Refactor guard (green in both worlds — pre-fix returns false, post-fix
// the shutdown sentinel): once Close has begun, a registration is refused
// and NOTHING is stored — the caller must not start work nobody will wait
// for, and adding to the WaitGroup during Close's Wait would be misuse.
func TestRegisterServedRefusesAfterShutdownBegins(t *testing.T) {
	m := served283Manager()

	m.mu.Lock()
	m.servedShutdown = true // Close's exact move (manager.go), taken under the lock
	m.mu.Unlock()

	_ = m.registerServed("idle283", func() {})
	if m.takeServed("idle283") != nil {
		t.Error("a registration arrived after shutdown began — new work nobody will wait for")
	}
	m.mu.Lock()
	n := len(m.served)
	m.mu.Unlock()
	if n != 0 {
		t.Errorf("the registry holds %d entries after a shutdown refusal, want 0", n)
	}
}

// readResEnd283 reads frames until a ResEnd for id arrives (intermediate
// Res/ResBody frames are skipped — the served stream is chunked), within a
// per-read bound; ok=false means the bound elapsed first. The bound only
// caps an eventually-converging wait (the #268 law): in the fixed world the
// incumbent finishes in milliseconds once its Cancel fires.
func readResEnd283(client *websocket.Conn, id string) (re *ResEnd, ok bool) {
	for i := 0; i < 20; i++ {
		f, got := nextFrame(client, 5*time.Second)
		if !got {
			return nil, false
		}
		if end, isEnd := f.(*ResEnd); isEnd && end.ID == id {
			return end, true
		}
	}
	return nil, false
}

// 6) The entry point a peer actually drives: two Reqs sharing ONE live id,
// driven through the real read pump's wiring (attachChannel) and runServed
// on a real channel. The twin must be answered with the ONE generic
// refusal string (#228's law — the refused id rides back only in the
// correlation field the protocol requires), the incumbent must survive
// (a real Cancel frame on the pump finishes IT), the impostor's handler
// must never run, and the shutdown refusal must keep its honest notice
// (refactor guard: the bool→error signature change must not blur the two
// refusal reasons on the wire).
func TestRunServedRefusesLiveIDTwinAndKeepsIncumbent(t *testing.T) {
	buf := &syncBuf{}
	ws, client := wsPair(t)
	c := NewConn(ws, hardenOpts())
	defer c.Close(websocket.StatusNormalClosure, "done")
	sctx, scancel := context.WithCancel(context.Background())
	defer scancel()

	var incumbentHits, impostorHits atomic.Int64
	entered := make(chan struct{}, 1)
	endCh := make(chan struct{})
	t.Cleanup(func() { close(endCh) }) // release a blocked incumbent even on an early verdict

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("twin") == "impostor" {
			impostorHits.Add(1)
			return // 204, no body: the classifier keys off the FRAME, not the payload
		}
		incumbentHits.Add(1)
		select {
		case entered <- struct{}{}: // registration precedes ServeHTTP: entry proves the slot is held
		default:
		}
		select {
		case <-r.Context().Done():
		case <-endCh:
		}
	})
	m := &Manager{opts: Options{Log: log.New(buf, "", 0)},
		served:  map[string]context.CancelFunc{},
		transit: map[string]*transitRoute{}}
	m.AttachServe(handler)
	m.attachChannel(c, nil, 0) // production wiring: the pump's TCancel dispatch reaches m.onCancel
	go c.Serve(sctx)

	const id = "twin283"
	go m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: id, Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the incumbent never reached its handler — harness bug")
	}

	// The twin: a second Req re-using the LIVE id.
	go m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: id, Method: "POST",
		Path: "/v1/chat/completions", Query: "twin=impostor", Body: []byte(`{"model":"m"}`)})

	f1, ok := nextFrame(client, 5*time.Second)
	if !ok {
		t.Fatal("no frame came back for the twin")
	}
	re, isEnd := f1.(*ResEnd)
	refused := isEnd && re.ID == id && re.Error == "invalid or duplicate request id"
	if !refused {
		t.Errorf("the live-id twin was NOT answered with the generic refusal — got %T %+v; "+
			"pre-fix shape: the impostor is SERVED over the incumbent instead", f1, f1)
	} else {
		// Incumbent survival, end to end: a real Cancel frame on the pump
		// must finish the INCUMBENT (the slot still routes to it), and its
		// answer must follow.
		wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := client.Write(wctx, websocket.MessageText,
			mustEncodeFrame(t, &Cancel{T: TCancel, ID: id})); err != nil {
			wcancel()
			t.Fatalf("cancel write: %v", err)
		}
		wcancel()
		end, ok := readResEnd283(client, id)
		if !ok {
			t.Error("the incumbent never finished after its Cancel — the slot does not route to it anymore")
		} else if end.Error != "" {
			t.Errorf("the incumbent ended with %q, want a clean completion", end.Error)
		}
	}

	if n := impostorHits.Load(); n != 0 {
		t.Errorf("the impostor's handler ran %d time(s) — the duplicate reached the "+
			"pipeline instead of being refused", n)
	}
	if n := incumbentHits.Load(); n != 1 {
		t.Errorf("incumbent handler entries = %d, want exactly 1", n)
	}

	// Refactor guard (runs only once the twin contract holds, so the frame
	// queue is quiescent): the shutdown refusal keeps the honest notice it
	// has always carried — green in both worlds.
	if refused {
		m.mu.Lock()
		m.servedShutdown = true
		m.mu.Unlock()
		m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: "closing283", Method: "POST",
			Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
		f2, ok := nextFrame(client, 5*time.Second)
		if !ok {
			t.Fatal("no frame came back for the shutdown probe")
		}
		se, isEnd := f2.(*ResEnd)
		if !isEnd || se.ID != "closing283" || se.Error != "federation serving shutting down" {
			t.Errorf("shutdown probe: got %T %+v, want ResEnd{closing283, \"federation serving shutting down\"}", f2, f2)
		}
	}
}
