// Self-service backend store guards (ticket #35): the owner join-guard must
// make "not yours" indistinguishable from "does not exist" for every verb,
// and synthetic rows must never surface through the user surface even if one
// somehow carried an owner.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestUserBackendStoreGuards(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/ub.db")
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

	mine, err := store.CreateBackendWithOwner(d, "mine", "http://a:8080", "k", &alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := store.CreateBackendWithOwner(d, "theirs", "http://b:8080", "", &bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	unowned, err := store.CreateBackend(d, "hubbox", "http://c:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	// A synthetic row with an owner forced in: the materializer never does
	// this, but the guard must hold even if it did (defence-in-depth).
	synth, err := store.CreateBackendWithOwner(d, "peer-synth", "peer://7", "", &alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	// --- list: exactly alice's own non-synthetic rows
	list, err := store.ListBackendsByOwner(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("alice list = %+v, want only %d", list, mine.ID)
	}
	if list[0].ModelCount != 0 {
		t.Errorf("model count = %d, want 0", list[0].ModelCount)
	}
	if list[0].APIKey != "k" {
		t.Errorf("own row must carry the stored key for the probe flow")
	}
	bobList, err := store.ListBackendsByOwner(d, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobList) != 1 || bobList[0].ID != theirs.ID {
		t.Fatalf("bob list = %+v", bobList)
	}

	// --- count: cap input excludes synthetic and foreign rows
	if n, _ := store.CountBackendsByOwner(d, alice.ID); n != 1 {
		t.Errorf("alice count = %d, want 1 (synthetic excluded)", n)
	}
	if n, _ := store.CountBackendsByOwner(d, unowned.ID); n != 0 {
		t.Errorf("unrelated user count = %d, want 0", n)
	}

	// --- BackendOwnedBy: own ok; other's, unowned, synthetic, missing → ErrNotFound
	if b, err := store.BackendOwnedBy(d, mine.ID, alice.ID); err != nil || b.ID != mine.ID {
		t.Fatalf("own read: %v %v", b, err)
	}
	for _, tc := range []struct {
		name  string
		id    int64
		owner int64
	}{
		{"other's row", theirs.ID, alice.ID},
		{"own row as other", mine.ID, bob.ID},
		{"unowned row", unowned.ID, alice.ID},
		{"synthetic row", synth.ID, alice.ID},
		{"missing row", 9999, alice.ID},
	} {
		if _, err := store.BackendOwnedBy(d, tc.id, tc.owner); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", tc.name, err)
		}
	}

	// --- update guard: own works, foreign/synthetic/missing refuse and write nothing
	name := "renamed"
	b, err := store.UpdateBackendOwned(d, mine.ID, alice.ID, &name, nil, nil, nil)
	if err != nil || b.Name != "renamed" {
		t.Fatalf("own update: %v %v", b, err)
	}
	if _, err := store.UpdateBackendOwned(d, theirs.ID, alice.ID, &name, nil, nil, nil); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign update: err = %v, want ErrNotFound", err)
	}
	if cur, _ := store.BackendByID(d, theirs.ID); cur.Name != "theirs" {
		t.Errorf("foreign row was modified: %s", cur.Name)
	}
	if _, err := store.UpdateBackendOwned(d, synth.ID, alice.ID, &name, nil, nil, nil); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("synthetic update: err = %v, want ErrNotFound", err)
	}
	// Field-less PATCH on a foreign row must also answer ErrNotFound (the
	// guard SELECT runs even when no column is written).
	if _, err := store.UpdateBackendOwned(d, theirs.ID, alice.ID, nil, nil, nil, nil); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign field-less patch: err = %v, want ErrNotFound", err)
	}
	// Field-less PATCH on an own row is a no-op re-read.
	if b, err := store.UpdateBackendOwned(d, mine.ID, alice.ID, nil, nil, nil, nil); err != nil || b.ID != mine.ID {
		t.Errorf("own field-less patch: %v %v", b, err)
	}
	// base_url trim + api_key clear through the guarded path.
	url := "http://a:9090/"
	key := ""
	if b, err := store.UpdateBackendOwned(d, mine.ID, alice.ID, nil, &url, &key, nil); err != nil ||
		b.BaseURL != "http://a:9090" || b.HasKey {
		t.Errorf("url/key update: %+v %v", b, err)
	}

	// --- delete guard
	if err := store.DeleteBackendOwned(d, theirs.ID, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign delete: err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteBackendOwned(d, synth.ID, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("synthetic delete: err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteBackendOwned(d, 9999, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing delete: err = %v, want ErrNotFound", err)
	}
	// A backend with catalog models is refused (409-class) — the owner guard
	// passes and the catalog check refuses.
	m, err := store.CreateModel(d, mine.ID, "m1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackendOwned(d, mine.ID, alice.ID); !errors.Is(err, store.ErrConflict) {
		t.Errorf("delete with models: err = %v, want ErrConflict", err)
	}
	// A FOREIGN backend that has catalog models must still answer
	// ErrNotFound: if the count ran before the guard, the 409 would be an
	// existence+has-models oracle for id enumeration (review round).
	if _, err := store.CreateModel(d, theirs.ID, "m2", "m2"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackendOwned(d, theirs.ID, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign delete with models: err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteModel(d, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackendOwned(d, mine.ID, alice.ID); err != nil {
		t.Fatalf("own delete: %v", err)
	}
	if _, err := store.BackendByID(d, mine.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("row survived delete")
	}
}
