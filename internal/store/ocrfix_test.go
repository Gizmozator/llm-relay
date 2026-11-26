// ocr-round store-layer regression tests (ticket #24 review): the primary
// upsert's lost-update guard, the PATCH repoint clearing a stale hub name,
// the AddModels alias guard and the group-name/alias guard.
package store_test

import (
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
	if err := store.EnsureConnectionSlugs(d); err != nil {
		t.Fatal(err)
	}
	before, err := store.HubConnectionByID(d, c.ID)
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
	created, skipped, err := store.AddModels(d, b2.ID, []string{"ghost", "fresh"})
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
