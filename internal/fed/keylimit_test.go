// Tier 3b per-federation buckets (ticket #34): tunneled traffic carries the
// synthetic key 0 on both sides, so the tier keys on the federation identity
// the RECEIVER derived from the authenticated channel — per peer on a hub
// (p:<peerID>), per hub-connection on a spoke (c:<connID>) — instead of one
// shared k:0 bucket. One loud tenant must drain only its own allowance.
package fed_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
)

// wireTier3b wires a relay's Handler.KeyLimit to a fresh small bucket store
// — the same wiring main.go does, at test scale (burst credits, 1 token/s
// refill: the test's milliseconds of traffic never refill anything, so the
// drain order is deterministic).
func wireTier3b(r *relay, burst float64) *ratelimit.Store {
	st := ratelimit.NewStore(ratelimit.Rate{Rate: 1, Burst: burst}, ratelimit.StoreMax)
	r.ph.KeyLimit = func(bucket string) (time.Duration, bool) {
		ok, wait := st.Allow(bucket, time.Now())
		return wait, ok
	}
	return st
}

// isTier3bDenial checks the 429 is exactly the tier-3b answer (body byte-
// identical to the local path's — Retry-After is asserted at the proxy level
// in keylimit_test.go; the proxy deliberately forwards only Content-Type
// from upstream responses, so it does not survive the extra hop).
func isTier3bDenial(status int, body []byte) bool {
	return status == http.StatusTooManyRequests &&
		strings.Contains(string(body), "rate limit exceeded for this key")
}

// Hub side: two peers of the SAME owner (hub.enroll owns both by the hub's
// user — which is the point: the decision is per-peer, not per-owner-user)
// consume the hub's shared model. Peer A blasting drains its own bucket;
// peer B's within-rate traffic is untouched. With the pre-#34 shared k:0
// bucket, A's flood 429s B's request.
func TestHubPerPeerRateBuckets(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peerA, tokA := hub.enroll("spoke-a")
	peerB, tokB := hub.enroll("spoke-b")
	hub.serveConnect()
	hub.shareLocal("open", "hub")

	spokeA := newRelay(t, "spoke-a")
	spokeA.becomeSpoke(hub, tokA)
	spokeB := newRelay(t, "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "peer A online", func() bool { return hub.mgr.Online(peerA.ID) })
	poll(t, "peer B online", func() bool { return hub.mgr.Online(peerB.ID) })
	pollLog(t, spokeA, hub)("A materialized the hub model", func() bool {
		return countRows(spokeA.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='open' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	pollLog(t, spokeB, hub)("B materialized the hub model", func() bool {
		return countRows(spokeB.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='open' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	spokeA.acceptAllPrices(t) // #124: born gated — accept so both peers can spend
	spokeB.acceptAllPrices(t)

	st := wireTier3b(hub, 3)

	// A spends its whole burst: three pass, the fourth is the tier's 429.
	for i := 0; i < 3; i++ {
		if resp, body := spokeA.chat("open", ""); resp.StatusCode != 200 {
			t.Fatalf("blast %d = %d %s, want 200", i+1, resp.StatusCode, body)
		}
	}
	resp, body := spokeA.chat("open", "")
	if !isTier3bDenial(resp.StatusCode, body) {
		t.Fatalf("A's 4th request = %d %s, want the tier-3b 429", resp.StatusCode, body)
	}

	// B — same owner, different peer — is untouched by A's flood.
	if resp, body := spokeB.chat("open", ""); resp.StatusCode != 200 {
		t.Fatalf("polite peer B = %d %s, want 200 (independent bucket)", resp.StatusCode, body)
	}

	// The bucket belongs to the CONNECTION, not to anything the request
	// carries: a drained peer cannot dodge it with a fresh session id (the
	// only client-influenced value that survives the tunnel here). No
	// request content feeds the bucket key — only receiver-derived
	// identity.
	if resp, body := spokeA.chat("open", "fresh-session"); !isTier3bDenial(resp.StatusCode, body) {
		t.Fatalf("A retry with a new session = %d %s, want the same bucket's 429", resp.StatusCode, body)
	}

	// One bucket per peer, nothing else: the bucket count is bounded by the
	// peer count (well under StoreMax), same TTL/LRU sweep as every tier.
	if n := st.Len(); n != 2 {
		t.Errorf("hub holds %d tier-3b buckets, want 2 (one per peer)", n)
	}
}

// Spoke side: one spoke dials TWO hubs (the #24 multi-hub shape). Hub 1
// blasting the spoke's shared model drains only its own connection's
// bucket; hub 2's within-rate traffic still gets served. With the pre-#34
// shared k:0 bucket, hub 1's flood 429s hub 2.
func TestSpokePerConnectionRateBuckets(t *testing.T) {
	hub1 := newRelay(t, "hub1")
	if err := store.PutFederationSettings(hub1.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	hub1.mgr.Reload()
	p1, tok1 := hub1.enroll("spoke-a")
	hub1.serveConnect()

	hub2 := newRelay(t, "hub2")
	if err := store.PutFederationSettings(hub2.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "beta"}); err != nil {
		t.Fatal(err)
	}
	hub2.mgr.Reload()
	p2, tok2 := hub2.enroll("spoke-a")
	hub2.serveConnect()

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("mine", "spoke-mine")
	spoke.becomeSpoke(hub1, tok1) // legacy triple → primary connection
	if _, err := store.CreateHubConnection(spoke.db, "second", hub2.srv.URL, tok2, hub2.pin, true); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.Reload()
	poll(t, "hub1 sees the spoke", func() bool { return hub1.mgr.Online(p1.ID) })
	poll(t, "hub2 sees the spoke", func() bool { return hub2.mgr.Online(p2.ID) })
	pollLog(t, hub1, spoke)("hub1 materializes the spoke row", func() bool {
		return countRows(hub1.db, `SELECT COUNT(*) FROM models WHERE name='alpha/hub1/mine'`) == 1
	})
	pollLog(t, hub2, spoke)("hub2 materializes the spoke row", func() bool {
		return countRows(hub2.db, `SELECT COUNT(*) FROM models WHERE name='beta/hub2/mine'`) == 1
	})
	hub1.acceptAllPrices(t) // #124: born gated — accept so both hubs can spend
	hub2.acceptAllPrices(t)

	st := wireTier3b(spoke, 3)

	// Hub 1 spends its connection's whole burst through its own tunnel.
	for i := 0; i < 3; i++ {
		if resp, body := hub1.chat("alpha/hub1/mine", ""); resp.StatusCode != 200 {
			t.Fatalf("hub1 blast %d = %d %s, want 200", i+1, resp.StatusCode, body)
		}
	}
	resp, body := hub1.chat("alpha/hub1/mine", "")
	if !isTier3bDenial(resp.StatusCode, body) {
		t.Fatalf("hub1's 4th request = %d %s, want the tier-3b 429", resp.StatusCode, body)
	}

	// Hub 2 rides its own connection — its own bucket — and is served.
	if resp, body := hub2.chat("beta/hub2/mine", ""); resp.StatusCode != 200 {
		t.Fatalf("polite hub2 = %d %s, want 200 (independent bucket)", resp.StatusCode, body)
	}

	// Same guard as the hub side: the bucket is the connection's, not the
	// request's — a fresh session id does not buy hub1 new credits.
	if resp, body := hub1.chat("alpha/hub1/mine", "fresh-session"); !isTier3bDenial(resp.StatusCode, body) {
		t.Fatalf("hub1 retry with a new session = %d %s, want the same bucket's 429", resp.StatusCode, body)
	}

	// One bucket per hub connection (bounded by the hub_connections rows).
	if n := st.Len(); n != 2 {
		t.Errorf("spoke holds %d tier-3b buckets, want 2 (one per connection)", n)
	}
}
