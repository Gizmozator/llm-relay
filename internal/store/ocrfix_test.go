// ocr-round store-layer regression tests (ticket #24 review): the primary
// upsert's lost-update guard, the PATCH repoint clearing a stale hub name,
// the AddModels alias guard and the group-name/alias guard.
package store_test

import (
	"context"
	"errors"
	"testing"

	"llm-relay/internal/store"
)

// Finding 6 (MED): upsertPrimaryConnection must not silently accept a
// zero-row UPDATE — the row it read a moment ago can vanish under a
// concurrent delete, and a silent success drops the dial triple while the
// role still says spoke. The RAISE(IGNORE) trigger reproduces the lost
// update exactly: the row change is skipped, RowsAffected is 0.
func TestUpsertPrimaryConnectionUpdateLoss(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER ignore_upd BEFORE UPDATE ON hub_connections
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub2.example.fi", HubToken: "fed-y",
	})
	if err == nil {
		t.Fatal("Put succeeded despite the dropped UPDATE, want error")
	}
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// Finding 7 (MED): PATCH repointing a connection at a different hub must
// clear the OLD hub's reported name (mirror of upsertPrimaryConnection) —
// neither the display name nor the slug source may keep decorating the new
// hub's row until the new handshake reports the truth.
func TestUpdateHubConnectionRepointClearsName(t *testing.T) {
	d := migratedDB(t)
	c, err := store.CreateHubConnection(d, "main", "https://a.example.fi", "fed-a", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetHubConnectionName(d, c.ID, "old-hub"); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureConnectionSlugs(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	before, err := store.HubConnectionByID(context.Background(), d, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.HubName != "old-hub" || before.Slug != "old-hub" {
		t.Fatalf("pre-state = %+v, want the reported name driving the slug", before)
	}
	newURL := "https://b.example.fi"
	after, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{HubURL: &newURL})
	if err != nil {
		t.Fatal(err)
	}
	if after.HubName != "" {
		t.Errorf("hub_name after repoint = %q, want cleared", after.HubName)
	}
	// The slug re-derives without the old name: the label fallback carries
	// it until the new hello_ack replaces it.
	if after.Slug != "main" {
		t.Errorf("slug after repoint = %q, want main (label fallback)", after.Slug)
	}
}

// Finding 12 (LOW): AddModels must not import an upstream id equal to
// ANOTHER row's alias — two canonical spellings of one name would split
// resolution between the rows. Discovery cannot rename an upstream, so the
// name is skipped and reported like a same-backend clash.
func TestAddModelsSkipsAliasShadow(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "b1", "http://b1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b1.ID, "canon-up", "canon"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET alias='ghost' WHERE name='canon'`); err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "b2", "http://b2:1", "")
	if err != nil {
		t.Fatal(err)
	}
	created, skipped, err := store.AddModels(d, b2.ID, []string{"ghost", "fresh"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].Name != "fresh" {
		t.Errorf("created = %+v, want only fresh", created)
	}
	if len(skipped) != 1 || skipped[0] != "ghost" {
		t.Errorf("skipped = %v, want [ghost]", skipped)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='ghost'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d rows named ghost, want 0 (alias shadow refused)", n)
	}
}

// Finding 13 (LOW): a group name may not land on a model's alias — groups
// resolve before any model name or alias, so the alias would go dead. Both
// create and rename are guarded (assertNoGroupName family).
func TestGroupNameAliasGuard(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "b", "http://b:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "canon-up", "canon")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET alias='ghost' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateGroup(d, "ghost"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("CreateGroup onto an alias = %v, want ErrConflict", err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	name := "ghost"
	if _, err := store.UpdateGroup(d, g.ID, &name, nil, nil); !errors.Is(err, store.ErrConflict) {
		t.Errorf("UpdateGroup rename onto an alias = %v, want ErrConflict", err)
	}
}

// #40: EnsureConnectionSlugs must not re-shuffle an UNTOUCHED connection's
// slug when a sibling is deleted or renamed. The old unconditional
// re-derive let the surviving twin snatch the freed base ("hub-2" → "hub"),
// rewriting the namespace of every materialized name it serves.
func TestEnsureConnectionSlugsStableAcrossSiblingDelete(t *testing.T) {
	d := migratedDB(t)
	a, err := store.CreateHubConnection(d, "hub", "https://a.example.fi", "fed-a", "", true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateHubConnection(d, "hub", "https://b.example.fi", "fed-b", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "hub" || b.Slug != "hub-2" {
		t.Fatalf("initial slugs = %q/%q, want hub/hub-2", a.Slug, b.Slug)
	}
	if err := store.DeleteHubConnection(d, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureConnectionSlugs(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	got, err := store.HubConnectionByID(context.Background(), d, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Slug != "hub-2" {
		t.Errorf("slug after sibling delete = %q, want hub-2 (untouched rows keep their namespace)", got.Slug)
	}
	// The identity-change path still works: a hub that reports a federation
	// name gets its slug on the next reconcile, no admin round-trip.
	if err := store.SetHubConnectionName(d, b.ID, "real-hub"); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureConnectionSlugs(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	got, _ = store.HubConnectionByID(context.Background(), d, b.ID)
	if got.Slug != "real-hub" {
		t.Errorf("slug after hub reported its name = %q, want real-hub", got.Slug)
	}
}

// #40: an explicitly sent fed_token must never collapse into the ""
// keep-sentinel. Omit = keep; non-empty = replace; empty/whitespace = 400
// (the old shape silently kept and answered success).
func TestUpdateHubConnectionFedTokenSemantics(t *testing.T) {
	d := migratedDB(t)
	c, err := store.CreateHubConnection(d, "main", "https://h.example.fi", "fed-original", "", true)
	if err != nil {
		t.Fatal(err)
	}
	// Omit: token kept.
	keep := "Renamed"
	got, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{Label: &keep})
	if err != nil {
		t.Fatal(err)
	}
	var tok string
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections WHERE id=?`, c.ID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-original" || got.TokenSet != true {
		t.Errorf("after omit: token=%q token_set=%v, want the stored token kept", tok, got.TokenSet)
	}
	// Replace: token replaced (and trimmed).
	newTok := "  fed-rotated  "
	if _, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{FedToken: &newTok}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections WHERE id=?`, c.ID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-rotated" {
		t.Errorf("after replace: token=%q, want fed-rotated", tok)
	}
	// Explicit empty: refused, token untouched (the old silent-keep is gone).
	empty := ""
	if _, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{FedToken: &empty}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("empty fed_token = %v, want ErrFedConfig (400), not a silent keep", err)
	}
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections WHERE id=?`, c.ID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-rotated" {
		t.Errorf("token changed after refused empty send: %q", tok)
	}
	// Whitespace-only: same refusal.
	ws := "   "
	if _, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{FedToken: &ws}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("whitespace fed_token = %v, want ErrFedConfig", err)
	}
}

// #40 (ocr round): the PATCH path must honor the same slug-stability rule
// as EnsureConnectionSlugs. Old shape: every PATCH re-derived the slug, so
// deleting the base holder and touching the twin for ANY reason (token
// rotation, enable flip) snatched the freed base — the materialized-name
// churn the rule forbids, just reached through a different door.
func TestUpdateHubConnectionSlugStableAcrossSiblingDelete(t *testing.T) {
	d := migratedDB(t)
	a, err := store.CreateHubConnection(d, "hub", "https://a.example.fi", "fed-a", "", true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateHubConnection(d, "hub", "https://b.example.fi", "fed-b", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteHubConnection(d, a.ID); err != nil {
		t.Fatal(err)
	}
	// An unrelated PATCH (token rotation) must NOT re-shuffle the slug.
	tok := "fed-rotated"
	got, err := store.UpdateHubConnection(d, b.ID, store.HubConnectionPatch{FedToken: &tok})
	if err != nil {
		t.Fatal(err)
	}
	if got.Slug != "hub-2" {
		t.Errorf("slug after token-only PATCH = %q, want hub-2 (freed base must not be snatched)", got.Slug)
	}
	// An identity change still re-derives: renaming the connection moves
	// the namespace (that is what the materializer aliases).
	label := "solo-hub"
	got, err = store.UpdateHubConnection(d, b.ID, store.HubConnectionPatch{Label: &label})
	if err != nil {
		t.Fatal(err)
	}
	if got.Slug != "solo-hub" {
		t.Errorf("slug after rename = %q, want solo-hub (identity change re-derives)", got.Slug)
	}
}
