// Membership capacity declaration (#219): a SPOKE refuses a membership
// write that JOINS a model which never declared its concurrency_limit, so
// the group's published capacity sum (#216) is well-defined by construction
// instead of silently under-reporting an undeclared pool. Two boundaries
// are pinned here: the refusal is role-scoped (hub/standalone do not
// enforce — the sum is a spoke-publish artifact) and fresh-join-scoped
// (members a legacy group already held stay grandfathered, so editing a
// legacy group keeps working). The refusal lives inside UpdateGroup's
// transaction: a refused edit rolls the wholesale replace back whole,
// exactly like the #24 guard beside it.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/store"
)

func TestSpokeJoinRequiresDeclaredConcurrency(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) int64 {
		t.Helper()
		m, err := store.CreateModel(d, b.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	undeclared := mk("m-unset")
	join := func(ids ...int64) error {
		members := make([]store.GroupMemberInput, 0, len(ids))
		for i, id := range ids {
			members = append(members, store.GroupMemberInput{ModelID: id, Position: i})
		}
		_, err := store.UpdateGroup(d, g.ID, nil, nil, members)
		return err
	}

	// Joining a model that never stated a limit is refused — both the
	// specific sentinel and the general clash it wraps, like its neighbours.
	if err := join(undeclared); !errors.Is(err, store.ErrUnsetMemberConcurrency) || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("join with concurrency_limit unset = %v, want ErrUnsetMemberConcurrency (wrapping ErrConflict)", err)
	}
	// Atomicity: the refusal rolled the wholesale replace back whole — the
	// group holds no members, the same pin the #24 guard's refusals carry.
	if _, members, _ := store.GetGroup(d, g.ID); len(members) != 0 {
		t.Errorf("refused join left %d members, want rollback to 0", len(members))
	}

	// Declaring the limit makes the same join succeed.
	if _, err := store.UpdateModelPatch(d, undeclared, store.ModelPatch{ConcurrencyLimit: fn(4)}); err != nil {
		t.Fatal(err)
	}
	if err := join(undeclared); err != nil {
		t.Fatalf("join after declaring the limit = %v, want nil", err)
	}

	// The rule binds every FRESH member of a replacement list, not just
	// single joins: a second undeclared member blocks the whole write, and
	// the member that was already in survives the rollback.
	other := mk("m-unset-2")
	if err := join(undeclared, other); !errors.Is(err, store.ErrUnsetMemberConcurrency) {
		t.Fatalf("replacement naming an undeclared fresh member = %v, want ErrUnsetMemberConcurrency", err)
	}
	_, members, _ := store.GetGroup(d, g.ID)
	if len(members) != 1 || members[0].ModelID != undeclared {
		t.Errorf("refused replacement left %d members %v, want just the pre-existing member", len(members), members)
	}
	// The same replacement passes once the fresh member declares too.
	if _, err := store.UpdateModelPatch(d, other, store.ModelPatch{ConcurrencyLimit: fn(8)}); err != nil {
		t.Fatal(err)
	}
	if err := join(undeclared, other); err != nil {
		t.Fatalf("replacement after both declared = %v, want nil", err)
	}

	// A declaration can be un-stated again, and it cannot launder a REJOIN:
	// a member that leaves the group is a stranger when it comes back, so
	// legacy zeros cannot hide behind a former membership.
	if _, err := store.UpdateModelPatch(d, other, store.ModelPatch{ConcurrencyLimit: fn(0)}); err != nil {
		t.Fatal(err)
	}
	if err := join(undeclared); err != nil {
		t.Fatalf("drop-one replacement = %v, want nil", err)
	}
	if err := join(undeclared, other); !errors.Is(err, store.ErrUnsetMemberConcurrency) {
		t.Fatalf("rejoining an undeclared former member = %v, want ErrUnsetMemberConcurrency", err)
	}

	// Atomicity with a MID-LIST refusal: the wholesale replace inserts
	// member-by-member INSIDE the transaction, so a fresh member named
	// before the offender is already inserted when the refusal fires —
	// only the rollback keeps it invisible. The group must keep its
	// ORIGINAL membership, not the partial replacement.
	g2, err := store.CreateGroup(d, "pool2")
	if err != nil {
		t.Fatal(err)
	}
	mkDeclared := func(name string, limit int64) int64 {
		t.Helper()
		id := mk(name)
		if _, err := store.UpdateModelPatch(d, id, store.ModelPatch{ConcurrencyLimit: fn(limit)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	base := mkDeclared("m-base", 4)
	part := mkDeclared("m-partial", 4)
	bad := mk("m-bad-unset")
	rep := func(gid int64, ids ...int64) error {
		members := make([]store.GroupMemberInput, 0, len(ids))
		for i, id := range ids {
			members = append(members, store.GroupMemberInput{ModelID: id, Position: i})
		}
		_, err := store.UpdateGroup(d, gid, nil, nil, members)
		return err
	}
	if err := rep(g2.ID, base); err != nil {
		t.Fatal(err)
	}
	if err := rep(g2.ID, part, bad); !errors.Is(err, store.ErrUnsetMemberConcurrency) {
		t.Fatalf("mid-list refusal = %v, want ErrUnsetMemberConcurrency", err)
	}
	_, got, _ := store.GetGroup(d, g2.ID)
	if len(got) != 1 || got[0].ModelID != base {
		t.Errorf("mid-list refusal left members %v, want the original [%d] rolled back whole", got, base)
	}
}

// TestLegacyGroupEditsDoNotDemandDeclarations pins the carve-out behind the
// refusal AND its scope. A group built before the rule (or inherited by a
// role switch) keeps its undeclared members, and membership-shaped edits
// that name ONLY members the group already holds — a weight tweak, a
// removal — still pass without anyone declaring anything: members is a FULL
// replacement list, so judging every named member would make even a weight
// edit demand a declaration for the whole legacy set. The door judges FRESH
// joins. The scope half: hub and standalone roles do not enforce at all —
// the consumed number, the published capacity sum, is a spoke-publish
// artifact, and elsewhere the column is per-row admission config.
func TestLegacyGroupEditsDoNotDemandDeclarations(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "legacy-up", "legacy-m")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	join := func(weight float64, ids ...int64) error {
		members := make([]store.GroupMemberInput, 0, len(ids))
		for i, id := range ids {
			members = append(members, store.GroupMemberInput{ModelID: id, Weight: weight, Position: i})
		}
		_, err := store.UpdateGroup(d, g.ID, nil, nil, members)
		return err
	}

	// Built standalone (no role key): the undeclared join passes — the
	// enforcement is spoke-only.
	if err := join(1, m.ID); err != nil {
		t.Fatalf("standalone join of an undeclared model = %v, want nil", err)
	}
	// Hub role: still no demand at the group door.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
	if err := join(2, m.ID); err != nil {
		t.Fatalf("hub replacement of an undeclared member = %v, want nil", err)
	}
	if _, members, _ := store.GetGroup(d, g.ID); len(members) != 1 || members[0].Weight != 2 {
		t.Fatalf("hub replacement did not land: %v", members)
	}

	// Now the role becomes spoke — the legacy shape the guard must not
	// punish: the same member set, edited, keeps working with no
	// declaration anywhere.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	if err := join(3, m.ID); err != nil {
		t.Fatalf("spoke weight edit of a legacy member = %v, want nil", err)
	}
	if _, members, _ := store.GetGroup(d, g.ID); len(members) != 1 || members[0].Weight != 3 {
		t.Fatalf("legacy weight edit did not land: %v", members)
	}

	// Removal is a departure, not a join: always allowed.
	if err := join(0); err != nil {
		t.Fatalf("spoke removal of a legacy member = %v, want nil", err)
	}
	// And a fresh undeclared joiner is refused even in this legacy group —
	// the door never forgets, it only grandfathers what it already held.
	fresh, err := store.CreateModel(d, b.ID, "fresh-up", "fresh-m")
	if err != nil {
		t.Fatal(err)
	}
	if err := join(1, fresh.ID); !errors.Is(err, store.ErrUnsetMemberConcurrency) {
		t.Fatalf("spoke join of a fresh undeclared model = %v, want ErrUnsetMemberConcurrency", err)
	}
}
