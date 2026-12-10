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
// return inside a HANG bound. On the base the bare receive parks and the
// bound fires; that is the red. The pairing churn pin is green on base AND
// fix by design: it documents the invariant the fix must never break
// (exactly-once drains, capacity returned, once-guards intact).
package fed

import (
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
	opts := hardenOpts()
	opts.InflightCap = 1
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
}

// TestInboundReleaseNeverParksOnStolenSlot is the same law for inSem
// (TryAcquireInbound's serving slot): the release closure a spawned
// serve/transit goroutine defers must answer a stolen slot loudly instead
// of parking its goroutine forever. RED on the pristine base (bare
// "<-c.inSem" inside the once-guarded closure wedges on the empty channel).
func TestInboundReleaseNeverParksOnStolenSlot(t *testing.T) {
	ws, _ := wsPair(t)
	opts := hardenOpts()
	opts.InflightCap = 1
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
}