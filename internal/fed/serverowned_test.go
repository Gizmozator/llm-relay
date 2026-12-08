// Server-owned backends end-to-end (ticket #47): the catalog frame carries
// the provider's server-owned claim (backend owner NULL), it lands on the
// materialized row, and the free rule bites at both ends — the spoke zeroes
// its local fairness charge for hub-owned rows, the hub skips the consume
// stamp on peer traffic for its own server-owned models — while a spoke's
// own server-owned models keep earning the peer-owner served credit (the
// #12 mechanism) when hub-side users consume them.
package fed_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// Wire round-trip: the flag survives encode/decode, and a frame from an old
// peer (no field) decodes as NOT server-owned — the compat seam.
func TestCatalogFrameServerOwnedWire(t *testing.T) {
	cat := &fed.Catalog{T: fed.TCatalog, Models: []fed.CatalogModel{
		{Name: "free", UpstreamModel: "f", ServerOwned: true},
		{Name: "paid", UpstreamModel: "p", ServerOwned: false},
	}}
	raw, err := fed.Encode(cat)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"server_owned":true`) {
		t.Fatalf("frame does not carry the flag: %s", raw)
	}
	back, err := fed.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	decoded := back.(*fed.Catalog)
	if !decoded.Models[0].ServerOwned || decoded.Models[1].ServerOwned {
		t.Errorf("round-trip lost the flag: %+v", decoded.Models)
	}
	// Old sender: no field at all → false (billed, today's behaviour).
	old, err := fed.Decode([]byte(`{"t":"catalog","models":[{"name":"x","upstream_model":"x"}],"groups":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if old.(*fed.Catalog).Models[0].ServerOwned {
		t.Error("a frame without the flag must decode as not server-owned")
	}
	// The store-side JSON tag matches the frame's (one wire name).
	b, _ := json.Marshal(store.CatalogShareableModel{Name: "x", ServerOwned: true})
	if !strings.Contains(string(b), `"server_owned":true`) {
		t.Errorf("store shareable model wire name drifted: %s", b)
	}
}

// shareOwned creates a backend OWNED by uid on the relay and shares its
// model with the federation (the counterpart to shareLocal's unowned —
// server-owned — backend).
func shareOwned(t *testing.T, r *relay, name, marker string, uid int64) *store.Model {
	t.Helper()
	e := newEngine(t, marker, 0)
	r.mu.Lock()
	r.engines[name] = e
	r.mu.Unlock()
	b, err := store.CreateBackendWithOwner(r.db, "owned-"+name, e.srv.URL, "", &uid)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(r.db, b.ID, name+"-up", name)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(r.db, m.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	r.mgr.CatalogChanged()
	return m
}

// The hub shares one server-owned model (unowned backend) and one
// user-owned model; both materialize on the spoke, and ONLY the
// server-owned row carries models.server_owned — the compat-critical
// persistence the spoke-side free rule reads.
func TestServerOwnedFlagMaterializesOnSpoke(t *testing.T) {
	hub, spoke, _ := federationUp(t)
	// federationUp shares "alpha" from an UNOWNED spoke backend; the hub
	// side needs its own two rows: one server-owned, one user-owned.
	hub.shareLocalEngine("hubfree", newEngine(t, "hubfree", 0))
	shareOwned(t, hub, "hubpaid", "hubpaid", hub.uid)
	poll(t, "hub paid model materialized on spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='hubpaid' AND b.base_url LIKE 'hub://%'`) >= 1
	})
	var freeFlag, paidFlag int
	if err := spoke.db.QueryRow(`SELECT m.server_owned FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.alias='hubfree' AND b.base_url LIKE 'hub://%'`).Scan(&freeFlag); err != nil {
		t.Fatalf("hubfree row not found on spoke: %v", err)
	}
	if err := spoke.db.QueryRow(`SELECT m.server_owned FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.alias='hubpaid' AND b.base_url LIKE 'hub://%'`).Scan(&paidFlag); err != nil {
		t.Fatalf("hubpaid row not found on spoke: %v", err)
	}
	if freeFlag != 1 {
		t.Errorf("hub server-owned model materialized with server_owned=%d, want 1", freeFlag)
	}
	if paidFlag != 0 {
		t.Errorf("hub user-owned model materialized with server_owned=%d, want 0", paidFlag)
	}
	// The spoke's own share (alpha, unowned backend) lands on the HUB with
	// the flag too (the hub persists it; billing of hub users is unchanged).
	poll(t, "spoke share materialized on hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='alpha'`) == 1
	})
	var spokeShareFlag int
	if err := hub.db.QueryRow(`SELECT m.server_owned FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE m.alias='alpha'`).Scan(&spokeShareFlag); err != nil {
		t.Fatal(err)
	}
	if spokeShareFlag != 1 {
		t.Errorf("spoke's server-owned share on the hub: server_owned=%d, want 1", spokeShareFlag)
	}
}

// The free rule end-to-end: a spoke user consuming the hub's server-owned
// model pays nothing on either side's ledger (usage row stands with its
// nominal cost), while the hub's user-owned model charges normally.
func TestServerOwnedFreeAcrossTheFamily(t *testing.T) {
	hub, spoke, peer := federationUp(t)
	free := hub.shareLocalEngine("hubfree", newEngine(t, "hubfree", 0))
	price := int64(1_000_000)
	if _, err := store.UpdateModel(hub.db, free.ID, nil, nil,
		[4]*int64{&price, nil, nil, nil}); err != nil {
		t.Fatal(err)
	}
	shareOwned(t, hub, "hubpaid", "hubpaid", hub.uid)
	poll(t, "hub models materialized on spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id
			WHERE m.alias IN ('hubfree','hubpaid') AND b.base_url LIKE 'hub://%'`) == 2
	})
	spoke.acceptAllPrices(t) // #124: born gated — accept so they serve

	// Spoke user spends on the hub's server-owned model: served, metered
	// locally as a plain row (nominal cost kept), but the spoke's fairness
	// ledger must not charge the user and the hub must not stamp consumed.
	resp, body := spoke.chat("hubfree", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-hubfree") {
		t.Fatalf("chat hubfree = %d %s", resp.StatusCode, body)
	}
	poll(t, "spoke usage row for the free model", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM usage_log
			WHERE model_requested='hubfree'`) == 1
	})
	var cost int64
	if err := spoke.db.QueryRow(`SELECT cost_total FROM usage_log
		WHERE model_requested='hubfree'`).Scan(&cost); err != nil {
		t.Fatal(err)
	}
	if cost == 0 {
		t.Error("free-model usage row lost its nominal cost: usage rows keep it as info (#47 lean)")
	}
	totals, err := store.FedUserTotals(context.Background(), spoke.db, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "", spoke.uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range totals {
		if e.Consumed.Prompt != 0 || e.Consumed.CostMicro != 0 {
			t.Errorf("spoke ledger charged %s for the free hub model: %+v", e.User, e.Consumed)
		}
	}
	// The hub metered the request too — as a PLAIN row: no consumed stamp
	// (the peer's owner pays nothing) and no credit accrues.
	poll(t, "hub usage row for the free model", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log
			WHERE model_requested='hubfree'`) == 1
	})
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log
		WHERE model_requested='hubfree' AND fed_direction != ''`); n != 0 {
		t.Errorf("hub stamped %d rows for its own server-owned model, want 0 (free within the family)", n)
	}

	// The hub's USER-OWNED model keeps today's billing on the spoke side.
	resp, body = spoke.chat("hubpaid", "")
	if resp.StatusCode != 200 {
		t.Fatalf("chat hubpaid = %d %s", resp.StatusCode, body)
	}
	poll(t, "spoke charges the paid hub model", func() bool {
		totals, err := store.FedUserTotals(context.Background(), spoke.db, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "", spoke.uid)
		if err != nil {
			return false
		}
		for _, e := range totals {
			if e.UserID == spoke.uid && e.Consumed.Prompt > 0 {
				return true
			}
		}
		return false
	})
	_ = peer
}

// The #12 mechanism extended to server-owned models: a spoke's unowned
// (server-owned) backend shared UP still credits the peer-owner account
// on the hub when a hub-side user consumes it — the behavior change the
// ticket calls out ("federation serving credits nobody" is over: crossing
// the spoke's boundary is metered normally and earns credit).
func TestServerOwnedSpokeEarnsServedCredit(t *testing.T) {
	hub, spoke, peer := federationUp(t) // alpha: spoke's UNOWNED backend
	_ = spoke
	resp, body := hub.chat("alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("hub chat alpha = %d %s", resp.StatusCode, body)
	}
	// The hub-side user is charged consumed...
	poll(t, "hub consumed row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log
			WHERE model_requested='alpha' AND fed_direction='consumed'`) == 1
	})
	// ...and the peer-owner account EARNS the mirrored served credit even
	// though the serving spoke backend has no fairness owner.
	poll(t, "peer-owner served credit for a server-owned spoke model", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log
			WHERE model_requested='alpha' AND fed_direction='served'
			AND user_id=? AND fed_peer_id=?`, hub.uid, peer.ID) == 1
	})
}
