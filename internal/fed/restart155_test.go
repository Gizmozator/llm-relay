// Ticket #155: a relay restart must not orphan the usage rows. The old
// startup sweep (PurgeSynthetic on every Reload) hard-deleted every
// synthetic backend and its materialized model rows, and the catalog
// re-push re-INSERTed them with fresh autoincrement ids — so every
// usage_log.model_id pointing at a materialized row was orphaned on every
// restart. The fix reconciles instead of purging: a restart keeps the rows
// and the catalog frame upserts each model by (synthetic backend, name),
// keeping its id.
//
// This is the fed-level, mutation-proof proof: it runs the ACTUAL
// Manager.Reload first-startup path — a NEW Manager on a DB that already
// holds the synthetic rows the previous process materialized. Restore the
// startup purge and this test dies.
package fed_test

import (
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

func TestRestartKeepsMaterializedRows(t *testing.T) {
	// The ticket's exact shape: the hub shares a model, the spoke
	// materializes it on the hub://c<conn> backend, and the spoke books
	// usage against it.
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("open", "hub")

	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	pollLog(t, spoke, hub)("open materialized on spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='open' AND m.name LIKE '%/open' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: born gated — accept so it serves

	const materialized = `SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.alias='open' AND m.name LIKE '%/open' AND b.base_url LIKE 'hub://c%'`
	var modelID int64
	if err := spoke.db.QueryRow(materialized).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	// Book a usage row against the materialized model — the row #155
	// orphaned on every restart.
	if err := store.InsertUsage(spoke.db, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: spoke.uid,
		ModelID: modelID, Endpoint: "chat", CostTotal: 1000,
	}); err != nil {
		t.Fatal(err)
	}

	// --- the restart (#155) ---
	// The spoke process restarts: the old manager is gone and a NEW manager
	// loads the same DB. Its roleKnown is false, so Reload takes the
	// first-startup path — which must NOT purge the synthetic rows.
	spoke.mgr.Close()
	opts := quietOpts()
	restarted := fed.NewManager(spoke.db, &opts)
	t.Cleanup(restarted.Close)
	if err := restarted.Reload(); err != nil {
		t.Fatal(err)
	}

	// The materialized row survived with the SAME id …
	var modelID2 int64
	if err := spoke.db.QueryRow(materialized).Scan(&modelID2); err != nil {
		t.Fatalf("materialized model gone after the restart (%v) — the startup purge ran (#155)", err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the restart: %d → %d — usage rows orphaned (#155)",
			modelID, modelID2)
	}
	// … and the usage row still resolves through the fairness ledger's
	// INNER join (the pass #155 made blind).
	var resolves int
	if err := spoke.db.QueryRow(`SELECT COUNT(*) FROM usage_log u
		JOIN models m ON m.id=u.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE u.model_id=?`, modelID).Scan(&resolves); err != nil {
		t.Fatal(err)
	}
	if resolves != 1 {
		t.Fatalf("usage row resolves to %d live models, want 1 — orphaned (#155)", resolves)
	}
}
