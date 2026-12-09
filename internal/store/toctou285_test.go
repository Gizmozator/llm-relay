// #285 — the two writer statements #250 left out of its scope, folded the
// same way. Both anchors verified a precondition on one pooled connection
// and then wrote on another (neither opens a tx; the pool is 4 connections;
// FK enforcement is ON via the DSN): a user deleted mid-window made
// CreateBackendWithOwner raise a raw FK violation (isUniqueErr excludes the
// 787 extended code — 787&0xff=19 is the constraint family, not unique) and
// SetBackendOwner raise the same raw violation through an Exec with no
// classification at all — a 500 at the admin doors where the contract
// (api-contract.md:142/:145) answers 400.
//
// These pins reproduce BOTH interleavings DETERMINISTICALLY on the #250
// harness (toctou250_test.go: the wrapping driver fires the concurrent
// mutate on a SEPARATE handle immediately BEFORE delegating the target
// write statement; production pragma DSN mirrored; no sleeps, no timing
// budget — #268 law; the "hook fired" assertion makes a bypassed wrapper
// fail LOUD instead of passing vacuously).
//
// Pre-fix the race arms die on the uncontrolled outcome (raw FK error
// instead of the documented ErrInvalid); the contract/control arms pass
// pre-fix BY DESIGN — they pin the semantics the folded guard must preserve,
// including the vanished-row ErrNotFound split SetBackendOwner owes even
// through the fold.
package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// ownerCol reads back a backend's owner_user_id as a nullable int — the
// race arms assert the refused write left the row untouched.
func ownerCol(t *testing.T, db *sql.DB, id int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	if err := db.QueryRow(`SELECT owner_user_id FROM backends WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestCreateBackendWithOwnerGuardLivesInsideTheInsert pins the #285 window
// 1: the owner-existence guard must ride the create INSERT itself, so a
// user deleted between the pre-check and the write can only ever produce
// the documented ErrInvalid (400 at AdminCreateBackend) — never a raw FK
// violation (500 via the handler's default arm).
func TestCreateBackendWithOwnerGuardLivesInsideTheInsert(t *testing.T) {
	main, inj := toctouHarness(t)

	// Contract arm (green pre-fix BY DESIGN): an owner that never existed
	// is ErrInvalid with the documented message.
	ghostID := int64(424242)
	_, err := store.CreateBackendWithOwner(main, "ghost", "http://ghost.invalid", "", &ghostID)
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("unknown owner = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "owner user does not exist") {
		t.Fatal("unknown-owner refusal lost its documented message")
	}

	// Control arms (green pre-fix BY DESIGN): the fold must not block a
	// legitimate write — ownerless and living-owner creates both succeed.
	if _, err := store.CreateBackendWithOwner(main, "unowned", "http://unowned.invalid", "", nil); err != nil {
		t.Fatalf("ownerless create = %v, want success", err)
	}
	alice, err := store.CreateUser(main, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBackendWithOwner(main, "owned", "http://owned.invalid", "", &alice.ID); err != nil {
		t.Fatalf("owned create = %v, want success", err)
	}

	// THE RACE: victim owns nothing; the deletion lands on the injection
	// handle the instant BEFORE the create INSERT executes — the UserExists
	// pre-check above it has already passed. Pre-fix this surfaces the raw
	// driver FK violation (a 500 at the door); the guard must live in the
	// statement.
	victim, err := store.CreateUser(main, "victim", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan := &toctouPlan{
		match: func(q string) bool {
			return strings.Contains(q, "INSERT INTO backends") && strings.Contains(q, "owner_user_id")
		},
		fire: func() error {
			_, err := inj.Exec(`DELETE FROM users WHERE id=?`, victim.ID)
			return err
		},
	}
	armToctou(plan)
	_, err = store.CreateBackendWithOwner(main, "latecomer", "http://late.invalid", "", &victim.ID)
	disarmToctou()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the create INSERT — this pin is vacuous")
	}
	if err == nil {
		t.Fatal("create with a concurrently deleted owner succeeded — the guard left the write statement")
	}
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("concurrently deleted owner = %v, want ErrInvalid (the documented 400)", err)
	}
	if !strings.Contains(err.Error(), "owner user does not exist") {
		t.Fatalf("race refusal lost the documented message: %v", err)
	}
	var n int
	if err := main.QueryRow(`SELECT COUNT(*) FROM backends WHERE name='latecomer'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("guarded create landed %d rows, want 0", n)
	}
	if ok, err := store.UserExists(main, victim.ID); err != nil || ok {
		t.Fatalf("injected deletion did not land (exists=%v err=%v) — the race arm proved nothing", ok, err)
	}
}

// TestSetBackendOwnerGuardLivesInsideTheUpdate pins the #285 window 2: the
// owner-existence guard must ride the re-point UPDATE itself, and the
// RowsAffected()==0 refusal must keep the documented split — vanished row
// ErrNotFound (404, exactly as the pre-fold n==0 answered), owner gone on a
// live row ErrInvalid (400) — never a raw FK violation (500 at the admin
// PATCH door).
func TestSetBackendOwnerGuardLivesInsideTheUpdate(t *testing.T) {
	main, inj := toctouHarness(t)

	// Control arm (green pre-fix BY DESIGN): re-pointing at a living owner
	// lands and moves the column; clearing lands too.
	be, err := store.CreateBackendWithOwner(main, "repoint", "http://repoint.invalid", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUser(main, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.SetBackendOwner(main, be.ID, &alice.ID)
	if err != nil {
		t.Fatalf("re-point at living owner = %v, want success", err)
	}
	if got.OwnerUserID == nil || *got.OwnerUserID != alice.ID {
		t.Fatalf("re-pointed owner = %v, want alice(%d)", got.OwnerUserID, alice.ID)
	}
	got, err = store.SetBackendOwner(main, be.ID, nil)
	if err != nil {
		t.Fatalf("clear owner = %v, want success", err)
	}
	if got.OwnerUserID != nil {
		t.Fatalf("cleared owner = %v, want nil", *got.OwnerUserID)
	}

	// Contract arm (green pre-fix BY DESIGN): an owner that never existed
	// is ErrInvalid; an unknown backend is ErrNotFound.
	ghostID := int64(424242)
	if _, err := store.SetBackendOwner(main, be.ID, &ghostID); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("unknown owner = %v, want ErrInvalid", err)
	}
	if _, err := store.SetBackendOwner(main, 424242, &alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown backend = %v, want ErrNotFound", err)
	}

	// PRESERVATION arm (green pre-fix BY DESIGN): a backend deleted
	// mid-window keeps answering ErrNotFound through the fold — the
	// classification must not relabel a vanished row as an owner problem.
	vanish, err := store.CreateBackendWithOwner(main, "vanish", "http://vanish.invalid", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := &toctouPlan{
		match: func(q string) bool {
			return strings.Contains(q, "UPDATE backends SET owner_user_id")
		},
		fire: func() error {
			_, err := inj.Exec(`DELETE FROM backends WHERE id=?`, vanish.ID)
			return err
		},
	}
	armToctou(plan)
	_, err = store.SetBackendOwner(main, vanish.ID, &alice.ID)
	disarmToctou()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the owner UPDATE — this pin is vacuous")
	}
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("mid-window deleted backend = %v, want ErrNotFound (the preserved 404 split)", err)
	}

	// THE RACE: victim owns nothing; the deletion lands on the injection
	// handle the instant BEFORE the owner UPDATE executes — both the
	// handler-level and the store-level pre-checks above it have already
	// passed. Pre-fix this surfaces the raw driver FK violation (a 500 at
	// the PATCH door); the guard must live in the statement.
	target, err := store.CreateBackendWithOwner(main, "race-target", "http://race.invalid", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	victim, err := store.CreateUser(main, "victim", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan = &toctouPlan{
		match: func(q string) bool {
			return strings.Contains(q, "UPDATE backends SET owner_user_id")
		},
		fire: func() error {
			_, err := inj.Exec(`DELETE FROM users WHERE id=?`, victim.ID)
			return err
		},
	}
	armToctou(plan)
	_, err = store.SetBackendOwner(main, target.ID, &victim.ID)
	disarmToctou()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the owner UPDATE — this pin is vacuous")
	}
	if err == nil {
		t.Fatal("re-point at a concurrently deleted owner succeeded — the guard left the write statement")
	}
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("concurrently deleted owner = %v, want ErrInvalid (the documented 400)", err)
	}
	if !strings.Contains(err.Error(), "owner user does not exist") {
		t.Fatalf("race refusal lost the documented message: %v", err)
	}
	if v := ownerCol(t, main, target.ID); v.Valid {
		t.Fatalf("refused re-point landed owner %d, want the row untouched (NULL)", v.Int64)
	}
	if ok, err := store.UserExists(main, victim.ID); err != nil || ok {
		t.Fatalf("injected deletion did not land (exists=%v err=%v) — the race arm proved nothing", ok, err)
	}
}
