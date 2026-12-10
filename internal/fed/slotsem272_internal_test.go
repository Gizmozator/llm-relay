// #272: the audit of every unconditional semaphore drain in the fed lane
// split the sites into two classes, and each class has its own law:
//
//   - HAND-BACK drains (the re-check's and the duplicate-id refund's
//     "<-c.sem": return the token we just took) may go NON-BLOCKING —
//     a skipped drain in an already-broken world loses at most one slot,
//     harmless; #225's refundInboundSlot is the template.
//   - RELEASE drains (the paired completions: done()'s "<-c.sem" and
//     TryAcquireInbound's "<-c.inSem") must stay EXACTLY ONCE per acquire.
//     Making them silently skip breaks pairing; but a bare blocking receive
//     answers an empty semaphore — reachable only when accounting is
//     ALREADY corrupted — by parking the completing goroutine forever. The
//     sanctioned response to that state is a loud, countable event, not a
//     hang and not a silent skip of a token that IS there.
//
// These pins fence both laws through the real code paths. The release pins
// are FAIL-FIRST on the pristine base: each drives a real completion whose
// slot was stolen beyond accounting (the #225 theft scenario — the
// pathological world a stray drainer can create) and demands a prompt
// return inside a HANG bound, plus the loud evidence the fix owes (a
// counted miss + a log marker). On the base the bare receive parks and
// the bound fires; that is the red. TestRefundOutboundSlotCannotBlock is
// the hand-back law's helper-level mirror of #225's pin. The pairing
// churn pin is green on base AND fix by design: it documents the
// invariant the fix must never break (exactly-once drains, capacity
// returned, once-guards intact, zero misses in a lawful run).
package fed

import (
	"log"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// slotDrainHangBound is a HANG bound, never a perf margin: a lawful
// completion returns in microseconds; anything past this is a park.
const slotDrainHangBound = 10 * time.Second

// TestOutboundReleaseNeverParksOnStolenSlot pins the release law for sem
// (OpenRequest's slot): a done() whose token was stolen below accounting
// must answer LOUDLY and return — never park forever. RED on the pristine
// base: done()'s bare "<-c.sem" receives on a physically empty channel and
// wedges; the hang bound below is the detector. Mutant-killed: making the
// release a silent skip (no log, no counter) dies on the loudness legs
// added with the fix; draining the WRONG channel dies on the churn pin's
// token accounting.
func TestOutboundReleaseNeverParksOnStolenSlot(t *testing.T) {
	ws, _ := wsPair(t)
	buf := &syncBuf{}
	opts := Options{Log: log.New(buf, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, InflightCap: 1}
	c := NewConn(ws, opts)
	defer c.Close(websocket.StatusNormalClosure, "test")

	// Claim the ONLY outbound slot through the real path …
	_, done, err := c.OpenRequest("stolen-out")
	if err != nil || done == nil {
		t.Fatalf("OpenRequest on a fresh conn: err=%v, want a live slot and a done func", err)
	}
	// … then steal its element beyond accounting: physically zero in sem
	// while the captured done still owes one back. This is the
	// pathological world a stray drainer can create (same scenario
	// TestRefundInboundSlotCannotBlock fences for inSem).
	select {
	case <-c.sem:
	default:
		t.Fatalf("OpenRequest left no element in sem to steal")
	}

	returned := make(chan struct{})
	go func() { defer close(returned); done() }()
	select {
	case <-returned:
	case <-time.After(slotDrainHangBound):
		t.Fatalf("done() blocked on a drained sem: a paired release must never park " +
			"forever — an empty semaphore is accounting corruption and must surface " +
			"loudly, not wedge the completing goroutine")
	}
	if n := c.slotMisses.Load(); n != 1 {
		t.Errorf("slotMisses=%d after a stolen-slot release, want exactly 1 counted miss", n)
	}
	if s := buf.String(); !strings.Contains(s, "outbound slot release found sem empty") {
		t.Errorf("the stolen-slot release was silent — no loud-miss marker in the log:\n%s", s)
	}
}

// TestInboundReleaseNeverParksOnStolenSlot is the same law for inSem
// (TryAcquireInbound's serving slot): the release closure a spawned
// serve/transit goroutine defers must answer a stolen slot loudly instead
// of parking its goroutine forever. RED on the pristine base (bare
// "<-c.inSem" inside the once-guarded closure wedges on the empty channel).
func TestInboundReleaseNeverParksOnStolenSlot(t *testing.T) {
	ws, _ := wsPair(t)
	buf := &syncBuf{}
	opts := Options{Log: log.New(buf, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, InflightCap: 1}
	c := NewConn(ws, opts)
	defer c.Close(websocket.StatusNormalClosure, "test")

	rel, ok := c.TryAcquireInbound()
	if !ok || rel == nil {
		t.Fatalf("TryAcquireInbound on a fresh conn: ok=%v, want a live slot and a release func", ok)
	}
	select {
	case <-c.inSem:
	default:
		t.Fatalf("TryAcquireInbound left no element in inSem to steal")
	}

	returned := make(chan struct{})
	go func() { defer close(returned); rel() }()
	select {
	case <-returned:
	case <-time.After(slotDrainHangBound):
		t.Fatalf("the inbound release closure blocked on a drained inSem: a paired " +
			"release must never park forever — serve goroutines would pile up until " +
			"the whole serving capacity wedges")
	}
	if n := c.slotMisses.Load(); n != 1 {
		t.Errorf("slotMisses=%d after a stolen-slot release, want exactly 1 counted miss", n)
	}
	if s := buf.String(); !strings.Contains(s, "inbound slot release found inSem empty") {
		t.Errorf("the stolen-slot release was silent — no loud-miss marker in the log:\n%s", s)
	}
}

// TestSlotReleasePairingSurvivesChurn is the pairing fence — GREEN on the
// pristine base AND on the fix by design. It pins what a release rewrite
// must never break: every acquire's slot comes back exactly once (capacity
// survives rounds of full-capacity churn), the once-guards make a
// double-release a no-op instead of a second drain, and the registries
// empty. A release that drains twice, skips a token that IS there, or
// loses the once-guard dies here (the second drain eats the next round's
// tokens and the capacity probe at the end refuses).
func TestSlotReleasePairingSurvivesChurn(t *testing.T) {
	ws, _ := wsPair(t)
	opts := hardenOpts()
	opts.InflightCap = 2
	c := NewConn(ws, opts)
	defer c.Close(websocket.StatusNormalClosure, "test")

	const rounds = 3
	for round := 0; round < rounds; round++ {
		// Outbound: claim the full cap, complete out of order, double-done.
		var dones []func()
		for _, id := range []string{"a", "b"} {
			_, done, err := c.OpenRequest(id)
			if err != nil {
				t.Fatalf("round %d: OpenRequest(%q): %v — an earlier round leaked capacity", round, id, err)
			}
			dones = append(dones, done)
		}
		if n := len(c.sem); n != 2 {
			t.Fatalf("round %d: sem holds %d tokens at full cap, want 2", round, n)
		}
		dones[1]()
		dones[0]()
		dones[0]() // once-guarded: the second call must drain NOTHING
		if n := len(c.sem); n != 0 {
			t.Fatalf("round %d: sem holds %d tokens after full completion, want 0", round, n)
		}

		// Inbound: the same churn through the real serving-slot path.
		r1, ok1 := c.TryAcquireInbound()
		r2, ok2 := c.TryAcquireInbound()
		if !ok1 || !ok2 || r1 == nil || r2 == nil {
			t.Fatalf("round %d: inbound cap refused at full occupancy — an earlier round leaked serving slots", round)
		}
		if n := len(c.inSem); n != 2 {
			t.Fatalf("round %d: inSem holds %d tokens at full cap, want 2", round, n)
		}
		r2()
		r1()
		r1() // once-guarded: the second call must drain NOTHING
		if n := len(c.inSem); n != 0 {
			t.Fatalf("round %d: inSem holds %d tokens after full release, want 0", round, n)
		}
	}

	// Capacity probe: after all the churn the conn must still hand out both
	// kinds of slot — a silent capacity leak shows up here as a refusal.
	if _, _, err := c.OpenRequest("probe"); err != nil {
		t.Fatalf("post-churn OpenRequest refused (%v): outbound capacity leaked", err)
	}
	if _, ok := c.TryAcquireInbound(); !ok {
		t.Fatalf("post-churn TryAcquireInbound refused: inbound capacity leaked")
	}

	// Zero misses: in a lawfully paired run every release finds its own
	// token — the counting argument the release helpers' doc states. A miss
	// here would mean the churn itself broke pairing somewhere.
	if n := c.slotMisses.Load(); n != 0 {
		t.Errorf("slotMisses=%d in a lawfully paired churn run: every release must find its own token", n)
	}
}

// TestRefundOutboundSlotCannotBlock is the hand-back law's helper-level
// pin (#272), the mirror of #225's TestRefundInboundSlotCannotBlock:
// OpenRequest's re-check and duplicate-id refund give a just-claimed slot
// back WITHOUT waiting. Like #225's, the re-check window (Conn closes
// between the pre-check and the claim) is sub-microsecond and not
// deterministically drivable from outside, so the pin pins the two
// testable properties of the extracted operation itself:
//  1. it returns promptly on a DRAINED sem — where the old bare receive
//     parked (mutant-proven: reverting the helper body to `<-c.sem` dies
//     on the bound below); and
//  2. it CONSUMES the element when one is there — a hand-back that skips
//     a token that IS present leaks capacity, the opposite failure.
//
// The wiring between them — both hand-back sites calling this helper
// instead of a plain receive — is visible lines in the diff; everything
// reachable from outside is pinned.
func TestRefundOutboundSlotCannotBlock(t *testing.T) {
	ws, _ := wsPair(t)
	opts := hardenOpts()
	opts.InflightCap = 1
	c := NewConn(ws, opts)
	// NB: no deferred c.Close — the pin closes c.closed itself below
	// (mirroring #225's helper pin); a second close would panic.

	// Place a real token through the real acquire path …
	if _, _, err := c.OpenRequest("handback"); err != nil {
		t.Fatalf("OpenRequest on a fresh conn: %v, want a live slot", err)
	}
	if n := len(c.sem); n != 1 {
		t.Fatalf("sem holds %d tokens after the claim, want 1", n)
	}
	// NB: the returned done func is deliberately NEVER called — the refund
	// below plays the part of handing this very slot back.

	// The hand-back must complete promptly WITH the token in place, and
	// must take it (neither park nor skip).
	hb := make(chan struct{})
	go func() { defer close(hb); c.refundOutboundSlot() }()
	select {
	case <-hb:
	case <-time.After(slotDrainHangBound):
		t.Fatalf("refundOutboundSlot blocked on a sem holding its own token")
	}
	if n := len(c.sem); n != 0 {
		t.Fatalf("sem holds %d tokens after the hand-back, want 0 — the refund skipped a token that was present (capacity leak)", n)
	}

	// The drained world: the element the refund meant to return was stolen
	// by a concurrent receiver — still prompt, never a park.
	close(c.closed)
	drained := make(chan struct{})
	go func() { defer close(drained); c.refundOutboundSlot() }()
	select {
	case <-drained:
	case <-time.After(slotDrainHangBound):
		t.Fatalf("refundOutboundSlot blocked on a drained sem: a stolen slot must never wedge the caller (with its request)")
	}

	// Regression fence: the whole function stays prompt on a conn that is
	// both closed and drained, whatever branch the claim select picks.
	acq := make(chan struct{})
	go func() { defer close(acq); _, _, _ = c.OpenRequest("fence") }()
	select {
	case <-acq:
	case <-time.After(slotDrainHangBound):
		t.Fatalf("OpenRequest blocked on a closed+drained conn")
	}
}
