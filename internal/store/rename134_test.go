// Username rename at the store layer (#134): collision → ErrExists with
// login-identical (case-sensitive) matching, the original name preserved
// across every later rename, and the token epoch untouched — a rename
// revokes no session and invalidates no API key.
package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func renameDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/rename.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRenameUserStoresOriginalAndPreservesAcrossRenames(t *testing.T) {
	d := renameDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := store.RenameUser(d, u.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Username != "bob" {
		t.Errorf("username = %q, want bob", fresh.Username)
	}
	if fresh.PreviousUsername == nil || *fresh.PreviousUsername != "alice" {
		t.Errorf("previous_username = %v, want alice (first rename stamps the original)", fresh.PreviousUsername)
	}
	// Second rename: the ORIGINAL survives — later renames never rewrite it.
	fresh, err = store.RenameUser(d, u.ID, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Username != "carol" {
		t.Errorf("username = %q, want carol", fresh.Username)
	}
	if fresh.PreviousUsername == nil || *fresh.PreviousUsername != "alice" {
		t.Errorf("previous_username = %v after a second rename, want alice (original preserved)", fresh.PreviousUsername)
	}
	// A never-renamed account carries no previous name at all.
	other, err := store.CreateUser(d, "dave", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if other.PreviousUsername != nil {
		t.Errorf("fresh account previous_username = %v, want nil", other.PreviousUsername)
	}
}

func TestRenameUserCollision(t *testing.T) {
	d := renameDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RenameUser(d, bob.ID, "alice"); !errors.Is(err, store.ErrExists) {
		t.Errorf("rename onto a taken name = %v, want ErrExists (same sentinel create returns)", err)
	}
	// The refused rename changed nothing.
	fresh, err := store.UserByID(d, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Username != "bob" || fresh.PreviousUsername != nil {
		t.Errorf("refused rename left %q / prev=%v, want bob / nil", fresh.Username, fresh.PreviousUsername)
	}
	// Renaming to the account's OWN current name is a no-op, not a
	// collision — and must not stamp previous_username with itself.
	fresh, err = store.RenameUser(d, alice.ID, "alice")
	if err != nil {
		t.Fatalf("rename to own name = %v, want no-op", err)
	}
	if fresh.PreviousUsername != nil {
		t.Errorf("self-rename stamped previous_username = %v, want nil", fresh.PreviousUsername)
	}
}

// The collision check must agree with LOGIN lookup semantics: UserByName
// resolves with a plain `username=?` (SQLite's default BINARY collation —
// case-sensitive), so "Alice" and "alice" are two distinct accounts at the
// login door and the UNIQUE index agrees. A rename onto a CASE VARIANT of
// an existing name is therefore legal, and login resolves the new name to
// the renamed account, never to the case-variant neighbour.
func TestRenameUserCaseVariantMatchesLoginSemantics(t *testing.T) {
	d := renameDB(t)
	if _, err := store.CreateUser(d, "casey", "", "hash", "user"); err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Exact match (same collation as login) → collision.
	if _, err := store.RenameUser(d, bob.ID, "casey"); !errors.Is(err, store.ErrExists) {
		t.Errorf("exact-name rename = %v, want ErrExists", err)
	}
	// Case variant → legal: login("Casey") can never reach "casey".
	fresh, err := store.RenameUser(d, bob.ID, "Casey")
	if err != nil {
		t.Fatalf("case-variant rename = %v, want success (login lookup is case-sensitive)", err)
	}
	if fresh.Username != "Casey" {
		t.Errorf("username = %q, want Casey", fresh.Username)
	}
	// Login resolution agrees: UserByName("Casey") finds the renamed
	// account, UserByName("casey") still finds the original.
	renamed, _, err := store.UserByName(d, "Casey")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.ID != bob.ID {
		t.Errorf("UserByName(Casey) = %d, want the renamed account %d", renamed.ID, bob.ID)
	}
	orig, _, err := store.UserByName(d, "casey")
	if err != nil {
		t.Fatal(err)
	}
	if orig.ID == bob.ID {
		t.Error("UserByName(casey) resolved to the renamed account — lookup collation changed under #134")
	}
}

// A rename must not touch the token epoch or the password stamp: existing
// dashboard JWTs and API keys keep working across a rename (#134).
func TestRenameUserLeavesTokenEpochUntouched(t *testing.T) {
	d := renameDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Park the epoch and pass stamp in the past so any write to now() shows.
	if _, err := d.Exec(`UPDATE users SET tokens_valid_after='2020-01-01T00:00:00Z', pass_changed_at='2020-01-01T00:00:00Z' WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RenameUser(d, u.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.TokensValidAfter != "2020-01-01T00:00:00Z" {
		t.Errorf("tokens_valid_after = %q after rename, want the parked epoch (a rename revokes nothing)", fresh.TokensValidAfter)
	}
	if fresh.PassChangedAt != "2020-01-01T00:00:00Z" {
		t.Errorf("pass_changed_at = %q after rename, want the parked stamp", fresh.PassChangedAt)
	}
}

func TestRenameUserUnknownID(t *testing.T) {
	d := renameDB(t)
	if _, err := store.RenameUser(d, 999, "ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rename unknown id = %v, want ErrNotFound", err)
	}
}

// Review #134 (non-blocking 1+2): a combined PATCH must be all-or-nothing.
// The rename rides UpdateUser's tx, so a guard that fires later (the
// last-admin rule) refuses the WHOLE write — the username never moves.
func TestUpdateUserWithUsernameLastAdminRefusesRenameToo(t *testing.T) {
	d := renameDB(t)
	a, err := store.CreateUser(d, "soleadmin", "", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	role := "user"
	disp := "renamed anyway?"
	_, err = store.UpdateUserWithUsername(d, a.ID, strptr("newadmin"), nil, nil, &role, &disp, nil)
	if !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("combined rename+demote = %v, want ErrLastAdmin", err)
	}
	fresh, err := store.UserByID(d, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Username != "soleadmin" {
		t.Errorf("username = %q after refused PATCH, want soleadmin (nothing may land)", fresh.Username)
	}
	if fresh.DisplayName != "" {
		t.Errorf("display_name = %q after refused PATCH, want empty (nothing may land)", fresh.DisplayName)
	}
}

// Same contract for a collision: the ErrExists answer must leave the other
// fields in the same PATCH untouched.
func TestUpdateUserWithUsernameCollisionRefusesOtherFields(t *testing.T) {
	d := renameDB(t)
	a, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(d, "bob", "", "hash", "user"); err != nil {
		t.Fatal(err)
	}
	disp := "sneaked through"
	_, err = store.UpdateUserWithUsername(d, a.ID, strptr("bob"), nil, nil, nil, &disp, nil)
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("rename onto a taken name = %v, want ErrExists", err)
	}
	fresh, err := store.UserByID(d, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.DisplayName != "" {
		t.Errorf("display_name = %q after refused PATCH, want empty (nothing may land)", fresh.DisplayName)
	}
}
