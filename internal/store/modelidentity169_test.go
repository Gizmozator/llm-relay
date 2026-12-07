// Ticket #169: stable model identity. A UUID v4 is minted at the ORIGIN —
// the box that owns the model row — at creation/sync (AddModels,
// CreateModel) or carried in by a materialization frame, cached on
// models.model_uid, recorded in the durable model_identity table, and
// stamped onto every usage row written against the model.
//
// These tests pin the mint side of the design (test plan item 1) and the
// per-origin rule (item 4): two boxes syncing the SAME upstream model mint
// DIFFERENT UUIDs — the UUID identifies the origin model, not the logical
// model. The re-attribution pin (item 5, the one that matters most) lives
// in identity169_test.go with the read-path tests.
package store_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"

	"llm-relay/internal/store"
)

// assertIdentity169 checks the full mint shape for one row: the column
// cache and the durable table agree, and the UUID is a real v4.
func assertIdentity169(t *testing.T, d *sql.DB, modelID int64, wantUID string) {
	t.Helper()
	if wantUID == "" {
		t.Fatalf("model %d has no identity — every created row is born with one (#169)", modelID)
	}
	if _, err := uuid.Parse(wantUID); err != nil {
		t.Fatalf("model %d identity %q is not a UUID: %v", modelID, wantUID, err)
	}
	u, err := uuid.Parse(wantUID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Version() != 4 {
		t.Errorf("model %d identity %q is version %d, want 4", modelID, wantUID, u.Version())
	}
	var colUID string
	if err := d.QueryRow(`SELECT COALESCE(model_uid,'') FROM models WHERE id=?`, modelID).Scan(&colUID); err != nil {
		t.Fatal(err)
	}
	if colUID != wantUID {
		t.Errorf("models.model_uid = %q, want the minted %q (the hot-path cache)", colUID, wantUID)
	}
	var tableID int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, wantUID).Scan(&tableID); err != nil {
		t.Fatalf("model_identity has no row for %q: %v (the durable truth)", wantUID, err)
	}
	if tableID != modelID {
		t.Errorf("model_identity.model_id = %d, want %d", tableID, modelID)
	}
}

// TestModelIdentityMintedAtCreation: CreateModel (the manual door) mints a
// UUID v4, caches it on the row and records it in the durable table.
func TestModelIdentityMintedAtCreation(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "origin-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "llama-up", "llama")
	if err != nil {
		t.Fatal(err)
	}
	assertIdentity169(t, d, m.ID, m.ModelUID)
}

// TestAddModelsMintsPerOriginIdentity: the discovery sync mints one UUID
// per new row, and two backends syncing the SAME upstream model mint
// DIFFERENT UUIDs — per-origin, not per-logical (owner decision 4). This
// is what disambiguates #168's name collision: "same model re-advertised
// by the same origin" keeps one UUID; "two peers both advertising a model
// called gamma" are genuinely different origin rows.
func TestAddModelsMintsPerOriginIdentity(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "origin-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "origin-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, _, err := store.AddModels(d, b1.ID, []string{"same-upstream-id"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m2, _, err := store.AddModels(d, b2.ID, []string{"same-upstream-id"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1) != 1 || len(m2) != 1 {
		t.Fatalf("AddModels returned %d/%d rows, want 1/1", len(m1), len(m2))
	}
	assertIdentity169(t, d, m1[0].ID, m1[0].ModelUID)
	assertIdentity169(t, d, m2[0].ID, m2[0].ModelUID)
	if m1[0].ModelUID == m2[0].ModelUID {
		t.Errorf("two origins syncing the same upstream model share identity %q — "+
			"the UUID must identify the ORIGIN model, not the logical model (#169)", m1[0].ModelUID)
	}
	// A second sync of the SAME backend skips the existing row (unique
	// clash) and must NOT mint a second identity for it: the row keeps the
	// identity it was born with.
	again, skipped, err := store.AddModels(d, b1.ID, []string{"same-upstream-id"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 || len(skipped) != 1 {
		t.Fatalf("re-sync = %d created / %d skipped, want 0/1", len(again), len(skipped))
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity WHERE model_id=?`, m1[0].ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("model %d has %d identity rows, want exactly 1 (a re-sync must not re-mint)", m1[0].ID, n)
	}
}