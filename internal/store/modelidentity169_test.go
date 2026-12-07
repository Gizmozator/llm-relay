// Ticket #169: stable model identity. A UUID v4 is minted at the ORIGIN —
// the box that owns the model row — at creation/sync (AddModels,
// CreateModel) or carried in by a materialization frame, cached on
// models.model_uid, recorded in the durable model_identity table, and
// stamped onto every usage row written against the model.
//
// These tests pin the mint side of the design (test plan item 1), the
// per-origin rule (item 4): two boxes syncing the SAME upstream model mint
// DIFFERENT UUIDs — the UUID identifies the origin model, not the logical
// model — the materialize-side identity writes, and the usage stamp. The
// re-attribution pin (item 5, the one that matters most) lives in
// identity169_test.go with the read-path tests.
package store_test

import (
	"context"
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

// ---------------------------------------------------------------------------
// Materialization: the UUID match arm and the identity writes.

// mat169Input is the standard materialized row these tests churn, with an
// identity.
func mat169Input(name, uid string) store.FedModelInput {
	return store.FedModelInput{
		Name: name, UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
		ModelUID:      uid,
	}
}

// TestUUIDMatchSurvivesRename is the rename pin (design test plan item 3):
// a frame whose canonical name changed (the hub's slug moved) but whose
// UUID is unchanged matches the EXISTING row — the UPDATE arm keeps the row
// id, so the usage refs written before the rename stay attributed. Before
// #169 this was the orphan route: the name arm missed, a fresh INSERT
// landed, and the old row (with its usage refs) was pruned.
func TestUUIDMatchSurvivesRename(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	uid := "3f1c2a6e-0000-4000-8000-000000000001"
	in := mat169Input("hub/alice/llama", uid)
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var id1 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&id1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id1); err != nil {
		t.Fatal(err)
	}
	// The hub's slug changed: the canonical name is recomputed, the UUID is
	// the same. The frame must land on the SAME row.
	in2 := mat169Input("hub2/alice/llama", uid)
	if _, err := store.UpsertFedModelGated(d, b.ID, in2); err != nil {
		t.Fatal(err)
	}
	var id2 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in2.Name).Scan(&id2); err != nil {
		t.Fatalf("renamed row vanished: %v", err)
	}
	if id2 != id1 {
		t.Fatalf("model id changed across the rename: %d → %d — the UUID arm must "+
			"match the existing row, not insert a duplicate and orphan the old one (#169)", id1, id2)
	}
	// The row kept its identity, and the durable table still points at it.
	assertIdentity169(t, d, id1, uid)
	// The old canonical name is free again (the row moved, it did not
	// duplicate): a fresh frame under the OLD name with the same UUID still
	// matches this row (the UUID arm outranks the name arm).
	in3 := mat169Input("hub/alice/llama", uid)
	if _, err := store.UpsertFedModelGated(d, b.ID, in3); err != nil {
		t.Fatal(err)
	}
	var id3 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in3.Name).Scan(&id3); err != nil {
		t.Fatal(err)
	}
	if id3 != id1 {
		t.Errorf("UUID frame under the old name landed on row %d, want the same row %d", id3, id1)
	}
}

// TestNoUUIDFrameMatchesByNameAsToday is the fallback pin (design test
// plan item 4): a frame with no UUID (a pre-#169 sender) matches by
// name/alias/legacy exactly as before, writes no identity, and the row's
// model_uid stays NULL — byte-for-byte today's behaviour.
func TestNoUUIDFrameMatchesByNameAsToday(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := mat169Input("hub/alice/llama", "") // no identity
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var id1 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&id1); err != nil {
		t.Fatal(err)
	}
	// No identity anywhere: the column is NULL, the table has no row.
	var uid sql.NullString
	if err := d.QueryRow(`SELECT model_uid FROM models WHERE id=?`, id1).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if uid.Valid {
		t.Errorf("pre-#169 frame wrote model_uid=%q — it must stay NULL", uid.String)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("pre-#169 frame wrote %d model_identity rows, want 0", n)
	}
	// A re-push by NAME still reuses the row (today's matching, unchanged):
	// a price change gates the SAME row instead of inserting a duplicate.
	in2 := mat169Input("hub/alice/llama", "")
	in2.PriceIn = 999
	if _, err := store.UpsertFedModelGated(d, b.ID, in2); err != nil {
		t.Fatal(err)
	}
	var id2 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in2.Name).Scan(&id2); err != nil {
		t.Fatal(err)
	}
	if id2 != id1 {
		t.Errorf("name-matched re-push landed on row %d, want the same row %d", id2, id1)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE id=?`, id1).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Errorf("price change on the name-matched row did not gate it (price_pending=%d, want 1)", pending)
	}
}

// TestUUIDFillsPreExistingRow: a row materialized before #169 (model_uid
// NULL) is FILLED on the next materialization that carries a UUID — the
// design's "filled on the next materialization/creation" path. The match
// comes through the name arm (the row has no UUID to match on), and the
// frame's UUID then becomes the row's identity.
func TestUUIDFillsPreExistingRow(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	// Pre-#169 row: no identity.
	if _, err := store.UpsertFedModelGated(d, b.ID, mat169Input("hub/alice/llama", "")); err != nil {
		t.Fatal(err)
	}
	var id1 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, "hub/alice/llama").Scan(&id1); err != nil {
		t.Fatal(err)
	}
	// The upgraded sender re-pushes WITH the identity.
	uid := "3f1c2a6e-0000-4000-8000-000000000002"
	if _, err := store.UpsertFedModelGated(d, b.ID, mat169Input("hub/alice/llama", uid)); err != nil {
		t.Fatal(err)
	}
	assertIdentity169(t, d, id1, uid)
}

// TestIdentityRelinksAfterRowDeath: the row dies (hard delete — the
// teardown shape), the same origin re-materializes with the same UUID, and
// the durable identity re-links to the NEW row. This is the mechanism the
// usage re-attribution pin rides on: the usage rows stamped with the UUID
// resolve to the new row through COALESCE(mi.model_id, u.model_id).
func TestIdentityRelinksAfterRowDeath(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	uid := "3f1c2a6e-0000-4000-8000-000000000003"
	in := mat169Input("hub/alice/llama", uid)
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var id1 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&id1); err != nil {
		t.Fatal(err)
	}
	// Row death: the hard delete (no FK on usage_log.model_id — the row
	// simply goes, and the identity table OUTLIVES it).
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, id1); err != nil {
		t.Fatal(err)
	}
	var gone int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity WHERE uid=?`, uid).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	if gone != 1 {
		t.Fatalf("row death swept the identity table — it must OUTLIVE the row (#169)")
	}
	// Re-materialization with the same UUID: a fresh row, and the identity
	// re-links to it.
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var id2 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&id2); err != nil {
		t.Fatal(err)
	}
	if id2 == id1 {
		t.Fatalf("re-materialization reused the dead row id %d — impossible after a hard delete", id1)
	}
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != id2 {
		t.Errorf("identity %q points at row %d, want the re-materialized row %d (the re-link)", uid, linked, id2)
	}
	// The new row carries the cache column too.
	assertIdentity169(t, d, id2, uid)
}

// TestPerOriginUUIDsDoNotCollideAcrossPeers: two peers advertising the
// same logical model (same canonical name on their own backends) carry
// DIFFERENT origin UUIDs, and the receiver keeps them as two independent
// rows + identities — the UUID identifies the origin model, not the
// logical model (owner decision 4, #168's name collision).
func TestPerOriginUUIDsDoNotCollideAcrossPeers(t *testing.T) {
	d := migratedDB(t)
	bA, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	bB, err := store.EnsureSyntheticBackend(d, "federation: peer 2", store.PeerBackendURL(2))
	if err != nil {
		t.Fatal(err)
	}
	uidA := "3f1c2a6e-0000-4000-8000-00000000000a"
	uidB := "3f1c2a6e-0000-4000-8000-00000000000b"
	// Same canonical name, two origins, two backends (names are unique
	// PER BACKEND since 0010, so this is legal SQL).
	if _, err := store.UpsertFedModelGated(d, bA.ID, mat169Input("hub/alice/gamma", uidA)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, bB.ID, mat169Input("hub/alice/gamma", uidB)); err != nil {
		t.Fatal(err)
	}
	var idA, idB int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, bA.ID, "hub/alice/gamma").Scan(&idA); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, bB.ID, "hub/alice/gamma").Scan(&idB); err != nil {
		t.Fatal(err)
	}
	if idA == idB {
		t.Fatalf("two peers share one row %d — the match is backend-scoped and must stay so", idA)
	}
	assertIdentity169(t, d, idA, uidA)
	assertIdentity169(t, d, idB, uidB)
	// Each identity points at its OWN row: neither origin inherits the
	// other's.
	var linkedA, linkedB int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uidA).Scan(&linkedA); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uidB).Scan(&linkedB); err != nil {
		t.Fatal(err)
	}
	if linkedA != idA || linkedB != idB {
		t.Errorf("identities cross-linked: %q→%d (want %d), %q→%d (want %d)", uidA, linkedA, idA, uidB, linkedB, idB)
	}
}

// ---------------------------------------------------------------------------
// The usage stamp: insertUsage persists usage_log.model_uid.

// TestUsageStampPersistsModelUID: a UsageEvent carrying an identity lands
// it in usage_log.model_uid; an event without one lands NULL (the
// COALESCE fallback on the read path then behaves exactly as today).
func TestUsageStampPersistsModelUID(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "origin-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "llama-up", "llama")
	if err != nil {
		t.Fatal(err)
	}
	uid := fedUser(t, d, "stamper")

	// With identity.
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: m.ID, ModelUID: m.ModelUID, CostTotal: 100})
	// Without identity (a pre-#169 row, or a refused request).
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: m.ID, CostTotal: 100})

	var stamped, unstamped int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE model_uid=?`, m.ModelUID).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped != 1 {
		t.Errorf("%d rows stamped with %q, want 1", stamped, m.ModelUID)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE model_uid IS NULL`).Scan(&unstamped); err != nil {
		t.Fatal(err)
	}
	if unstamped != 1 {
		t.Errorf("%d rows with NULL model_uid, want 1 (the identity-less event)", unstamped)
	}
}

// TestUsagePairStampsBothLegs: the federation double entry persists the
// identity on BOTH legs — the writers build the pair as two struct copies
// of one base event, so the stamp rides along; insertUsagePair is the
// single persistence point and must write the column on each leg.
func TestUsagePairStampsBothLegs(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "origin-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "llama-up", "llama")
	if err != nil {
		t.Fatal(err)
	}
	uid := fedUser(t, d, "pairer")
	base := store.UsageEvent{ModelID: m.ID, ModelUID: m.ModelUID, CostTotal: 100}
	primary := base
	primary.UserID = uid
	primary.FedDirection = "consumed"
	credit := base
	credit.FedDirection = "served"
	credit.FedCredit = true
	if err := store.InsertUsagePair(context.Background(), d, &primary, &credit); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE model_uid=?`, m.ModelUID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("%d rows stamped with %q, want 2 (both legs of the pair)", n, m.ModelUID)
	}
}
