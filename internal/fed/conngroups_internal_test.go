// Internal (package fed) regression test for the night scan: a deleted hub
// connection must also prune the federated groups in its <slug>/ namespace.
// The only group prune ran during that connection's catalog-frame
// materialization — a deleted connection sends no more frames, so its
// groups (and the namespace reservation their names carry) survived forever.
package fed

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

func TestConnRemovedPrunesNamespacedGroups(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}

	// A local public model: the hub's group frame will absorb it (flip it
	// internal with prev_visibility recorded), and the teardown must hand
	// the recorded visibility back.
	b, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := store.CreateModel(d, b.ID, "m1-up", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if v := modelVisibility(t, d, mem.ID); v != "public" {
		t.Fatalf("member starts %q, want public", v)
	}

	// Materialize one hub frame (spoke side, conn 7, slug "hub7"): a model
	// row on hub://c7 plus a federated group <hub7>/pool whose member maps
	// to the materialized row.
	const slug = "hub7"
	cat := &Catalog{
		Origin: 0,
		Models: []CatalogModel{{Name: "shared", UpstreamModel: "shared"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{
			{ModelName: "shared", Weight: 1},
		}}},
	}
	m.hubFrame(7, slug, cat)
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=? AND federated=1`,
		slug+"/pool"); n != 1 {
		t.Fatalf("federated group after frame = %d, want 1", n)
	}

	// Remove the connection: the synthetic rows AND the <slug>/ groups must
	// both go — nothing will ever frame-materialize this connection again.
	m.connRemoved(7, slug)
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=?`, slug+"/pool"); n != 0 {
		t.Errorf("federated group %q survived connRemoved: %d rows, want 0", slug+"/pool", n)
	}
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, slug+"/pool"); n != 0 {
		t.Errorf("memberships survived connRemoved: %d, want 0", n)
	}
	if v := modelVisibility(t, d, mem.ID); v != "public" {
		t.Errorf("member visibility after teardown = %q, want public (prev_visibility restored)", v)
	}
}

// The same teardown must not touch OTHER namespaces: a spoke dials N hubs,
// and conn 7's removal may never sweep hub 8's groups.
func TestConnRemovedGroupPruneScopedToSlug(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	m.hubFrame(7, "hub7", &Catalog{
		Models: []CatalogModel{{Name: "s7", UpstreamModel: "s7"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{{ModelName: "s7", Weight: 1}}}},
	})
	m.hubFrame(8, "hub8", &Catalog{
		Models: []CatalogModel{{Name: "s8", UpstreamModel: "s8"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{{ModelName: "s8", Weight: 1}}}},
	})
	m.connRemoved(7, "hub7")
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=? AND federated=1`,
		"hub8/pool"); n != 1 {
		t.Errorf("other hub's group swept by conn 7's teardown: %d, want 1", n)
	}
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=?`, "hub7/pool"); n != 0 {
		t.Errorf("conn 7's group survived: %d, want 0", n)
	}
}

func modelVisibility(t *testing.T, d *sql.DB, id int64) string {
	t.Helper()
	var v string
	if err := d.QueryRow(`SELECT visibility FROM models WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatalf("model %d lookup: %v", id, err)
	}
	return v
}

func countRowsT(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count query: %v", err)
	}
	return n
}
