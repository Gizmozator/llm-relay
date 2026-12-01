// Internal (package fed) regression test for the fix round 2 scan: a deleted
// peering link must also prune the federated groups materialized under its
// partner's <slug>/ namespace (linkFrame → applyGroups). The only group
// prune ran during the link's frame materialization — a deleted link sends
// no more frames, so its groups (and the namespace reservation their names
// carry) survived forever: the same hole conn removal had (and now no
// longer has). Like the conn test, the frame member resolves LOCAL-FIRST to
// a real local model, so the prev_visibility restore is exercised for real
// (the synthetic member rows are cascade-deleted before the restore runs —
// a member that only matched the materialized row would make the restore
// assertion vacuous).
package fed

import (
	"testing"

	"llm-relay/internal/store"
)

func TestLinkRemovedPrunesPartnerGroups(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}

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

	// One partner share frame (link 3, partner slug "partnerco"): the
	// materialized row partnerco/shared plus a federated group
	// <partnerco>/pool whose member resolves local-first to the LOCAL row.
	const slug = "partnerco"
	cat := &Catalog{
		Models: []CatalogModel{{Name: "shared", UpstreamModel: "shared"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{
			{ModelName: "shared", Weight: 1},
		}}},
	}
	m.linkFrame(3, slug, "link-3", cat)
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=? AND federated=1`,
		slug+"/pool"); n != 1 {
		t.Fatalf("partner federated group after frame = %d, want 1", n)
	}
	// The absorb must be REAL before teardown may prove the restore.
	if v := modelVisibility(t, d, mem.ID); v != "internal" {
		t.Fatalf("local model not absorbed by the partner group: visibility = %q, want internal", v)
	}

	// Remove the link: the synthetic rows AND the <slug>/ groups must both
	// go — nothing will ever frame-materialize this link again.
	m.linkRemoved(3, slug)
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=?`, slug+"/pool"); n != 0 {
		t.Errorf("partner federated group %q survived linkRemoved: %d rows, want 0", slug+"/pool", n)
	}
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, slug+"/pool"); n != 0 {
		t.Errorf("memberships survived linkRemoved: %d, want 0", n)
	}
	if v := modelVisibility(t, d, mem.ID); v != "public" {
		t.Errorf("member visibility after teardown = %q, want public (prev_visibility restored)", v)
	}
}

// A second partner's namespace must survive one link's teardown (the prune
// is slug-scoped, same rule as the conn teardown).
func TestLinkRemovedGroupPruneScopedToSlug(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	m.linkFrame(3, "partnerA", "link-A", &Catalog{
		Models: []CatalogModel{{Name: "sA", UpstreamModel: "sA"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{{ModelName: "sA", Weight: 1}}}},
	})
	m.linkFrame(4, "partnerB", "link-B", &Catalog{
		Models: []CatalogModel{{Name: "sB", UpstreamModel: "sB"}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{{ModelName: "sB", Weight: 1}}}},
	})
	m.linkRemoved(3, "partnerA")
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=? AND federated=1`,
		"partnerB/pool"); n != 1 {
		t.Errorf("other partner's group swept by link 3's teardown: %d, want 1", n)
	}
	if n := countRowsT(t, d, `SELECT COUNT(*) FROM model_groups WHERE name=?`, "partnerA/pool"); n != 0 {
		t.Errorf("link 3's group survived: %d, want 0", n)
	}
}
