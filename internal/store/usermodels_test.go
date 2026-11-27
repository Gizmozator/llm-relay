// User model store guards (ticket #36): the owner join-guard (models →
// backends.owner_user_id) must make "not yours" indistinguishable from "does
// not exist" for every verb — including a FOREIGN row carrying an INVALID
// patch, which must still answer ErrNotFound, never a validation error (the
// anti-oracle rule the API layer relies on). Materialized rows never surface
// even if one somehow carried an owner, and a model an admin moves off the
// caller's backend simply leaves their reach.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestUserModelStoreGuards(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/um.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUser(d, "alice", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}

	mineBE, err := store.CreateBackendWithOwner(d, "mine", "http://a:8080", "", &alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirsBE, err := store.CreateBackendWithOwner(d, "theirs", "http://b:8080", "", &bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	hubBE, err := store.CreateBackend(d, "hubbox", "http://c:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	synthBE, err := store.CreateBackendWithOwner(d, "peer-synth", "peer://7", "", &alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := store.CreateModel(d, mineBE.ID, "m1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := store.CreateModel(d, theirsBE.ID, "m2", "m2")
	if err != nil {
		t.Fatal(err)
	}
	hubModel, err := store.CreateModel(d, hubBE.ID, "m3", "m3")
	if err != nil {
		t.Fatal(err)
	}
	synth, err := store.CreateModel(d, synthBE.ID, "m4", "m4")
	if err != nil {
		t.Fatal(err)
	}

	// --- list: exactly the caller's own-backend models, synthetic excluded
	list, err := store.ListModelsByOwner(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("alice list = %+v, want only %d", list, mine.ID)
	}
	bobList, err := store.ListModelsByOwner(d, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobList) != 1 || bobList[0].ID != theirs.ID {
		t.Fatalf("bob list = %+v", bobList)
	}
	if l, _ := store.ListModelsByOwner(d, 4242); len(l) != 0 {
		t.Errorf("unknown user list = %+v, want empty", l)
	}

	// --- read guard: own ok; other's / admin-owned / synthetic / missing → ErrNotFound
	if m, err := store.ModelOwnedBy(d, mine.ID, alice.ID); err != nil || m.ID != mine.ID {
		t.Fatalf("own read: %v %v", m, err)
	}
	for _, tc := range []struct {
		name  string
		id    int64
		owner int64
	}{
		{"other's row", theirs.ID, alice.ID},
		{"own row as other", mine.ID, bob.ID},
		{"admin-owned row", hubModel.ID, alice.ID},
		{"synthetic row", synth.ID, alice.ID},
		{"missing row", 9999, alice.ID},
	} {
		if _, err := store.ModelOwnedBy(d, tc.id, tc.owner); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", tc.name, err)
		}
	}

	// --- update guard: own works
	price := int64(500)
	m, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		Prices: [4]*int64{&price, nil, nil, nil},
	})
	if err != nil || m.PriceIn != 500 {
		t.Fatalf("own price update: %+v %v", m, err)
	}

	// Foreign / synthetic / missing → ErrNotFound, nothing written.
	if _, err := store.UpdateModelPatchOwned(d, theirs.ID, alice.ID, store.ModelPatch{
		Prices: [4]*int64{&price, nil, nil, nil},
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign update: err = %v, want ErrNotFound", err)
	}
	if cur, _ := store.ModelByID(d, theirs.ID); cur.PriceIn != 0 {
		t.Errorf("foreign row was modified: price_in = %d", cur.PriceIn)
	}
	if _, err := store.UpdateModelPatchOwned(d, synth.ID, alice.ID, store.ModelPatch{
		Prices: [4]*int64{&price, nil, nil, nil},
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("synthetic update: err = %v, want ErrNotFound", err)
	}
	if _, err := store.UpdateModelPatchOwned(d, 9999, alice.ID, store.ModelPatch{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing update: err = %v, want ErrNotFound", err)
	}
	// Field-less PATCH on a foreign row also answers ErrNotFound (the guard
	// SELECT runs even when no column is written).
	if _, err := store.UpdateModelPatchOwned(d, theirs.ID, alice.ID, store.ModelPatch{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign field-less patch: err = %v, want ErrNotFound", err)
	}
	// Field-less PATCH on an own row is a no-op re-read.
	if m, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{}); err != nil || m.ID != mine.ID {
		t.Errorf("own field-less patch: %v %v", m, err)
	}

	// --- anti-oracle: a FOREIGN row with an INVALID patch must answer
	// ErrNotFound, never ErrInvalid — the guard runs before any validation.
	badMode := "sideways"
	if _, err := store.UpdateModelPatchOwned(d, theirs.ID, alice.ID, store.ModelPatch{
		FastpassMode: &badMode,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign invalid patch: err = %v, want ErrNotFound", err)
	}
	badVis := "public-ish"
	if _, err := store.UpdateModelPatchOwned(d, synth.ID, alice.ID, store.ModelPatch{
		Visibility: &badVis,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("synthetic invalid patch: err = %v, want ErrNotFound", err)
	}

	// --- platform fields never ride the owned path (defense in depth):
	// refused as ErrInvalid even on an OWN row.
	rename := "stolen-rename"
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		Name: &rename,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("platform name field: err = %v, want ErrInvalid", err)
	}
	bench := 99.0
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		BenchTokPerS: &bench,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("platform bench field: err = %v, want ErrInvalid", err)
	}

	// --- validation of the allowed set still applies on own rows: the #33
	// fast-pass invariants and the visibility enum behave exactly as on the
	// admin path.
	ownerMode := "owner"
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		FastpassMode: &ownerMode,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("fastpass with no gate: err = %v, want ErrInvalid", err)
	}
	conc := int64(2)
	fpLimit := int64(3)
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		FastpassMode: &ownerMode, ConcurrencyLimit: &conc, FastpassLimit: &fpLimit,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("fastpass_limit > concurrency_limit: err = %v, want ErrInvalid", err)
	}
	fpLimit = int64(1)
	if m, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		FastpassMode: &ownerMode, ConcurrencyLimit: &conc, FastpassLimit: &fpLimit,
	}); err != nil || m.FastpassMode != "owner" || m.FastpassLimit != 1 || m.ConcurrencyLimit != 2 {
		t.Fatalf("valid fastpass set: %+v %v", m, err)
	}
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		Visibility: &badVis,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("bad visibility: err = %v, want ErrInvalid", err)
	}

	// --- fed share pair through the owned path: allowlist of a real user
	// persists; an unknown user is refused (ErrNotFound from the allowlist
	// insert — the API pre-checks users so its handler never maps this to a
	// model 404 in practice).
	allow := "allowlist"
	ids := []int64{bob.ID}
	if m, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		FedVisibility: allow, FedUserIDs: &ids,
	}); err != nil || m.FedVisibility != "allowlist" || len(m.FedUserIDs) != 1 || m.FedUserIDs[0] != bob.ID {
		t.Fatalf("fed allowlist set: %+v %v", m, err)
	}
	ghost := []int64{9999}
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		FedVisibility: allow, FedUserIDs: &ghost,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("fed allowlist unknown user: err = %v, want ErrNotFound", err)
	}
	// The refused write left nothing half-applied: the stored pair is intact.
	if cur, _ := store.ModelByID(d, mine.ID); cur.FedVisibility != "allowlist" || len(cur.FedUserIDs) != 1 {
		t.Errorf("refused fed patch damaged the row: %+v", cur)
	}

	// --- a model moved to another backend leaves the caller's reach: the
	// admin reassigns alice's model onto bob's backend, and every user-surface
	// call on it becomes ErrNotFound.
	if _, err := d.Exec(`UPDATE models SET backend_id=? WHERE id=?`, theirsBE.ID, mine.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ModelOwnedBy(d, mine.ID, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("moved model still reachable: %v", err)
	}
	if _, err := store.UpdateModelPatchOwned(d, mine.ID, alice.ID, store.ModelPatch{
		Prices: [4]*int64{&price, nil, nil, nil},
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("moved model still patchable: %v", err)
	}
	if l, _ := store.ListModelsByOwner(d, alice.ID); len(l) != 0 {
		t.Errorf("moved model still listed: %+v", l)
	}
}
