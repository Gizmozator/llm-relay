// Ticket #155: a restart must not orphan the usage rows. The old startup
// sweep (PurgeSynthetic on every Reload) hard-deleted every synthetic backend
// and its materialized model rows, and the catalog re-push re-INSERTed them
// with fresh autoincrement ids — so every usage_log.model_id pointing at a
// materialized row was orphaned on every restart, billed by Usage but
// invisible to every join-based fairness pass (#146's reconciliation identity
// stopped holding).
//
// The fix reconciles instead of purging: a restart keeps the rows, and the
// catalog frame upserts each model by (synthetic backend, name), keeping its
// id. These store-level tests pin the two halves of that claim:
//
//   1. the re-push matches the SURVIVING row and keeps its id (the upsert
//      question that decides whether the fix works at all), and
//   2. the prune still removes whatever the hub no longer advertises, so
//      skipping the purge never leaves a stale row servable.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

// TestRestartRepushKeepsMaterializedModelID (#155) is the fixture the ticket
// asks for, at the store layer: serve traffic through a materialized model,
// record the usage_log.model_id, run the restart path (NO purge — the rows
// survive — then the catalog re-push), and assert the usage row still
// resolves to a LIVE model with the SAME id. If the id changes, the fix does
// not work: the backend identity would have to be stabilised too.
func TestRestartRepushKeepsMaterializedModelID(t *testing.T) {
	d := migratedDB(t)
	// A spoke's materialized model rides the hub connection's synthetic
	// backend (hub://c<conn>) — the exact shape #155 reports.
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{
		Name: "hub/alice/model", UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
	}
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var modelID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	// The row is born gated (#124); accept so it serves, exactly like the
	// spoke admin accepting the hub's catalog.
	if _, err := store.AcceptFedModelPrice(d, modelID); err != nil {
		t.Fatal(err)
	}
	// Traffic through the materialized model records a usage row on it.
	uid := fedUser(t, d, "spender")
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: modelID, CostTotal: 1000})

	// --- the restart path (#155) ---
	// The process restarted. Reload no longer purges, so the synthetic
	// backend and the model row SURVIVE. The hub reconnects and re-pushes the
	// same catalog frame.
	b2, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if b2.ID != b.ID {
		t.Fatalf("synthetic backend id changed across the restart: %d → %d", b.ID, b2.ID)
	}
	if _, err := store.UpsertFedModelGated(d, b2.ID, in); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteFedModelsNotIn(d, b2.ID, []string{in.Name}); err != nil {
		t.Fatal(err)
	}

	// The model row kept its id …
	var modelID2 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID2); err != nil {
		t.Fatal(err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the restart: %d → %d — every usage_log row on it is orphaned (#155)",
			modelID, modelID2)
	}
	// … and the usage row still resolves to a live model through the fairness
	// ledger's INNER join (the pass #155 made blind).
	var resolves int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log u
		JOIN models m ON m.id = u.model_id
		JOIN backends bb ON bb.id = m.backend_id
		WHERE u.model_id = ?`, modelID).Scan(&resolves); err != nil {
		t.Fatal(err)
	}
	if resolves != 1 {
		t.Fatalf("usage row resolves to %d live models, want 1 — the row is orphaned (#155)", resolves)
	}
}

// TestRestartRepushStillPrunesUnadvertised (#155 hard constraint): skipping
// the restart purge must NOT leave a stale row servable. A model the hub
// stops advertising is removed by the per-backend prune (DeleteFedModelsNotIn)
// on the next frame — the same sweep the wholesale purge used to do.
func TestRestartRepushStillPrunesUnadvertised(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	kept := store.FedModelInput{
		Name: "hub/alice/kept", UpstreamModel: "up-kept",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
	}
	dropped := store.FedModelInput{
		Name: "hub/alice/dropped", UpstreamModel: "up-dropped",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
	}
	for _, in := range []store.FedModelInput{kept, dropped} {
		if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	// --- the restart path: no purge, the hub now advertises ONLY "kept" ---
	b2, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, b2.ID, kept); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteFedModelsNotIn(d, b2.ID, []string{kept.Name}); err != nil {
		t.Fatal(err)
	}
	// The unadvertised row is gone …
	if n := countModelsByName(t, d, dropped.Name); n != 0 {
		t.Fatalf("unadvertised model survived the prune: %d rows, want 0 (a stale row would stay servable)", n)
	}
	// … and the advertised one survived with its id.
	if n := countModelsByName(t, d, kept.Name); n != 1 {
		t.Fatalf("advertised model = %d rows, want 1", n)
	}
}

func countModelsByName(t *testing.T, d *sql.DB, name string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}