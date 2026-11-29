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
	// bump is the proof the frame landed on this row.
	var spokeModel int64
	if err := spoke.db.QueryRow(`SELECT id FROM models WHERE name='alpha'`).Scan(&spokeModel); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(spoke.db, spokeModel,
		store.ModelPatch{Prices: [4]*int64{ptrI6452(1234)}}); err != nil {
		t.Fatalf("spoke price bump: %v", err)
	}
	spoke.mgr.CatalogChanged()
	poll(t, "re-push landed (price followed, alias held)", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE id=?
			AND price_in=1234 AND alias='fast' AND fed_wire_name='alpha'`, rowID) == 1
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
