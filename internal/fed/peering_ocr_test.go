// ocr-review round tests for ticket #46 (medium findings). Each test is the
// mutation guard named in the review: remove the fix and the test dies.
//
//	M1 — a dialer whose link row is gone/disabled ends its own backoff loop
//	     (no orphan redial after a delete whose reconcile failed).
//	M2 — ProbePeerEndpoint refuses a host-less URL before dialing (an empty
//	     host would resolve to LOOPBACK and dial this box's own port).
//	M6 — RELAY_PEER_MAX_INFLIGHT bounds the INBOUND (served) direction too:
//	     a loud partner cannot spawn unbounded serve goroutines here.
package fed_test

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// M1: B dials A, but A has no matching link, so every proof is refused and
// B's dialer backoff-loops forever (the orphan shape). Deleting B's row out
// from under the running dialer must end the loop on the next attempt — the
// pre-dial existence check cancels the dialer instead of redialing a purged
// link. Remove the existence check and the dialer redials forever: the
// "dialer stopping" line never appears and this test times out.
func TestPeerDialerStopsWhenLinkGone(t *testing.T) {
	a := newRelay(t, "relay-a")
	a.becomeNamedHub("relay-a")
	a.servePeerConnect() // A listens but mints NO link for B
	b := newRelayOpts(t, "relay-b", func(o *fed.Options) { o.PeerDialClient = a.client })
	b.becomeNamedHub("relay-b")
	linkB, _ := b.linkPeer("to-a", a.srv.URL, "never-minted-on-a", store.PeerDirDialer)

	// Let the dialer establish its redial rhythm (proof matches nothing).
	waitUntil(t, "B dialer redialing", func() bool {
		return strings.Contains(b.logs.String(), "redial")
	})

	// Delete the row out from under the running dialer (what the delete
	// endpoint does before its reconcile). The next dialOnce must notice.
	if _, err := b.db.Exec(`DELETE FROM peering_links WHERE id=?`, linkB.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "B dialer to stop on a gone link", func() bool {
		return strings.Contains(b.logs.String(), "dialer stopping")
	})

	// And it stays stopped: no NEW redial lines after the terminal one.
	redials := func() int { return strings.Count(b.logs.String(), "redial") }
	before := redials()
	time.Sleep(600 * time.Millisecond) // several backoff periods (BackoffMax=200ms)
	if after := redials(); after != before {
		t.Fatalf("dialer kept redialing a deleted link: %d → %d redial lines", before, after)
	}
}

// M2: a host-less partner_url must be refused BEFORE the probe dials. Go
// resolves an empty host to loopback, so pre-fix "https://:8443" made the
// save-probe dial this box's own port instead of failing.
func TestProbePeerEndpointRefusesHostless(t *testing.T) {
	for _, bad := range []string{"https://:8443", "https://", "https:///x"} {
		err := fed.ProbePeerEndpoint(bad)
		if err == nil || !strings.Contains(err.Error(), "hostname") {
			t.Errorf("ProbePeerEndpoint(%q) = %v, want a hostname refusal (no loopback dial)", bad, err)
		}
	}
}

// L4: a listener link whose partner token was never swapped in (peer_token="")
// must refuse with a distinct, diagnosable reason rather than present under
// sha256hex("") (a public key anyone can compute). B holds A's mint so its
// proof matches A's link; A then sees its own peer_token is empty and refuses.
func TestPeerListenerRefusesEmptyPartnerToken(t *testing.T) {
	a := newRelay(t, "relay-a")
	a.becomeNamedHub("relay-a")
	a.servePeerConnect()
	// A mints its token but never receives B's: the legal bootstrap state.
	_, tokA := a.linkPeer("to-b", "https://relay-b.example", "", store.PeerDirListener)
	b := newRelayOpts(t, "relay-b", func(o *fed.Options) { o.PeerDialClient = a.client })
	b.becomeNamedHub("relay-b")
	// B holds A's token, so its proof matches A's link's own_hash.
	b.linkPeer("to-a", a.srv.URL, tokA, store.PeerDirDialer)
	// B's dialer logs the close reason A sends.
	waitUntil(t, "A to refuse the un-swapped link", func() bool {
		return strings.Contains(b.logs.String(), "partner token not swapped in on this side")
	})
}

// M6: the per-link in-flight cap must bite in the SERVED direction too. A
// (listener) serves B's requests; A's PeerInflight=1 lets one request be
// served at a time, so a concurrent flood from B gets busy answers rather
// than unbounded serve goroutines + upstream calls on A. Remove the
// TryAcquireInbound gate in onPeerReq and every request is served (bad==0).
func TestPeerInboundInflightCap(t *testing.T) {
	a := newRelayOpts(t, "relay-a", func(o *fed.Options) { o.PeerInflight = 1 })
	a.becomeNamedHub("relay-a")
	a.servePeerConnect()
	b := newRelayOpts(t, "relay-b", func(o *fed.Options) { o.PeerDialClient = a.client })
	b.becomeNamedHub("relay-b")
	linkA, tokA := a.linkPeer("to-b", b.srv.URL, "", store.PeerDirListener)
	linkB, tokB := b.linkPeer("to-a", a.srv.URL, tokA, store.PeerDirDialer)
	a.setPeerToken(linkA.ID, tokB)
	waitUntil(t, "both sides connected", func() bool {
		return a.mgr.PeerLinkOnline(linkA.ID) && b.mgr.PeerLinkOnline(linkB.ID)
	})

	// A shares a SLOW model so the served requests overlap on A's single slot.
	slow := newEngine(t, "slow-alpha", 600*time.Millisecond)
	alpha := a.shareLocalEngine("alpha", slow)
	a.shareToLink(linkA.ID, alpha.ID)
	waitMaterialized(t, b, "relay-a/alpha")

	const n = 4
	var wg sync.WaitGroup
	var ok, bad atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := b.chat("relay-a/alpha", "")
			if resp.StatusCode == 200 {
				ok.Add(1)
			} else {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() == 0 {
		t.Fatalf("all %d concurrent requests served past an inbound cap of 1 (ok=%d): the cap never bit", n, ok.Load())
	}
}
