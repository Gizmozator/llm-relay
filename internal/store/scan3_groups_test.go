// Scan-3 store batch (#136), groups: a flag flip and a departure in the
// same PATCH must not publish a model the admin hid by hand and the pool
// never exposed.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

func TestGroupExposeFlipOnDepartureKeepsHidden(t *testing.T) {
	d := migratedDB(t)
	be, err := store.CreateBackend(d, "b", "http://b:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, be.ID, "u1", "keep")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, be.ID, "u2", "departed")
	if err != nil {
		t.Fatal(err)
	}
	// The admin hides both by hand BEFORE they join the plain group —
	// their recorded prev_visibility is 'internal'.
	if _, err := d.Exec(`UPDATE models SET visibility='internal' WHERE id IN (?,?)`, m1.ID, m2.ID); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID}, {ModelID: m2.ID},
	}); err != nil {
		t.Fatal(err)
	}
	// One call: expose_members flips ON and m2 departs. m1 joins the now
	// exposed pool (public is right); m2 was hidden by the plain group and
	// never exposed by a pool — the flip must not un-hide it (#136).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	if v := scan3ModelVis(t, d, m1.ID); v != "public" {
		t.Errorf("kept member visibility = %q, want public (exposed pool)", v)
	}
	if v := scan3ModelVis(t, d, m2.ID); v != "internal" {
		t.Fatalf("departed member visibility = %q, want internal (flag flipped on this call — the pool never exposed it)", v)
	}
	// Control: a departure from an ALREADY-exposed pool still keeps the
	// member public (the #31 rule is untouched).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{}); err != nil {
		t.Fatal(err)
	}
	if v := scan3ModelVis(t, d, m1.ID); v != "public" {
		t.Errorf("departure from exposed pool = %q, want public kept", v)
	}
}

func scan3ModelVis(t *testing.T, d *sql.DB, id int64) string {
	t.Helper()
	var v string
	if err := d.QueryRow(`SELECT visibility FROM models WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
