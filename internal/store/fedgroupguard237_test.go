// Federated-group edit refusal at the STORE layer (ticket #237): a
// materialized (federated=1) group is governed by the frames that carry
// it — spoke groups on a hub, hub groups on a spoke, partner-share groups
// over a peering link all land here — so every field UpdateGroup can
// write (name, enabled, expose_members, membership, price source) is
// provider-owned. A local edit "succeeds" and either gets overwritten by
// the next frame push or, while the sharing relay keeps sending the old
// composition, leaves the row contradicting hub intent (the transient
// expose-members window C.35 measured). UpdateGroup refuses the whole
// edit with ErrFederatedGroupEdit before a single column is written; the
// admin door (AdminUpdateGroup) refuses earlier with the same 400.
//
// The pins here fix the EXACT scope: every one of the five write classes
// is refused on a frozen row and leaves the row byte-identical, while the
// legitimate classes survive — local (federated=0) groups keep every
// edit, a no-op call on a frozen row stays legal (it writes nothing, so
// no policy window opens), and the frame path (UpsertFederatedGroup)
// never routes through the guard. Deterministic: one SQLite fixture per
// test, no sleeps, no goroutines, no network.
package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// groupRow237 is the full observable state of one group row plus its
// membership — everything a refused edit must leave untouched. Member
// lists are joined into strings so the struct stays ==-comparable.
type groupRow237 struct {
	Name         string
	Enabled      int
	Expose       int
	Federated    int
	PriceModelID sql.NullInt64
	Members      string // "modelID:weight:position;…" ordered by position
	MemberVis    string // "modelID:visibility;…" ordered by position
}

func snapshotGroup237(t *testing.T, d *sql.DB, id int64) groupRow237 {
	t.Helper()
	var r groupRow237
	err := d.QueryRow(`SELECT name, enabled, expose_members, federated, price_model_id
		FROM model_groups WHERE id=?`, id).
		Scan(&r.Name, &r.Enabled, &r.Expose, &r.Federated, &r.PriceModelID)
	if err != nil {
		t.Fatalf("snapshot group %d: %v", id, err)
	}
	rows, err := d.Query(`SELECT gm.model_id, gm.weight, gm.position, m.visibility
		FROM model_group_members gm JOIN models m ON m.id=gm.model_id
		WHERE gm.group_id=? ORDER BY gm.position, gm.model_id`, id)
	if err != nil {
		t.Fatalf("snapshot members of %d: %v", id, err)
	}
	defer rows.Close()
	var mems, vis []string
	for rows.Next() {
		var mid, weight, pos int64
		var v string
		if err := rows.Scan(&mid, &weight, &pos, &v); err != nil {
			t.Fatalf("snapshot member row: %v", err)
		}
		mems = append(mems, fmt.Sprintf("%d:%d:%d", mid, weight, pos))
		vis = append(vis, fmt.Sprintf("%d:%s", mid, v))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("snapshot member rows: %v", err)
	}
	r.Members = strings.Join(mems, ";")
	r.MemberVis = strings.Join(vis, ";")
	return r
}

// fedGroupEnv237 seeds the fixture both store pins share: ONE materialized
// group ("fedpool", federated=1, born enabled, two members) written through
// the real frame-path entry point, plus ONE local group ("localpool") with
// two fresh models on an enabled backend as the survivor control, and a
// spare model in no group for the replace-members attempts.
type fedGroupEnv237 struct {
	db      *sql.DB
	fedID   int64
	m1, m2  int64 // members of the fed group
	localID int64
	l1, l2  int64 // members of the local control group
	spare   int64 // a model in NO group, for replace-members attempts
}

func seedFedGroupEnv237(t *testing.T) fedGroupEnv237 {
	t.Helper()
	d := migratedDB(t)
	peerBackend, err := store.CreateBackend(d, "peer237", "http://127.0.0.1:237", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, peerBackend.ID, "up-one", "one")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, peerBackend.ID, "up-two", "two")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFederatedGroup(d, "fedpool", []int64{m1.ID, m2.ID}, []float64{1, 1}); err != nil {
		t.Fatal(err)
	}
	var fedID int64
	if err := d.QueryRow(`SELECT id FROM model_groups WHERE name='fedpool'`).Scan(&fedID); err != nil {
		t.Fatal(err)
	}
	localBackend, err := store.CreateBackend(d, "local237", "http://127.0.0.1:238", "")
	if err != nil {
		t.Fatal(err)
	}
	l1, err := store.CreateModel(d, localBackend.ID, "up-l1", "l-one")
	if err != nil {
		t.Fatal(err)
	}
	l2, err := store.CreateModel(d, localBackend.ID, "up-l2", "l-two")
	if err != nil {
		t.Fatal(err)
	}
	spare, err := store.CreateModel(d, localBackend.ID, "up-spare", "spare")
	if err != nil {
		t.Fatal(err)
	}
	lg, err := store.CreateGroup(d, "localpool")
	if err != nil {
		t.Fatal(err)
	}
	return fedGroupEnv237{db: d, fedID: fedID, m1: m1.ID, m2: m2.ID,
		localID: lg.ID, l1: l1.ID, l2: l2.ID, spare: spare.ID}
}

// Every provider-owned write class is refused on a federated=1 row with
// ErrFederatedGroupEdit, and the refusal leaves the row byte-identical —
// name, enabled, expose_members, membership (including the empty-list
// clear) and the price source alike. RED on the pristine base: the guard
// does not exist yet, so each call succeeds and mutates the row.
func TestUpdateGroupRefusesEveryProviderOwnedEditOnFederatedRow(t *testing.T) {
	e := seedFedGroupEnv237(t)
	d := e.db

	cases := []struct {
		name string
		call func() (*store.Group, error)
	}{
		{"rename", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, ptr("hijacked"), nil, nil)
		}},
		{"disable", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, nil, ptr(false), nil)
		}},
		{"enable-echo", func() (*store.Group, error) {
			// Born enabled: even a true-echo mention is a provider-owned
			// edit attempt (the model freeze refuses {"enabled":true} too).
			return store.UpdateGroup(d, e.fedID, nil, ptr(true), nil)
		}},
		{"expose-members-on", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, nil, nil, nil, store.WithExposeMembers(true))
		}},
		{"replace-members", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, nil, nil,
				[]store.GroupMemberInput{{ModelID: e.spare, Weight: 1, Position: 0}})
		}},
		{"clear-members", func() (*store.Group, error) {
			// An empty NON-NIL slice is a wholesale clear — a write.
			return store.UpdateGroup(d, e.fedID, nil, nil, []store.GroupMemberInput{})
		}},
		{"set-price-source", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, nil, nil, nil, store.WithPriceSource(&e.m1))
		}},
		{"clear-price-source", func() (*store.Group, error) {
			return store.UpdateGroup(d, e.fedID, nil, nil, nil, store.WithPriceSource(nil))
		}},
	}
	for _, c := range cases {
		before := snapshotGroup237(t, d, e.fedID)
		got, err := c.call()
		if !errors.Is(err, store.ErrFederatedGroupEdit) {
			t.Errorf("%s: err = %v (group %+v), want ErrFederatedGroupEdit", c.name, err, got)
			continue
		}
		after := snapshotGroup237(t, d, e.fedID)
		if before != after {
			t.Errorf("%s: refused edit still changed the row:\n before %+v\n after  %+v", c.name, before, after)
		}
	}
}

// A call that mentions NO field writes nothing and stays legal on a frozen
// row: the refusal guards the provider-owned WRITE classes, not the row's
// existence. Over-refusing a no-op would be a defect (the census fence).
// GREEN on the pristine base by design — this leg's job is to kill the
// over-broad mutant (guard fires on federated=1 unconditionally).
func TestUpdateGroupGuardSparesNoOpCallsOnFederatedRows(t *testing.T) {
	e := seedFedGroupEnv237(t)
	d := e.db
	before := snapshotGroup237(t, d, e.fedID)

	got, err := store.UpdateGroup(d, e.fedID, nil, nil, nil)
	if err != nil {
		t.Fatalf("no-op call on a federated group = %v, want nil (no field mentioned, nothing written)", err)
	}
	if got == nil || got.ID != e.fedID {
		t.Fatalf("no-op call returned %+v, want the unchanged group", got)
	}
	if !got.Federated || !got.Enabled || got.Name != "fedpool" {
		t.Errorf("no-op call read back %+v, want the seeded federated group", got)
	}
	after := snapshotGroup237(t, d, e.fedID)
	if before != after {
		t.Errorf("no-op call changed the row:\n before %+v\n after  %+v", before, after)
	}
}

// The guard's fence on the legitimate side: LOCAL (federated=0) groups
// keep every edit class, and the frame path (UpsertFederatedGroup — the
// only writer materialization uses) still governs a frozen row after the
// guard ships. GREEN on the pristine base by design; these legs kill the
// misplaced-guard mutant (guard applied to the frame path instead of /
// in addition to the admin door).
func TestUpdateGroupGuardSparesLocalGroupsAndTheFramePath(t *testing.T) {
	e := seedFedGroupEnv237(t)
	d := e.db

	// (a) Local group: every edit class the frozen row refuses still works.
	if _, err := store.UpdateGroup(d, e.localID, ptr("localpool-renamed"), nil,
		[]store.GroupMemberInput{{ModelID: e.l1, Weight: 1, Position: 0}, {ModelID: e.l2, Weight: 2, Position: 1}}); err != nil {
		t.Fatalf("local group seed edit: %v", err)
	}
	if _, err := store.UpdateGroup(d, e.localID, nil, ptr(true), nil, store.WithExposeMembers(true)); err != nil {
		t.Fatalf("local enable+expose edit: %v", err)
	}
	if _, err := store.UpdateGroup(d, e.localID, nil, nil, nil, store.WithPriceSource(&e.l1)); err != nil {
		t.Fatalf("local price-source edit: %v", err)
	}
	local, members, err := store.GetGroup(d, e.localID)
	if err != nil {
		t.Fatal(err)
	}
	if local.Name != "localpool-renamed" || !local.Enabled || !local.ExposeMembers ||
		local.Federated || local.PriceModelID == nil || *local.PriceModelID != e.l1 || len(members) != 2 {
		t.Errorf("local group after edits = %+v members %+v, want the renamed/enabled/exposed pool with price source", local, members)
	}
	// And back down again: expose off, price cleared, membership replaced.
	if _, err := store.UpdateGroup(d, e.localID, nil, ptr(false), nil,
		store.WithExposeMembers(false), store.WithPriceSource(nil)); err != nil {
		t.Fatalf("local revert edit: %v", err)
	}
	local, _, err = store.GetGroup(d, e.localID)
	if err != nil {
		t.Fatal(err)
	}
	if local.Enabled || local.ExposeMembers || local.PriceModelID != nil {
		t.Errorf("local group after revert = %+v, want disabled, unexposed, no price source", local)
	}

	// (b) Frame path: a re-push with a changed composition still governs
	// the frozen row — the guard lives in the admin door only.
	if err := store.UpsertFederatedGroup(d, "fedpool", []int64{e.m1}, []float64{3}); err != nil {
		t.Fatalf("frame re-push after the guard: %v", err)
	}
	fed := snapshotGroup237(t, d, e.fedID)
	if fed.Members != fmt.Sprintf("%d:3:0", e.m1) {
		t.Errorf("fed group members after re-push = %q, want exactly one member at weight 3", fed.Members)
	}
	if fed.Name != "fedpool" || fed.Enabled != 1 || fed.Federated != 1 {
		t.Errorf("fed group header after re-push = %+v, want the frame's row unchanged in shape", fed)
	}
}
