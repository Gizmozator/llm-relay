// Internal (package fed) regression test for #234: setPeerLinkConn
// overwrote peerLinks[linkID] unconditionally and dropped the displaced
// *Conn WITHOUT Close. clearPeerLinkConn's identity check — correct in
// its own right (a replaced channel must not evict the fresh one) — makes
// the orphan unreachable: its own death path cannot deregister it, and
// KickPeerLink / closePeerLinksAndWait walk the registry, so neither can
// see it. A partner holding both sockets (reconnect race, buggy peer,
// adversarial) therefore leaks a websocket + read/write/pump goroutines
// per link replacement; only pong-timeout liveness bounded it, and a
// healthy partner defeats that bound.
//
// Shape is the #225/#236 done-channel bound idiom: two live channels
// published for ONE linkID (the reconnect race itself, each with its real
// servePeerChannel pump + death path), then the FIRST conn's Done() must
// fire within a HANG bound — never a perf margin: the post-fix Close
// drives Done within ~closeForceDelay (1 s), the bound gives it 10×.
// Pre-fix nothing closes the orphan (pinger is an hour out, the socket is
// healthy, no registry path can reach it): the bound fires — RED.
// Post-fix the retention fence proves the other half of the contract:
// the async Close AND the orphan's own death-path clear cannot evict the
// NEW entry — the registry keeps naming the replacement for the whole
// observation window.
//
// Mutation kills (probed, named per mutant): dropping the Close dies the
// Done bound; dropping the nil guard panics the FIRST publish (no prior
// entry); making clear unconditional dies the retention fence. Closing
// the displaced conn BEFORE the registry write can neither deadlock
// (Close takes no registry lock) nor evict the new entry (the orphan's
// clear is identity-guarded and serialized behind peerLinkMu) — that
// mutant SURVIVES this pin and is reported as-is.
package fed

import (
	"context"
	"io"
	"log"
	"testing"
	"time"
)

// replacedConnHangBound is a HANG bound, never a perf margin: the fix
// lands Done in ~closeForceDelay (1 s) for a served conn (and instantly
// for an unserved one); 10× is scheduling slack for a contended box.
const replacedConnHangBound = 10 * time.Second

func TestDisplacedPeerChannelIsClosedOnReplace(t *testing.T) {
	mgr := NewManager(scanDB(t), &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const linkID = int64(7)
	// Two channels published for one linkID, each driven by the real
	// servePeerChannel (pump + death path), in the production order:
	// publish (registry) first, then serve.
	wsA, _ := wsPair(t)
	a := NewConn(wsA, hardenOpts())
	mgr.setPeerLinkConn(linkID, a, "partner-a", "v1")
	go mgr.servePeerChannel(ctx, a, linkID)

	wsB, _ := wsPair(t)
	b := NewConn(wsB, hardenOpts())
	mgr.setPeerLinkConn(linkID, b, "partner-b", "v2")
	go mgr.servePeerChannel(ctx, b, linkID)

	// The pin: the displaced channel must DIE. Nothing else can kill it —
	// the pinger is an hour out, the socket is healthy, and the
	// registry's clear/kick/wait-for-empty paths cannot see it.
	select {
	case <-a.Done():
	case <-time.After(replacedConnHangBound):
		t.Fatal("displaced peering conn never closed: Done did not fire " +
			"within the hang bound — setPeerLinkConn orphaned it (leaked " +
			"websocket + pumps per link replacement)")
	}

	// The fence: the async Close and the orphan's own death path must
	// not touch the NEW entry. Poll the whole observation window — the
	// death path runs microseconds after Done, and a single check could
	// read before it lands (or, for the unconditional-clear mutant, only
	// after): the registry keeps naming b throughout.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := mgr.peerLinkConn(linkID); got != b {
			t.Fatalf("registry no longer names the replacement channel after " +
				"the displaced conn died: the orphan's teardown evicted the LIVE entry")
		}
		if !mgr.PeerLinkOnline(linkID) {
			t.Fatal("link reports offline while the replacement channel is live")
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
}
