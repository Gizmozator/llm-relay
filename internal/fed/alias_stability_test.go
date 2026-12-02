// Admin alias across a live federation (ticket #52): the hub materializes a
// spoke-shared row, the admin claims that row's alias for a local nickname,
// and the next catalog push must neither wipe the alias nor break serving —
// forwarding rides fed_wire_name now, not the alias. End-to-end on the
// two-relay harness: materialize → alias → provider-side re-push → serve by
// BOTH the canonical name and the alias. The re-push bumps the spoke's price
// so the poll proves the frame actually landed (an unlanded re-push would
// otherwise leave the alias trivially "stable").
package fed_test

import (
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func TestAdminAliasSurvivesRepushAndStillServes(t *testing.T) {
	hub, spoke, peer := federationUp(t)

	// The row lands namespaced with the frame's plain name as its alias —
	// and #52 records the same value as the wire name.
	poll(t, "alpha materialized on hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='alpha' AND m.fed_wire_name='alpha' AND b.base_url=?`,
			store.PeerBackendURL(peer.ID)) == 1
	})
	var rowID int64
	var canonical string
	if err := hub.db.QueryRow(`SELECT m.id, m.name FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.alias='alpha' AND b.base_url=?`, store.PeerBackendURL(peer.ID)).
		Scan(&rowID, &canonical); err != nil {
		t.Fatal(err)
	}

	// The admin claims the alias locally (the admin API runs the same store
	// write; the fed harness has no admin JWT, so the store call is the
	// honest stand-in).
	if _, err := store.UpdateModelPatch(hub.db, rowID, store.ModelPatch{Alias: ptrStr52("fast")}); err != nil {
		t.Fatalf("admin alias: %v", err)
	}

	// Provider-side re-push: the spoke bumps its price and re-pushes its
	// catalog. The frame still carries plain name "alpha". The admin alias
	// must survive; the wire name must stay "alpha" (forwarding). The price
	// bump is the proof the frame landed on this row — and since #59 a
	// price change parks pending instead of applying, so the proof is the
	// pending state, and the row is accepted to restore serving before the
	// chat checks below.
	var spokeModel int64
	if err := spoke.db.QueryRow(`SELECT id FROM models WHERE name='alpha'`).Scan(&spokeModel); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(spoke.db, spokeModel,
		store.ModelPatch{Prices: [4]*int64{ptrI6452(1234)}}); err != nil {
		t.Fatalf("spoke price bump: %v", err)
	}
	spoke.mgr.CatalogChanged()
	poll(t, "re-push landed (price parked pending, alias held)", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_pending=1 AND pending_price_in=1234 AND alias='fast' AND fed_wire_name='alpha'`,
			rowID) == 1
	})
	if _, err := store.AcceptFedModelPrice(hub.db, rowID); err != nil {
		t.Fatalf("accept price change: %v", err)
	}
	poll(t, "accepted price applied", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_in=1234 AND price_pending=0`, rowID) == 1
	})

	// Serving: the canonical global name still rides the wire name…
	if resp, body := hub.chat(canonical, ""); resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("chat by canonical = %d %s", resp.StatusCode, body)
	}
	// …and so does the admin alias: resolution finds the row, forwarding
	// ignores the alias and sends "alpha" to the spoke.
	if resp, body := hub.chat("fast", ""); resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("chat by admin alias = %d %s", resp.StatusCode, body)
	}
}

func ptrStr52(s string) *string { return &s }
func ptrI6452(v int64) *int64   { return &v }

// Relay-path GlobalName stamp after an admin alias claim (#52 review
// blocker): the hub stamps relayed entries by looking the frame's plain
// name up in the wire-name map. If that map follows the re-claimed alias
// instead of fed_wire_name, relayed entries lose their stamp and every
// receiving spoke rebuilds the name locally — which can never produce the
// hub's uniquify -2 suffix, so the spoke's row diverges from the hub's
// canonical and routing breaks. Three relays: A and B (same owner) both
// share "llama", B is uniquified to ranta/alice/llama-2; the admin then
// claims B's row's alias; spoke C connects AFTER the claim and must still
// materialize both rows under the hub's exact strings — the -2 can only
// come from a stamped frame.
func TestAdminAliasKeepsRelayGlobalNameStamp(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "ranta"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	hash, _ := auth.HashPassword("x")
	alice, err := store.CreateUser(hub.db, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	pa, tokA := hub.enrollAs("spoke-a", alice.ID)
	_, tokB := hub.enrollAs("spoke-b", alice.ID)
	hub.serveConnect()

	spokeA := newRelay(t, "spoke-a")
	spokeA.shareLocal("llama", "spoke-a-llama")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	poll(t, "A under the plain global name", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama'`) == 1
	})

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("llama", "spoke-b-llama")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B uniquified to -2", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models
			WHERE name='ranta/alice/llama-2' AND alias='llama'`) == 1
	})
	hub.acceptAllPrices(t) // #124: both hub rows born gated — accept so they route

	// The admin claims B's alias locally — the map lookup key for B's
	// frames is the wire name "llama", which must now come from
	// fed_wire_name, not the alias.
	var bRow int64
	if err := hub.db.QueryRow(`SELECT id FROM models WHERE name='ranta/alice/llama-2'`).Scan(&bRow); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(hub.db, bRow, store.ModelPatch{Alias: ptrStr52("fast")}); err != nil {
		t.Fatalf("admin alias: %v", err)
	}

	// C connects AFTER the claim: every relayed frame it ever receives
	// must carry the stamp read from the wire-name column.
	pc, tokC := hub.enroll("spoke-c")
	spokeC := newRelay(t, "spoke-c")
	spokeC.becomeSpoke(hub, tokC)
	poll(t, "C online", func() bool { return hub.mgr.Online(pc.ID) })
	poll(t, "C materializes both global names verbatim", func() bool {
		return countRows(spokeC.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama'`) == 1 &&
			countRows(spokeC.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama-2'`) == 1
	})
	spokeC.acceptAllPrices(t) // #124: born gated on C too
	// The suffixed name routes end-to-end: C → hub → B, the hub rewriting
	// the last hop to B's wire name — never the admin nickname.
	if resp, body := spokeC.chat("ranta/alice/llama-2", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-b-llama") {
		t.Fatalf("C chat on the suffixed name = %d %s", resp.StatusCode, body)
	}
	// And the hub-side admin alias serves the same row.
	if resp, body := hub.chat("fast", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-b-llama") {
		t.Fatalf("hub chat by admin alias = %d %s", resp.StatusCode, body)
	}
}
