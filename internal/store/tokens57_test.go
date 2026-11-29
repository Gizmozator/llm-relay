// Token epoch store layer (ticket #57): createUser stamps the epoch, and
// BumpUserTokenEpoch moves it forward for the admin sign-out-all path.
package store_test

import (
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestCreateUserStampsTokenEpoch(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/epoch.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}

	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if u.TokensValidAfter == "" {
		t.Fatal("CreateUser must stamp tokens_valid_after (a live row always carries an epoch)")
	}
	fresh, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.TokensValidAfter != u.TokensValidAfter {
		t.Errorf("re-read epoch %q != insert-time epoch %q", fresh.TokensValidAfter, u.TokensValidAfter)
	}
}

func TestBumpUserTokenEpoch(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/bump.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}

	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Park the epoch in the past so a bump to now() is strictly greater
	// (second precision would make a same-second bump indistinguishable).
	if _, err := d.Exec(`UPDATE users SET tokens_valid_after='2020-01-01T00:00:00Z' WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.BumpUserTokenEpoch(d, u.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.TokensValidAfter <= "2020-01-01T00:00:00Z" {
		t.Errorf("epoch after bump = %q, want > the parked 2020 value", fresh.TokensValidAfter)
	}
	if err := store.BumpUserTokenEpoch(d, 999999); err != store.ErrNotFound {
		t.Errorf("bump unknown user = %v, want ErrNotFound", err)
	}
}

// The revoking writes must move the epoch: password change and role change
// both stamp tokens_valid_after (ticket #57). A display-name-only edit must
// NOT — an unrelated PATCH may not log the user out.
func TestUpdateUserEpochBumps(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/upd.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(d, "carol", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	park := func() {
		if _, err := d.Exec(`UPDATE users SET tokens_valid_after='2020-01-01T00:00:00Z' WHERE id=?`, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	epoch := func() string {
		fresh, err := store.UserByID(d, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return fresh.TokensValidAfter
	}

	park()
	hash := "newhash"
	if _, err := store.UpdateUser(d, u.ID, &hash, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if epoch() <= "2020-01-01T00:00:00Z" {
		t.Error("password change must bump tokens_valid_after")
	}

	park()
	role := "admin"
	if _, err := store.UpdateUser(d, u.ID, nil, nil, &role, nil, nil); err != nil {
		t.Fatal(err)
	}
	if epoch() <= "2020-01-01T00:00:00Z" {
		t.Error("role change must bump tokens_valid_after")
	}

	park()
	name := "Carol"
	if _, err := store.UpdateUser(d, u.ID, nil, nil, nil, &name, nil); err != nil {
		t.Fatal(err)
	}
	if epoch() != "2020-01-01T00:00:00Z" {
		t.Errorf("display-name edit bumped the epoch (%q) — unrelated PATCH must not revoke sessions", epoch())
	}
}
