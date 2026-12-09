// #233 — the rename path's visibility-shadow defect. UpdateGroup's ownership
// checks (the rename arm and the serving post-condition) share ONE exemption
// set; the old law took EVERY departed member id unconditionally, so one call
// that renamed a group onto a member's name AND dropped that member passed:
// the departure restored the row to its recorded pre-join visibility (usually
// 'public'), the guard then skipped it as "this call's own flip", and the
// commit left an enabled, eligible group shadowing a public same-name model —
// the exact state "External public same-name rows ... still block" documents
// as refused, and the state ListPublicCatalog realizes by dropping the model
// entry under an advertised group name. The corrected law: a departure is
// exempt only while the restore leaves it NON-public — final visibility, not
// the recorded pre-join value, and not the bare fact of departure.
//
// ErrExists from the guard surfaces as HTTP 409 "group name taken"
// (api writeGroupErr), which is the ticket's "409" contract at the wire.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/store"
)

// TestRenameOntoDepartedPublicBlocked is the ticket's fail-first pin: a public
// model's name becomes the group's new name in the same call that removes the
// model from the group. On main the call succeeds (the defect); it must
// refuse with ErrExists and leave the database untouched.
func TestRenameOntoDepartedPublicBlocked(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b1.ID, "u1", "qwen3-coder")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b2.ID, "u2", "qwen3-coder")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptr(true), []store.GroupMemberInput{
		{ModelID: m1.ID, Weight: 1}, {ModelID: m2.ID, Weight: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// One call: rename onto the departing member's name AND drop it. The
	// departure restores m1 to its recorded pre-join 'public', leaving an
	// enabled, eligible group named "qwen3-coder" over a public model of the
	// same name. Must refuse.
	_, err = store.UpdateGroup(d, g.ID, ptr("qwen3-coder"), nil,
		[]store.GroupMemberInput{{ModelID: m2.ID, Weight: 1}})
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("rename onto departed-public carrier: err = %v, want ErrExists (409)", err)
	}
	// The refusal is atomic: nothing from the rejected call persists.
	got, members, err := store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "pool" {
		t.Errorf("group name after refusal = %q, want %q (rollback leaked the rename)", got.Name, "pool")
	}
	if len(members) != 2 {
		t.Errorf("member count after refusal = %d, want 2 (rollback leaked the membership edit)", len(members))
	}
	if v := scan3ModelVis(t, d, m1.ID); v != "internal" {
		t.Errorf("carrier visibility after refusal = %q, want internal (rollback leaked the restore)", v)
	}
}

// TestServingTransitionOverRestoredPublicBlocked pins the SECOND consumer of
// the exemption set: the serving post-condition. No rename here — the group
// already carries the model's name (legal: an empty group reserves nothing).
// Enabling and dropping the namesake in one call transitions the group into
// SERVING over a row the departure just restored to 'public'; the post-condition
// must refuse identically to the rename arm.
func TestServingTransitionOverRestoredPublicBlocked(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "carrier")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b.ID, "u1", "carrier")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b.ID, "u2", "keeper")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Weight: 1}, {ModelID: m2.ID, Weight: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// One call: enable + drop the namesake. The departure restores m1 to
	// 'public'; the group would begin serving under a name a public model
	// still claims. Must refuse.
	_, err = store.UpdateGroup(d, g.ID, nil, ptr(true),
		[]store.GroupMemberInput{{ModelID: m2.ID, Weight: 1}})
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("enable over restored-public namesake: err = %v, want ErrExists (409)", err)
	}
	got, _, err := store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled {
		t.Errorf("group enabled after refusal (rollback leaked the enable)")
	}
}

// TestExposePoolDeparturePublicRecordInternalBlocks pins that the exemption
// follows the FINAL visibility, not the recorded pre-join value: under #136 a
// departure from an ALREADY-exposed pool stays PUBLIC even when its record is
// 'internal' (the admin had hidden the row by hand before it joined). Such a
// departure is an external public claim and must block the rename.
func TestExposePoolDeparturePublicRecordInternalBlocks(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "u", "shadowme")
	if err != nil {
		t.Fatal(err)
	}
	// Hidden by hand BEFORE the join: the recorded pre-join visibility is
	// 'internal' although the pool's exposure rule keeps the row public.
	if _, err := d.Exec(`UPDATE models SET visibility='internal' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "grp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m.ID, Weight: 1},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	if v := scan3ModelVis(t, d, m.ID); v != "public" {
		t.Fatalf("exposed member visibility = %q, want public", v)
	}
	// One call: rename onto the member's name AND drop it. #136 keeps the
	// row public despite the internal RECORD — final visibility is what the
	// guard must consult, so the rename must refuse.
	_, err = store.UpdateGroup(d, g.ID, ptr("shadowme"), nil, []store.GroupMemberInput{})
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("rename onto #136-public departure with internal record: err = %v, want ErrExists (409)", err)
	}
}

// TestDepartedHiddenRestoreStillRenames is the over-tightening control: a
// departure whose restore puts back 'internal' (the admin had hidden the row
// before the join) leaves no public claim on the name, so the rename must
// still pass. The fix narrows the exemption; it must not turn every rename
// with a departure into a refusal.
func TestDepartedHiddenRestoreStillRenames(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "u1", "hideme")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateModel(d, b.ID, "u2", "keeper")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET visibility='internal' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "grp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m.ID, Weight: 1}, {ModelID: k.ID, Weight: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// Rename onto the departing member's name: the restore puts 'internal'
	// back — no public row claims the name — so the rename passes.
	if _, err := store.UpdateGroup(d, g.ID, ptr("hideme"), nil,
		[]store.GroupMemberInput{{ModelID: k.ID, Weight: 1}}); err != nil {
		t.Fatalf("rename onto departed-hidden carrier: %v", err)
	}
	got, _, err := store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "hideme" {
		t.Errorf("group name = %q, want %q", got.Name, "hideme")
	}
	if v := scan3ModelVis(t, d, m.ID); v != "internal" {
		t.Errorf("departed carrier visibility = %q, want internal (restore must honour the record)", v)
	}
}

// TestCurrentExposedMemberNeverWedgesEnable is the second control, pinning
// the CURRENT-member exemption law the fix must not disturb: an exposed pool
// enabled over its own member publicly carrying the pool's name must not
// wedge — counting the group's own row would refuse the enable path (the
// documented rationale for exempting current members at all).
func TestCurrentExposedMemberNeverWedgesEnable(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "dupname")
	if err != nil {
		t.Fatal(err)
	}
	// Allowed while the group is empty (an empty group reserves nothing);
	// the join then exposes the member under the pool's own name.
	m, err := store.CreateModel(d, b.ID, "u", "dupname")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptr(true), []store.GroupMemberInput{
		{ModelID: m.ID, Weight: 1},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatalf("enable over own exposed member: %v", err)
	}
}
