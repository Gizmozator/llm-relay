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

	// A local public model named EXACTLY like the frame's catalog model:
	// group-member resolution is LOCAL-FIRST (ResolveFedMember prefers the
	// non-synthetic row), so the frame group absorbs THIS row — its
	// prev_visibility is recorded and it flips internal. A member that only
	// matched the materialized hub7/shared row would make the restore
	// assertion below vacuous: DeleteConnSynthetic removes that membership
	// (FK cascade with the model row) BEFORE the group prune's restore
	// runs, so the restore SQL could be broken and nothing would notice.
	b, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := store.CreateModel(d, b.ID, "m1-up", "shared")
	if err != nil {
		t.Fatal(err)
	}
	if v := modelVisibility(t, d, mem.ID); v != "public" {
		t.Fatalf("member starts %q, want public", v)
	}

	// Materialize one hub frame (spoke side, conn 7, slug "hub7"): the
	// materialized model row hub7/shared plus a federated group <hub7>/pool
	// whose member "shared" resolves local-first to the LOCAL model above.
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
	// The absorb must be REAL before the teardown is allowed to prove the
	// restore: the local model is now internal (group-owned name), with
	// 'public' recorded as its pre-join visibility. If member resolution
	// ever stops landing on the local row, this fails loudly here instead
	// of the restore check below silently passing on an untouched model.
	if v := modelVisibility(t, d, mem.ID); v != "internal" {
		t.Fatalf("local model not absorbed by the frame group: visibility = %q, want internal", v)
	}
	var prev string
	if err := d.QueryRow(`SELECT gm.prev_visibility FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, slug+"/pool").Scan(&prev); err != nil {
		t.Fatalf("prev_visibility lookup: %v", err)
	}
	if prev != "public" {
		t.Fatalf("prev_visibility recorded %q, want public", prev)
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
	// The LOCAL model (its membership outlives the synthetic delete — it is
	// not a synthetic row) gets its recorded visibility back: this is the
	// restore SQL running for real.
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
