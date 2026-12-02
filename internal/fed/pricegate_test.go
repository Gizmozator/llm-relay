// Price-acceptance gate over a live federation (#59, #124): a spoke re-pushes
// its catalog with a raised price and the hub must NOT apply it silently —
// the row parks pending, stops serving (the existing disabled-model 404, no
// new error shape), contributes nothing to any ledger, and resumes only
// when the hub admin accepts. The provider restoring the stored price clears
// the gate by itself. #124 adds the BIRTH gate: the first materialization is
// born gated too (federationUp accepts it to reach the serving baseline; the
// birth audit line proves it). End-to-end on the two-relay harness: real
// catalog frames, real proxy serving, real audit rows.
package fed_test

import (
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestPriceGateEndToEnd(t *testing.T) {
	hub, spoke, peer := federationUp(t)

	// Locate the materialized row (born gated per #124 — federationUp
	// accepted it, so it serves).
	var rowID int64
	var canonical string
	poll(t, "alpha materialized", func() bool {
		return hub.db.QueryRow(`SELECT m.id, m.name FROM models m
			JOIN backends b ON b.id=m.backend_id WHERE m.alias='alpha' AND b.base_url=?`,
			store.PeerBackendURL(peer.ID)).Scan(&rowID, &canonical) == nil
	})
	if resp, body := hub.chat(canonical, ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("baseline chat = %d %s", resp.StatusCode, body)
	}

	// The provider gouges: price_in 0 → 100× on the spoke, catalog re-pushed.
	var spokeModel int64
	if err := spoke.db.QueryRow(`SELECT id FROM models WHERE name='alpha'`).Scan(&spokeModel); err != nil {
		t.Fatal(err)
	}
	gouge := int64(100000)
	if _, err := store.UpdateModelPatch(spoke.db, spokeModel,
		store.ModelPatch{Prices: [4]*int64{&gouge}}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()

	// The frame lands GATED: stored price untouched, proposal pending.
	poll(t, "price change parked pending on the hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_pending=1 AND price_in=0 AND pending_price_in=100000`, rowID) == 1
	})
	// The audit trail names both price events: the #124 birth line (first
	// materialization) and this change line — same action, different detail
	// shape ("in:old->new…" only on a change).
	if n := countRows(hub.db, `SELECT COUNT(*) FROM audit_log
		WHERE action='model.price_pending' AND actor='system' AND target=?
		AND detail LIKE 'in:%'`, canonical); n != 1 {
		t.Fatalf("change audit rows = %d, want 1", n)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM audit_log
		WHERE action='model.price_pending' AND actor='system' AND target=?
		AND detail LIKE 'first materialization%'`, canonical); n != 1 {
		t.Fatalf("birth audit rows = %d, want 1", n)
	}

	// Serving while pending: the existing disabled-model 404, and nothing
	// new recorded — a gated row contributes nothing to any ledger (the
	// served/consumed folds read usage_log; no special-casing needed). The
	// baseline chat above left its consumed + served-mirror pair; the gate
	// must add zero rows on top of that.
	before := countRowsEventually(t, hub.db, 2, `SELECT COUNT(*) FROM usage_log WHERE model_id=?`, rowID)
	if resp, body := hub.chat(canonical, ""); resp.StatusCode != 404 {
		t.Fatalf("gated chat = %d %s, want 404", resp.StatusCode, body)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_id=?`, rowID); n != before {
		t.Fatalf("gated model usage rows grew from %d to %d, want no ledger growth", before, n)
	}

	// The admin accepts (the drawer's Accept is this store call behind the
	// API): prices apply, serving resumes.
	pc, err := store.AcceptFedModelPrice(hub.db, rowID)
	if err != nil {
		t.Fatal(err)
	}
	if pc.Old != [4]int64{0, 0, 0, 0} || pc.New != [4]int64{100000, 0, 0, 0} {
		t.Fatalf("proposal = %+v", pc)
	}
	poll(t, "accepted price serving again", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_in=100000 AND price_pending=0`, rowID) == 1
	})
	if resp, body := hub.chat(canonical, ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("post-accept chat = %d %s", resp.StatusCode, body)
	}

	// A second gouge, this time walked back BEFORE the admin acts: the
	// provider re-pushes the now-stored price and the CHANGE gate clears by
	// itself (the provider walk-back clear — distinct from a birth gate,
	// which only Accept clears).
	if _, err := store.UpdateModelPatch(spoke.db, spokeModel,
		store.ModelPatch{Prices: [4]*int64{ptrI6452(555)}}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	poll(t, "second price change parked", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_pending=1 AND pending_price_in=555`, rowID) == 1
	})
	if _, err := store.UpdateModelPatch(spoke.db, spokeModel,
		store.ModelPatch{Prices: [4]*int64{ptrI6452(100000)}}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	poll(t, "compliant re-push auto-cleared the gate", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_in=100000 AND price_pending=0`, rowID) == 1
	})
	if n := countRows(hub.db, `SELECT COUNT(*) FROM audit_log
		WHERE action='model.price_cleared' AND target=?`, canonical); n != 1 {
		t.Fatalf("clear audit rows = %d, want 1", n)
	}
	if resp, body := hub.chat(canonical, ""); resp.StatusCode != 200 {
		t.Fatalf("post-clear chat = %d %s", resp.StatusCode, body)
	}
}

// TestPriceGateServingGateIsTheDisabledPath: the gated row answers the
// EXISTING disabled-model 404 shape ("model %q not found") — no new error
// shape for clients to learn (proxy wiring of the store gate).
//
// The spoke's channel is QUIESCED before gating: its live push loop can
// land a compliant catalog frame (debounce/retry arms from the connect
// handshake) right after the direct gate write, and a compliant re-push
// auto-clears the gate — correct product behavior, and exactly the race
// that made this test flake under CI load (the gate lifted between the
// write and the chat). Manager.Close stops every later push; the frames
// already on the wire land before the hub sees the channel die (one TCP
// stream, ordered), so waiting for the channel-down side effect proves the
// spoke is fully silent. That side effect is the peer backend going
// disabled (rows kept) — which would 404 serving on its own and make the
// test vacuous — so the backend is re-enabled after gating: with row and
// backend both enabled, price_pending is the ONLY reason serving can be
// refused. (If the gate predicate ever breaks, the chat then tries to
// forward over the dead channel and answers 5xx, not 404 — the test
// still dies.)
func TestPriceGateServingGateIsTheDisabledPath(t *testing.T) {
	hub, spoke, peer := federationUp(t)
	var rowID int64
	var canonical string
	if err := hub.db.QueryRow(`SELECT m.id, m.name FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE m.alias='alpha' AND b.base_url=?`,
		store.PeerBackendURL(peer.ID)).Scan(&rowID, &canonical); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.Close()
	poll(t, "hub saw the channel down (peer backend disabled)", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM backends
			WHERE base_url=? AND enabled=0`, store.PeerBackendURL(peer.ID)) == 1
	})
	// Gate it directly (store-level trigger; the frame path is covered by
	// the e2e above), then lift the channel-down disable.
	if err := store.UpsertFedModel(hub.db, peerBackendID(t, hub, peer.ID), store.FedModelInput{
		Name: canonical, UpstreamModel: "alpha-up", Alias: "alpha", PriceIn: 555,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerBackendEnabled(hub.db, peer.ID, true); err != nil {
		t.Fatal(err)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE m.id=?
		AND m.enabled=1 AND b.enabled=1 AND m.price_pending=1`, rowID); n != 1 {
		t.Fatal("gate did not land on an enabled row over an enabled backend")
	}
	resp, body := hub.chat(canonical, "")
	if resp.StatusCode != 404 {
		t.Fatalf("gated chat = %d %s, want 404 (the disabled-model path)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "not found") {
		t.Fatalf("gated chat body = %s, want the existing not-found shape", body)
	}
}

func peerBackendID(t *testing.T, hub *relay, peerID int64) int64 {
	t.Helper()
	var id int64
	if err := hub.db.QueryRow(`SELECT id FROM backends WHERE base_url=?`,
		store.PeerBackendURL(peerID)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
