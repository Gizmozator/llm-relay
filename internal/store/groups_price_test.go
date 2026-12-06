// Group publish price source (#145, plan 2026-12-05-group-publish-price-source-v1):
// the member whose price the group's merged federation entry carries. Set and
// cleared through UpdateGroup, validated against the FINAL membership (a
// non-member is refused with ErrConflict), NULLed when a membership
// replacement drops it (the FK cannot see a membership removal), and cleared
// by the FK when the source model's row is deleted (the DeleteModel path).
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/store"
)

// srcOf renders the nullable price source as a plain int64 (-1 = NULL) so
// failure messages stay readable and never dereference nil.
func srcOf(g *store.Group) int64 {
	if g.PriceModelID == nil {
		return -1
	}
	return *g.PriceModelID
}

func TestGroupPriceSource(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b.ID, "alpha-model", "up-a")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b.ID, "beta-model", "up-b")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pooled")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0},
		{ModelID: m2.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}

	// Born unset: the #30 uniform-price rule governs.
	got, _, err := store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srcOf(got) != -1 {
		t.Errorf("fresh group price source = %d, want NULL", srcOf(got))
	}

	// Set to a member: sticks.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithPriceSource(&m1.ID)); err != nil {
		t.Fatal(err)
	}
	got, _, err = store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srcOf(got) != m1.ID {
		t.Fatalf("after set: price source = %d, want %d", srcOf(got), m1.ID)
	}

	// Set to a non-member: refused, stored source untouched (tx rolled back).
	outsider, err := store.CreateModel(d, b.ID, "outsider", "up-c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithPriceSource(&outsider.ID)); !errors.Is(err, store.ErrPriceSourceNotMember) || !errors.Is(err, store.ErrConflict) {
		t.Errorf("non-member source: err = %v, want ErrPriceSourceNotMember (wrapping ErrConflict)", err)
	}
	got, _, _ = store.GetGroup(d, g.ID)
	if srcOf(got) != m1.ID {
		t.Errorf("after refused set: price source = %d, want %d untouched", srcOf(got), m1.ID)
	}

	// Explicit clear: NULL again.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithPriceSource(nil)); err != nil {
		t.Fatal(err)
	}
	got, _, _ = store.GetGroup(d, g.ID)
	if srcOf(got) != -1 {
		t.Errorf("after clear: price source = %d, want NULL", srcOf(got))
	}

	// Membership replacement drops the source: NULLed in the same tx — no
	// dangling pointer left for publish to fall back on.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithPriceSource(&m1.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m2.ID, Position: 0},
	}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = store.GetGroup(d, g.ID)
	if srcOf(got) != -1 {
		t.Errorf("after membership replacement: price source = %d, want NULL", srcOf(got))
	}

	// Combined call: members replaced AND source set from the new list.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0},
		{ModelID: m2.ID, Position: 1},
	}, store.WithPriceSource(&m2.ID)); err != nil {
		t.Fatal(err)
	}
	got, _, _ = store.GetGroup(d, g.ID)
	if srcOf(got) != m2.ID {
		t.Errorf("after combined call: price source = %d, want %d", srcOf(got), m2.ID)
	}

	// Combined call with the source outside the new list: refused as a whole
	// (members and source both unchanged — the tx rolled back).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0},
	}, store.WithPriceSource(&m2.ID)); !errors.Is(err, store.ErrPriceSourceNotMember) || !errors.Is(err, store.ErrConflict) {
		t.Errorf("source outside new members: err = %v, want ErrPriceSourceNotMember (wrapping ErrConflict)", err)
	}
	got, members, _ := store.GetGroup(d, g.ID)
	if srcOf(got) != m2.ID || len(members) != 2 {
		t.Errorf("after refused combined call: source = %d, members = %d; want %d/2", srcOf(got), len(members), m2.ID)
	}

	// FK lifecycle: deleting the source model's row clears the pointer
	// (DeleteModel removes the membership rows first, then the model row —
	// the column's ON DELETE SET NULL fires on the row delete).
	if err := store.DeleteModel(d, m2.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _ = store.GetGroup(d, g.ID)
	if srcOf(got) != -1 {
		t.Errorf("after source model deleted: price source = %d, want NULL", srcOf(got))
	}
}

// GroupPriceSourceModel is the billing side's membership-checked source
// lookup (#145): it returns the source with its CURRENT prices, and nothing
// when the group has no source or the source is no longer a member — the
// same belt-and-braces join the publish fold applies, so a dangling source
// can never make the served row bill a price the group no longer publishes.
func TestGroupPriceSourceModel(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b.ID, "alpha-model", "up-a")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b.ID, "beta-model", "up-b")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pooled")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	}, store.WithPriceSource(&m2.ID)); err != nil {
		t.Fatal(err)
	}

	// The happy path resolves the source at its CURRENT price (re-read, not
	// a snapshot): the served row must track source edits like the fold does.
	setPrices(t, d, m2.ID, 300, 600, 30, 60)
	src, err := store.GroupPriceSourceModel(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if src == nil || src.ID != m2.ID || src.PriceIn != 300 {
		t.Fatalf("source = %+v, want m2 at its current price (in=300)", src)
	}

	// A group without a source has nothing to resolve.
	bare, err := store.CreateGroup(d, "nopool")
	if err != nil {
		t.Fatal(err)
	}
	if src, err := store.GroupPriceSourceModel(d, bare.ID); err != nil || src != nil {
		t.Errorf("no source: src = %+v, err = %v, want nil/nil", src, err)
	}

	// The dangling case — membership gone while the pointer survives. This
	// bypasses UpdateGroup on purpose: UpdateGroup NULLs the source in-tx,
	// so the direct DELETE is exactly the future path this join guards
	// against, and the lookup must agree with the publish fold (no source).
	if _, err := d.Exec(`DELETE FROM model_group_members WHERE group_id=? AND model_id=?`,
		g.ID, m2.ID); err != nil {
		t.Fatal(err)
	}
	if src, err := store.GroupPriceSourceModel(d, g.ID); err != nil || src != nil {
		t.Errorf("dangling source: src = %+v, err = %v, want nil/nil — the group no longer publishes that price", src, err)
	}
}
