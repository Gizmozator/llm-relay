// Ticket #228 — wire-supplied request-id hardening, pinned at every seam
// the OCR cluster named (v0.5.2 anchors, re-located on this tree):
//
//   - C.31 registry hijack: registerTransit (serve.go) overwrote its
//     registry entry UNCONDITIONALLY, so a wire frame re-using a LIVE
//     transit id displaced the in-flight entry — the impostor inherited
//     the victim's Cancel routing and the victim's cleanup deleted the
//     impostor. Fix direction: refuse re-registration of a live id,
//     mirroring OpenRequest's per-connection duplicate probe.
//   - C.49 log injection: routeInflight logged frame-supplied ids with
//     raw %s in its grace-arm drop lines (post-drift conn.go :749/:759/
//     :761) — a newline/ANSI-carrying id forges log lines. Fix direction:
//     %q per the file's own mismatch-log precedent (conn.go :526-527).
//   - decode boundary: charset+length limits on wire-supplied ids where
//     the read pump decodes them (Serve, after Peek), so a hostile id
//     never reaches the registries, the handlers or a log line raw.
//
// The pins compile against the PRE-FIX tree on purpose (fail-first): no
// post-fix symbol is referenced, and the length cap is hardcoded one byte
// past the intended 128 (the #281 lesson — a wrong-order-of-magnitude cap
// must die on the arm, not on a copied constant).
package fed

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// forgedID is the injection fixture from the ticket: a newline plus an
// ANSI erase sequence — exactly what a raw-%s log line would hand a
// forger to split one entry into two and paint the second. Deliberately
// generic: no real identity, host or secret may ride a test fixture.
const forgedID = "abc\n2026-12-09 FORGED LEVEL=ok\x1b[2K"

// mustEncodeFrame marshals a frame or fails the test at once (Encode
// refuses only malformed local frames; a failure here is a harness bug).
func mustEncodeFrame(t *testing.T, f Frame) []byte {
	t.Helper()
	data, err := Encode(f)
	if err != nil {
		t.Fatalf("Encode(%T): %v", f, err)
	}
	return data
}

// C.31: a second registration under a LIVE transit id must be refused and
// the live entry must survive byte-identical. Pre-fix the second call
// overwrote the registry slot (returned a fresh route, target 8), so both
// arms below are RED on the pristine tree — the displacement observed, the
// right reason. The lifecycle arm (re-register after unregister) passes
// in both worlds: id reuse once the stream is OVER is legitimate and must
// stay so.
func TestRegisterTransitRefusesLiveIDReRegistration(t *testing.T) {
	hub := NewHub(nil, Options{}, "hub", "v")
	m := &Manager{hub: hub, served: map[string]context.CancelFunc{},
		transit: map[string]*transitRoute{}}

	const id = "hijack228"
	first := m.registerTransit(id, 7)
	if first == nil {
		t.Fatal("first registration refused — harness bug (the id is honest)")
	}
	second := m.registerTransit(id, 8)
	if second != nil {
		t.Errorf("re-registration of a LIVE id was accepted (target %d) — "+
			"the live entry must survive, not be displaced", second.target)
	}
	if got := m.takeTransit(id); got != first {
		if got == nil {
			t.Fatal("the live transit entry vanished from the registry")
		}
		t.Errorf("live entry displaced: takeTransit answers target %d, "+
			"want the first registration's route (target 7)", got.target)
	}

	// Lifecycle guard: once the stream completes the id is free again.
	m.unregisterTransit(id)
	third := m.registerTransit(id, 8)
	if third == nil {
		t.Fatal("registration after completion refused — id reuse must stay legal")
	}
}

// C.31 defense in depth + the decode-boundary charset: registerTransit
// itself refuses ids that are not fit to enter a registry or a log line —
// control characters (the forged-ID fixture, a bare ANSI erase), spaces,
// quotes, non-ASCII (U+202E's terminal-spoofing class), the empty id, and
// anything past the intended 128-byte cap (hardcoded 129 below). Every
// malformed arm is RED pre-fix: the pristine registerTransit accepts and
// stores all of them. The honest arms pass in both worlds: the minted
// shape (32-byte lowercase hex), the fallback constant, the short seam
// ids existing pins use, the allowed punctuation, and the cap boundary
// itself (exactly 128 accepted).
func TestRegisterTransitRejectsMalformedIDs(t *testing.T) {
	m := &Manager{served: map[string]context.CancelFunc{},
		transit: map[string]*transitRoute{}}

	malformed := []struct{ name, id string }{
		{"newline-forged", forgedID},
		{"ansi-only", "\x1b[2K"},
		{"space", "with space"},
		{"quote", `bad"quote`},
		{"backslash", `bad\slash`},
		{"rtl-override", "\u202eid"},
		{"empty", ""},
		{"oversized", strings.Repeat("a", 129)}, // one past the intended cap
	}
	for _, c := range malformed {
		if got := m.registerTransit(c.id, 7); got != nil {
			t.Errorf("registerTransit(%s) accepted a malformed id (registered, target %d)", c.name, got.target)
		}
		if m.takeTransit(c.id) != nil {
			t.Errorf("registerTransit(%s) left a registry entry behind", c.name)
		}
	}

	honest := []struct{ name, id string }{
		{"minted-hex32", strings.Repeat("0123456789abcdef", 2)},
		{"fallback-constant", "deadbeefdeadbeefdeadbeefdeadbee0"},
		{"seam-short", "r1"},
		{"punctuation", "uuid-ish_1.2:3~4"},
		{"cap-exact", strings.Repeat("a", 128)}, // the cap boundary itself
	}
	for _, c := range honest {
		if m.registerTransit(c.id, 7) == nil {
			t.Errorf("registerTransit(%s) refused an honest id", c.name)
		}
		m.unregisterTransit(c.id)
	}
}

// C.49, consumer-gone arm (post-drift conn.go :749): routeInflight logs the
// frame-supplied id with raw %s, so the forged fixture SPLITS the drop line
// — pre-fix the captured log carries a real newline and a real ANSI erase
// (RED: the raw-form assertion fires and the escaped-form assertion is
// absent). Post-fix every occurrence is %q-quoted: the raw control bytes
// are gone from the log and the escaped spelling is present.
//
// The arm's stimulus is fully deterministic: the delivery parks on the
// FULL channel, and release (done()) signals abandonment by closing
// route.gone — a parked delivery already holds its route pointer, so the
// gone-close is the arm's ENTIRE stimulus (the registry delete rides
// alongside it in production but cannot reach the parked call). Closing
// route.gone from the test — whenever the goroutine reaches its select —
// makes both interleavings land on the gone case: the channel is full and
// nothing else is armed, so no wall clock is involved.
func TestRouteInflightQuotesWireIDOnConsumerGoneArm(t *testing.T) {
	ws, _ := wsPair(t)
	var logs syncBuf
	conn := NewConn(ws, Options{Log: log.New(&logs, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer conn.Close(websocket.StatusNormalClosure, "done")

	if _, _, err := conn.OpenRequest(forgedID); err != nil {
		t.Fatal(err)
	}
	conn.mu.Lock()
	route := conn.inflight[forgedID]
	conn.mu.Unlock()
	for i := 0; i < cap(route.ch); i++ {
		route.ch <- &Ping{T: TPing}
	}

	data := mustEncodeFrame(t, &ResBody{T: TResBody, ID: forgedID, Data: []byte("hi")})
	parked := make(chan bool, 1)
	go func() {
		parked <- conn.routeInflight(forgedID, "res_body", data)
	}()
	close(route.gone) // the consumer abandons the stream

	select {
	case ok := <-parked:
		if !ok {
			t.Fatal("routeInflight lost the registration before the delivery unwound")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("routeInflight never unwound off the closed gone channel")
	}

	out := logs.String()
	if !strings.Contains(out, "consumer gone") {
		t.Fatalf("the gone arm never fired — harness bug (log: %q)", out)
	}
	if strings.Contains(out, forgedID) {
		t.Error("the logged id carries RAW control bytes — a newline in the id forged a second log line")
	}
	if !strings.Contains(out, `\n2026-12-09 FORGED LEVEL=ok`) {
		t.Errorf("the logged id is not the %%q-quoted form (log: %q)", out)
	}
	if conn.Closed() {
		t.Error("the shared channel died over a droppable frame")
	}
}

// C.49, stall arm (post-drift conn.go :761): same injection class on the
// grace-expiry line. The ONLY time dependency in the file: PongTimeout is
// 100ms and the call parks synchronously, but the verdict is structural —
// with the channel full and neither c.closed nor route.gone armed, grace
// is the single ready select case whatever the wall clock does, so the arm
// fired is deterministic; the budget only bounds how long the test waits.
func TestRouteInflightQuotesWireIDOnStallArm(t *testing.T) {
	ws, _ := wsPair(t)
	var logs syncBuf
	conn := NewConn(ws, Options{Log: log.New(&logs, "", 0),
		PingInterval: time.Hour, PongTimeout: 100 * time.Millisecond})
	defer conn.Close(websocket.StatusNormalClosure, "done")

	_, _, err := conn.OpenRequest(forgedID) // never released: the consumer stalls
	if err != nil {
		t.Fatal(err)
	}
	conn.mu.Lock()
	route := conn.inflight[forgedID]
	conn.mu.Unlock()
	for i := 0; i < cap(route.ch); i++ {
		route.ch <- &Ping{T: TPing}
	}

	data := mustEncodeFrame(t, &ResBody{T: TResBody, ID: forgedID, Data: []byte("hi")})
	if ok := conn.routeInflight(forgedID, "res_body", data); !ok {
		t.Fatal("routeInflight lost the registration it was handed")
	}

	out := logs.String()
	if !strings.Contains(out, "drained nothing") {
		t.Fatalf("the stall arm never fired — harness bug (log: %q)", out)
	}
	if strings.Contains(out, forgedID) {
		t.Error("the logged id carries RAW control bytes — the stall line can forge log entries too")
	}
	if !strings.Contains(out, `\n2026-12-09 FORGED LEVEL=ok`) {
		t.Errorf("the logged id is not the %%q-quoted form (log: %q)", out)
	}
	if !conn.Closed() {
		t.Error("the stalled consumer must tear the channel down (the arm's documented contract)")
	}
}

// Decode-boundary pin, end to end through the real read pump: a cancel
// frame whose id carries the forged newline/ANSI fixture, and one carrying
// an oversized id, must be refused AT THE BOUNDARY — per-frame drop with a
// %-quoted notice — while the channel stays healthy and everything behind
// the hostile frames still flows (the honest res_body is delivered on its
// open request's channel, the ping is answered). Pre-fix there is NO
// boundary at all: the frames decode, find no handler, and vanish in
// silence — the drop-notice assertion is RED on the pristine tree, the
// right reason (the unsanitized id entered the pipeline unrefused).
func TestServeDropsHostileRequestIDsAtBoundary(t *testing.T) {
	ws, client := wsPair(t)
	var logs syncBuf
	conn := NewConn(ws, Options{Log: log.New(&logs, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer conn.Close(websocket.StatusNormalClosure, "done")

	ctrlCh, ctrlDone, err := conn.OpenRequest("ctrl228")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlDone()

	sctx, scancel := context.WithCancel(context.Background())
	defer scancel()
	go conn.Serve(sctx)

	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	for _, f := range []Frame{
		&Cancel{T: TCancel, ID: forgedID},
		&Cancel{T: TCancel, ID: strings.Repeat("a", 129)},
		&ResBody{T: TResBody, ID: "ctrl228", Data: []byte("ok")},
		&Ping{T: TPing},
	} {
		if err := client.Write(wctx, websocket.MessageText, mustEncodeFrame(t, f)); err != nil {
			t.Fatal(err)
		}
	}

	// The pong is the synchronization point: one pump processes frames in
	// order, so its arrival proves every frame above was already handled
	// (and every drop notice already logged).
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rcancel()
	pong := false
	for i := 0; i < 10 && !pong; i++ {
		_, data, err := client.Read(rctx)
		if err != nil {
			t.Fatalf("read pump died before answering the ping: %v", err)
		}
		var head struct {
			T string `json:"t"`
		}
		if err := json.Unmarshal(data, &head); err != nil {
			t.Fatalf("non-JSON frame from the pump: %v", err)
		}
		pong = head.T == TPong
	}
	if !pong {
		t.Fatal("the ping was never answered within 10 frames")
	}

	// The honest request rode through the boundary untouched.
	select {
	case f := <-ctrlCh:
		rb, ok := f.(*ResBody)
		if !ok || rb.ID != "ctrl228" {
			t.Errorf("the honest res_body was mangled at the boundary: %v", f)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the honest res_body never arrived — the boundary gate over-rejected")
	}

	out := logs.String()
	if n := strings.Count(out, "invalid request id"); n < 2 {
		t.Errorf("the hostile ids were not refused at the decode boundary (drop notices: %d, log: %q)", n, out)
	}
	if strings.Contains(out, forgedID) {
		t.Error("the drop notice carries RAW control bytes — the boundary log must quote the refused id")
	}
	if conn.Closed() {
		t.Error("the channel died over droppable frames — per-frame drop, never channel death")
	}
}
