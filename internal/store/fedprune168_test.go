// Ticket #168: the per-backend catalog prune DISABLES a materialized row
// instead of deleting it, so a model the hub drops and later re-advertises
// reuses its row and its models.id — the usage_log refs written before the
// gap stay attributed (the live-join-only fairness passes INNER JOIN
// models/backends on row existence, so a deleted row is billed by
// SummarizeUsage yet invisible to every one of them; since #173 the
// stamp-aware passes keep their share through the write-time stamp).
// #155 fixed that for the restart path; this is the same fix for the
// catalog-churn route.
//
// These tests pin the claims the ticket asks for:
//
//  1. stop-advertise → re-advertise keeps models.id, and a pre-gap usage_log
//     row still resolves to a live model (the pin that matters),
//  2. a disabled row is inert: not servable, not in the catalog, not picked
//     by a group,
//  3. the prune's re-enable is gated on fed_pruned=1, so an ADMIN disable
//     (#116, fed_pruned=0) is never resurrected by a re-push,
//  4. the permanent teardowns still reach a disabled row (they key on the
//     backend/name, not on enabled),
//  5. (#168 follow-up) an explicit admin action on `enabled` releases the row
//     from prune control, so a re-enable → disable → re-advertise sequence
//     cannot resurrect the admin's veto, and
//  6. (#168 follow-up) an admin action that does NOT touch `enabled` leaves
//     fed_pruned alone, so an unrelated patch cannot release a prune-controlled
//     row, and
//  7. (#168 follow-up) a prune between an admin veto and a re-advertise does
//     not convert the veto into a prune mark — the prune only marks rows it is
//     actually taking offline.
package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/store"
)

// prune168Input is the standard materialized row these tests churn.
func prune168Input(name string) store.FedModelInput {
	return store.FedModelInput{
		Name: name, UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
	}
}

// materialize168 upserts a row on a fresh synthetic backend, accepts its
// birth gate, and returns the DB + the backend id + the row id.
func materialize168(t *testing.T, name string) (*sql.DB, int64, int64) {
	t.Helper()
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, b.ID, prune168Input(name)); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	return d, b.ID, id
}

// materialize168Peer is materialize168 on a hub-side peer:// backend — the
// hub-borrowed shape the #116 admin door (UpdateFedBorrowedPatch) opens on.
func materialize168Peer(t *testing.T, name string) (*sql.DB, int64, int64) {
	t.Helper()
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: peer 7", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, b.ID, prune168Input(name)); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	return d, b.ID, id
}

// TestPruneReadvertiseKeepsModelID is the pin that matters: a model the hub
// stops advertising and later re-advertises keeps its models.id, and a
// usage_log row written before the gap still resolves to a live model.
func TestPruneReadvertiseKeepsModelID(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := prune168Input("hub/alice/model")
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var modelID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, modelID); err != nil {
		t.Fatal(err)
	}
	// Traffic through the model records a usage row on it.
	uid := fedUser(t, d, "spender")
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: modelID, CostTotal: 1000})

	// --- the provider STOPS advertising: the prune DISABLES the row ---
	if err := store.DisableFedModelsNotIn(d, b.ID, nil); err != nil {
		t.Fatal(err)
	}
	var enabled, pruned int
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatalf("pruned row vanished: %v (want it to survive disabled, #168)", err)
	}
	if enabled != 0 || pruned != 1 {
		t.Errorf("pruned row enabled/fed_pruned = %d/%d, want 0/1", enabled, pruned)
	}

	// --- the provider RE-ADVERTISES: the upsert reuses the row ---
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	// The row kept its id …
	var modelID2 int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID2); err != nil {
		t.Fatal(err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the prune gap: %d → %d — every usage_log row on it is orphaned (#168)", modelID, modelID2)
	}
	// … is enabled again, flag cleared …
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 || pruned != 0 {
		t.Errorf("re-advertised row enabled/fed_pruned = %d/%d, want 1/0", enabled, pruned)
	}
	// … and the pre-gap usage row still resolves to a live model through the
	// fairness ledger's INNER join (the pass a deleted row would blind).
	var resolves int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log u
		JOIN models m ON m.id = u.model_id
		JOIN backends bb ON bb.id = m.backend_id
		WHERE u.model_id = ?`, modelID).Scan(&resolves); err != nil {
		t.Fatal(err)
	}
	if resolves != 1 {
		t.Fatalf("usage row resolves to %d live models, want 1 — the row is orphaned (#168)", resolves)
	}
}

// TestPrunedRowNotServable: a disabled materialized row is inert — it is not
// servable (ModelByName) and not in the public catalog (ListPublicModels).
func TestPrunedRowNotServable(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := prune168Input("hub/alice/model")
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var modelID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, modelID); err != nil {
		t.Fatal(err)
	}
	// Baseline: while enabled the row IS servable and cataloged.
	if _, _, err := store.ModelByName(d, in.Name); err != nil {
		t.Fatalf("enabled row not servable (baseline broken): %v", err)
	}
	if !publicCatalogHas(t, d, in.Name) {
		t.Fatalf("enabled row not in ListPublicModels (baseline broken)")
	}

	// --- the prune disables the row ---
	if err := store.DisableFedModelsNotIn(d, b.ID, nil); err != nil {
		t.Fatal(err)
	}
	// Not servable …
	if _, _, err := store.ModelByName(d, in.Name); err == nil {
		t.Errorf("pruned row still resolves via ModelByName — a disabled row must not serve")
	}
	// … and not in the catalog.
	if publicCatalogHas(t, d, in.Name) {
		t.Errorf("pruned row leaked into ListPublicModels — a disabled row must not be cataloged")
	}
}

// TestPrunedGroupMemberNotPicked: a group whose only member is pruned has no
// eligible member, so it is not a resolvable target (not picked by a group).
func TestPrunedGroupMemberNotPicked(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := prune168Input("hub/alice/model")
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var modelID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, modelID); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "grp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: modelID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}
	// Baseline: the group resolves while its member is eligible.
	tgt, err := store.ResolveTarget(d, "grp")
	if err != nil || tgt == nil || tgt.Kind != store.TargetGroup {
		t.Fatalf("group with an eligible member does not resolve (baseline broken): %+v, %v", tgt, err)
	}

	// --- the prune disables the only member ---
	if err := store.DisableFedModelsNotIn(d, b.ID, nil); err != nil {
		t.Fatal(err)
	}
	// The group has no eligible member left, so it is not a target: the
	// disabled member is not picked.
	if tgt, err := store.ResolveTarget(d, "grp"); err == nil {
		t.Errorf("group with only a pruned member still resolves: %+v — a disabled member must not be picked", tgt)
	} else if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ResolveTarget err = %v, want ErrNotFound", err)
	}
}

// TestAdminDisableNotResurrected (#116 pin, sharpened by #168): the prune's
// re-enable is gated on fed_pruned=1. An ADMIN disable carries fed_pruned=0,
// so a re-push must never resurrect it.
func TestAdminDisableNotResurrected(t *testing.T) {
	d, b, modelID := materialize168(t, "hub/alice/model")
	// The admin pulls the row back (the #116 veto): enabled=0, and the
	// materializer's prune flag stays 0 — this is NOT a prune disable.
	off := false
	if _, err := store.UpdateModel(d, modelID, nil, &off, [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	var pruned int
	if err := d.QueryRow(`SELECT fed_pruned FROM models WHERE id=?`, modelID).Scan(&pruned); err != nil {
		t.Fatal(err)
	}
	if pruned != 0 {
		t.Fatalf("admin disable set fed_pruned = %d, want 0 (only the prune marks a row)", pruned)
	}
	// The provider re-pushes the same catalog.
	if _, err := store.UpsertFedModelGated(d, b, prune168Input("hub/alice/model")); err != nil {
		t.Fatal(err)
	}
	// The row stays disabled: a re-push must never resurrect an admin veto.
	var enabled int
	if err := d.QueryRow(`SELECT enabled FROM models WHERE id=?`, modelID).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 {
		t.Errorf("admin-disabled row resurrected by a re-push: enabled = %d, want 0 (#116)", enabled)
	}
}

// TestAdminDisableSurvivesAPruneCycle (#116 pin, the gap the disable-swap
// opened): the admin vetoes a materialized row, the provider STOPS advertising
// it for an unrelated reason, then RE-ADVERTISES it. The veto must hold across
// all three steps.
//
// The middle step is the one TestAdminDisableNotResurrected does not run. A
// prune that stamps fed_pruned=1 unconditionally converts the admin's veto
// (fed_pruned=0) into a prune mark, and the re-advertise re-enable arm — which
// fires on fed_pruned=1 — then resurrects the row the local admin pulled back.
// So the prune may only mark rows it is actually taking offline.
func TestAdminDisableSurvivesAPruneCycle(t *testing.T) {
	d, b, modelID := materialize168(t, "hub/alice/model")
	// The admin pulls the row back (the #116 veto): enabled=0, fed_pruned=0.
	off := false
	if _, err := store.UpdateModel(d, modelID, nil, &off, [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	// --- the provider STOPS advertising it, for a reason unrelated to the veto
	// (the relay filter consults the HUB's view of the origin, never this
	// box's admin state) ---
	if err := store.DisableFedModelsNotIn(d, b, nil); err != nil {
		t.Fatal(err)
	}
	var enabled, pruned int
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatalf("admin-disabled row vanished across the prune: %v", err)
	}
	if enabled != 0 {
		t.Errorf("admin-disabled row enabled = %d, want 0", enabled)
	}
	if pruned != 0 {
		t.Errorf("prune converted the admin veto into a prune mark: fed_pruned = %d, want 0 (#116)", pruned)
	}
	// --- the provider RE-ADVERTISES ---
	if _, err := store.UpsertFedModelGated(d, b, prune168Input("hub/alice/model")); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 {
		t.Errorf("admin veto resurrected by a re-advertise after a prune: enabled = %d, want 0 (#116)", enabled)
	}
	if pruned != 0 {
		t.Errorf("fed_pruned = %d after the re-advertise, want 0", pruned)
	}
}

// TestTeardownReachesDisabledRow: the permanent teardowns key on the backend
// and the name, not on enabled, so a DISABLED row is swept exactly like an
// enabled one — the row, its allowlist entries and its durable price
// acceptance all go (the teardown frees the name, so #128's rule applies).
func TestTeardownReachesDisabledRow(t *testing.T) {
	d, b, modelID := materialize168(t, "hub/alice/model")
	// An allowlist entry on the row.
	uid := fedUser(t, d, "peer-user")
	if _, err := d.Exec(`INSERT INTO fed_allowlist(model_id, user_id) VALUES(?,?)`, modelID, uid); err != nil {
		t.Fatal(err)
	}
	// The prune disables the row.
	if err := store.DisableFedModelsNotIn(d, b, nil); err != nil {
		t.Fatal(err)
	}
	// The connection is deleted for good: the teardown must reach the
	// DISABLED row and sweep everything hanging off it.
	if err := store.DeleteConnSynthetic(d, 1); err != nil {
		t.Fatal(err)
	}
	if n := countModelsByName(t, d, "hub/alice/model"); n != 0 {
		t.Errorf("disabled row survived DeleteConnSynthetic: %d rows, want 0", n)
	}
	var allow int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_allowlist WHERE model_id=?`, modelID).Scan(&allow); err != nil {
		t.Fatal(err)
	}
	if allow != 0 {
		t.Errorf("disabled row left %d allowlist entries behind, want 0", allow)
	}
	var acc int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_price_accepted WHERE name=?`, "hub/alice/model").Scan(&acc); err != nil {
		t.Fatal(err)
	}
	if acc != 0 {
		t.Errorf("disabled row left %d price acceptances behind, want 0 (the teardown frees the name, #128)", acc)
	}
}

// TestPurgeReachesDisabledRow: the role-change sweep (PurgeSynthetic) deletes
// every synthetic row regardless of enabled, so a disabled row is purged too.
func TestPurgeReachesDisabledRow(t *testing.T) {
	d, b, _ := materialize168(t, "hub/alice/model")
	if err := store.DisableFedModelsNotIn(d, b, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeSynthetic(d); err != nil {
		t.Fatal(err)
	}
	if n := countModelsByName(t, d, "hub/alice/model"); n != 0 {
		t.Errorf("disabled row survived PurgeSynthetic: %d rows, want 0", n)
	}
	var backends int
	if err := d.QueryRow(`SELECT COUNT(*) FROM backends WHERE id=?`, b).Scan(&backends); err != nil {
		t.Fatal(err)
	}
	if backends != 0 {
		t.Errorf("synthetic backend survived PurgeSynthetic")
	}
}

// TestPrunedRowAdminVetoSurvivesReenableDisable is the #168 follow-up pin:
// the exact sequence the reviewer found. A pruned row (enabled=0,
// fed_pruned=1) that the admin re-enables and then disables again must stay
// disabled when the next catalog frame arrives — the admin's #116 veto is
// durable, not undone by the upsert's prune re-enable arm. Without the
// fed_pruned=0 clear in UpdateFedBorrowedPatch, the re-enable leaves the flag
// at 1, the re-disable keeps it at 1, and the re-advertisement resurrects the
// row.
func TestPrunedRowAdminVetoSurvivesReenableDisable(t *testing.T) {
	d, b, modelID := materialize168Peer(t, "hub/alice/model")
	// The provider stops advertising: the prune disables the row and marks it.
	if err := store.DisableFedModelsNotIn(d, b, nil); err != nil {
		t.Fatal(err)
	}
	var enabled, pruned int
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || pruned != 1 {
		t.Fatalf("pruned row enabled/fed_pruned = %d/%d, want 0/1", enabled, pruned)
	}

	// The admin re-enables the row (the #116 door). The fix must clear
	// fed_pruned here, or the row stays prune-controlled.
	on := true
	if _, err := store.UpdateFedBorrowedPatch(d, modelID, store.FedBorrowedPatch{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 || pruned != 0 {
		t.Errorf("after admin re-enable: enabled/fed_pruned = %d/%d, want 1/0 (the fix clears the prune flag)", enabled, pruned)
	}

	// The admin changes their mind and disables it again.
	off := false
	if _, err := store.UpdateFedBorrowedPatch(d, modelID, store.FedBorrowedPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || pruned != 0 {
		t.Errorf("after admin re-disable: enabled/fed_pruned = %d/%d, want 0/0", enabled, pruned)
	}

	// The provider re-advertises: a catalog frame arrives. The upsert's
	// re-enable arm must NOT fire (fed_pruned=0), so the admin's veto holds.
	if _, err := store.UpsertFedModelGated(d, b, prune168Input("hub/alice/model")); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 {
		t.Errorf("admin veto undone by a re-advertisement: enabled = %d, want 0 (#116/#168)", enabled)
	}
}

// TestPatchWithoutEnabledKeepsPruneFlag is the converse pin: an admin action
// that does NOT touch `enabled` (p.Enabled == nil) must leave fed_pruned
// alone, so a prune-controlled row is not accidentally released by an
// unrelated patch. The prune's re-enable on the next re-advertisement must
// still work.
func TestPatchWithoutEnabledKeepsPruneFlag(t *testing.T) {
	d, b, modelID := materialize168Peer(t, "hub/alice/model")
	// The provider stops advertising: the prune disables the row and marks it.
	if err := store.DisableFedModelsNotIn(d, b, nil); err != nil {
		t.Fatal(err)
	}
	var enabled, pruned int
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || pruned != 1 {
		t.Fatalf("pruned row enabled/fed_pruned = %d/%d, want 0/1", enabled, pruned)
	}

	// The admin patches a field that is NOT `enabled` (visibility). The fix
	// must NOT clear fed_pruned here — the row stays prune-controlled.
	vis := "internal"
	if _, err := store.UpdateFedBorrowedPatch(d, modelID, store.FedBorrowedPatch{Visibility: &vis}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if pruned != 1 {
		t.Errorf("unrelated patch released the prune flag: fed_pruned = %d, want 1 (Enabled=nil must not clear it)", pruned)
	}
	if enabled != 0 {
		t.Errorf("unrelated patch changed enabled: %d, want 0", enabled)
	}

	// The provider re-advertises: the prune's re-enable arm still fires
	// (fed_pruned=1), so the row comes back — the prune lifecycle is intact.
	if _, err := store.UpsertFedModelGated(d, b, prune168Input("hub/alice/model")); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`, modelID).Scan(&enabled, &pruned); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 || pruned != 0 {
		t.Errorf("re-advertised pruned row enabled/fed_pruned = %d/%d, want 1/0 (prune lifecycle intact)", enabled, pruned)
	}
}

// publicCatalogHas reports whether ListPublicModels lists the name.
func publicCatalogHas(t *testing.T, d *sql.DB, name string) bool {
	t.Helper()
	ms, err := store.ListPublicModels(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == name {
			return true
		}
	}
	return false
}
