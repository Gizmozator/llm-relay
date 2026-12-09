// #225: the hub-spoke receive path end-to-end. The peering path has
// carried an inbound cap since #46 M6 (TestPeerInboundInflightCap is its
// pin); the hub-spoke path — a spoke's Req frames landing on the hub's
// onReq — had NONE: a valid-token spoke pipelining requests faster than
// they are served spawns unbounded serve goroutines (each a DB owner
// lookup + engine call) against the hub's 4-conn pool. These pins run the
// real wire: the hub's channel is sized to ONE inbound slot, a slow local
// engine holds the served request open, and a burst of concurrent spoke
// chats must come back mostly busy — while a well-behaved peer sitting
// exactly at the sender-side politeness cap (MaxInflight concurrent
// requests, the most one channel can carry) never sees the cap at all.
package fed_test

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

// TestHubSpokeInboundCapBites: the hub's inbound cap is 1; six concurrent
// tunneled chats from one spoke must NOT all be served. Remove the
// acquire-before-spawn in onReq and every request is served (bad==0) — the
// uncapped dispatch, measured at the engine: the burst's hits track the
// goroutines the hub spawned.
func TestHubSpokeInboundCapBites(t *testing.T) {
	hub := newRelayOpts(t, "hub", func(o *fed.Options) { o.InflightCap = 1 })
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	slow := newEngine(t, "slowcap", 700*time.Millisecond)
	hub.shareLocalEngine("slowcap", slow)

	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "slowcap materialized on the spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='slowcap' AND b.base_url LIKE 'hub://%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: the borrowed row is born gated

	// Control: one well-fed request sails through — the path serves AT ALL
	// before the burst is measured, and a single request never meets the
	// cap (the slot is free).
	if resp, body := spoke.chat("slowcap", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-slowcap") {
		t.Fatalf("control chat = %d %s, want 200 from the hub's engine", resp.StatusCode, body)
	}
	baseHits := slow.hits.Load()

	const n = 6
	var wg sync.WaitGroup
	var ok, bad atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := spoke.chat("slowcap", "")
			if resp.StatusCode == 200 {
				ok.Add(1)
			} else {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() == 0 {
		t.Fatalf("all %d concurrent requests were served past the hub's inbound cap of 1 (ok=%d): the hub-spoke receive path is uncapped", n, ok.Load())
	}
	// The engine is the witness: under a cap of 1 at most the slot holder
	// (plus one margin for scheduling) may reach it during the burst. The
	// pre-fix tree runs all six through — the unbounded-spawn shape.
	if delta := slow.hits.Load() - baseHits; delta > 2 {
		t.Errorf("engine saw %d burst hits under an inbound cap of 1: dispatches ran past the cap", delta)
	}
}

// TestWellBehavedPeerStaysUnderCap: the burst above must not overcorrect.
// Sixteen concurrent requests is the most a WELL-BEHAVED spoke can pipeline
// on one channel — its own sender-side OpenRequest cap (MaxInflight) — and
// the receiver's cap sits at the same 16, so a legitimate peak load is
// served in full: nobody sees the busy answer.
func TestWellBehavedPeerStaysUnderCap(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	e := newEngine(t, "widecap", 100*time.Millisecond)
	hub.shareLocalEngine("wide", e)

	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "wide materialized on the spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='wide' AND b.base_url LIKE 'hub://%'`) == 1
	})
	spoke.acceptAllPrices(t)

	const n = fed.MaxInflight
	var wg sync.WaitGroup
	var ok, bad atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := spoke.chat("wide", "")
			if resp.StatusCode == 200 {
				ok.Add(1)
			} else {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() != 0 || ok.Load() != n {
		t.Fatalf("%d well-behaved concurrent requests (the sender's own cap): ok=%d bad=%d, want %d/0 — a well-behaved peer must never meet the inbound cap", n, ok.Load(), bad.Load(), n)
	}
}
