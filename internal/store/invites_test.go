// Invite-code store layer (ticket #25): hash-only storage, the atomic
// single-use consume (including the concurrent double-spend race), expiry
// and revocation. Reuses migratedDB from groups_test.go (same package).
package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// mkInviteUser creates a plain user to point used_by at.
func mkInviteUser(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	hash, err := auth.HashPassword("passw0rd-123")
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(d, name, "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// mkInvite mints a code and returns only the plaintext (the common case).
func mkInvite(t *testing.T, d *sql.DB, label string, expires *string) string {
	t.Helper()
	_, plain, err := store.CreateInvite(d, label, 1, expires)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// inviteID resolves a code's row id (for RevokeInvite, which keys by id).
func inviteID(t *testing.T, d *sql.DB, plain string) int64 {
	t.Helper()
	inv, err := store.InviteByCode(d, plain)
	if err != nil {
		t.Fatal(err)
	}
	return inv.ID
}

// utcMinusHour renders now minus `hours` (negative = future) in the store's
// timestamp shape (UTC RFC3339).
func utcMinusHour(t *testing.T, hours int) string {
	t.Helper()
	return time.Now().UTC().Add(time.Duration(-hours) * time.Hour).Format(time.RFC3339)
}

func TestInviteCreateStoresHashOnly(t *testing.T) {
	d := migratedDB(t)
	inv, plain, err := store.CreateInvite(d, "friend", 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "inv-") || len(plain) != len("inv-")+40 {
		t.Fatalf("code shape = %q, want inv-+40hex", plain)
	}
	// The row must carry the SHA-256 digest and nowhere the plaintext.
	var hash, label string
	if err := d.QueryRow(`SELECT code_hash, label FROM invite_codes WHERE id=1`).Scan(&hash, &label); err != nil {
		t.Fatal(err)
	}
	if hash != auth.HashKey(plain) {
		t.Errorf("stored hash != SHA-256 of the returned code")
	}
	if strings.Contains(hash, plain) || label == plain {
		t.Errorf("plaintext leaked into the row")
	}
	inv, err = store.InviteByCode(d, plain)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != store.InviteUnused || inv.Label != "friend" || inv.CreatedBy != 1 || inv.CreatedAt == "" {
		t.Errorf("invite = %+v", inv)
	}
	if _, err := store.InviteByCode(d, "inv-"+strings.Repeat("0", 40)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown code = %v, want ErrNotFound", err)
	}
}

func TestInviteSingleUse(t *testing.T) {
	d := migratedDB(t)
	alice := mkInviteUser(t, d, "alice")
	bob := mkInviteUser(t, d, "bob")
	plain := mkInvite(t, d, "one-shot", nil)

	if err := store.UseInvite(d, plain, alice); err != nil {
		t.Fatalf("first use = %v", err)
	}
	inv, err := store.InviteByCode(d, plain)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != store.InviteUsed || inv.UsedBy == nil || *inv.UsedBy != alice || inv.UsedAt == "" {
		t.Errorf("after use = %+v", inv)
	}
	// Second spend — even for a different user — is refused.
	if err := store.UseInvite(d, plain, bob); !errors.Is(err, store.ErrInviteUsed) {
		t.Errorf("second use = %v, want ErrInviteUsed", err)
	}
	// The loser's row must not have been written.
	inv, _ = store.InviteByCode(d, plain)
	if inv.UsedBy == nil || *inv.UsedBy != alice {
		t.Errorf("used_by moved after a refused second use: %+v", inv)
	}
}

// The race the ticket calls out: two signups present the same code at the
// same time. The atomic UPDATE + RowsAffected must let exactly one win —
// no pre-check is trusted to make that true.
func TestInviteConcurrentDoubleUse(t *testing.T) {
	d := migratedDB(t)
	const racers = 8
	ids := make([]int64, racers)
	for i := range ids {
		ids[i] = mkInviteUser(t, d, "racer"+string(rune('a'+i)))
	}
	plain := mkInvite(t, d, "", nil)

	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := store.UseInvite(d, plain, ids[i]); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, store.ErrInviteUsed) {
				t.Errorf("racer %d got %v, want nil or ErrInviteUsed", i, err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("concurrent consumes: %d winners, want exactly 1", wins)
	}
	inv, err := store.InviteByCode(d, plain)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != store.InviteUsed || inv.UsedBy == nil {
		t.Errorf("winner state = %+v", inv)
	}
}

// #40: CreateUserWithInvite makes the signup insert and the consume one
// tx. The loser of a race must leave NO account behind (the old shape
// created the user first and needed a best-effort undo that could itself
// fail); a taken username must not burn the code.
func TestCreateUserWithInviteAtomic(t *testing.T) {
	d := migratedDB(t)
	plain := mkInvite(t, d, "atomic", nil)

	u, err := store.CreateUserWithInvite(d, "first", "hash", plain)
	if err != nil {
		t.Fatalf("first signup = %v", err)
	}
	if u.ID == 0 || u.Role != "user" {
		t.Errorf("signup user = %+v", u)
	}
	inv, err := store.InviteByCode(d, plain)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != store.InviteUsed || inv.UsedBy == nil || *inv.UsedBy != u.ID {
		t.Errorf("code after signup = %+v, want used by the new account", inv)
	}

	// Second attempt with the spent code: sentinel, and no account created.
	if _, err := store.CreateUserWithInvite(d, "second", "hash", plain); !errors.Is(err, store.ErrInviteUsed) {
		t.Errorf("second signup = %v, want ErrInviteUsed", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM users WHERE username='second'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("loser accounts = %d, want 0 — the insert must roll back with the failed consume", n)
	}

	// Username collision: ErrExists, and the code stays LIVE (the tx rolls
	// back before the consume commits).
	if _, err := store.CreateUserWithInvite(d, "first", "hash2", plain); !errors.Is(err, store.ErrExists) {
		t.Errorf("duplicate username = %v, want ErrExists", err)
	}
	inv, _ = store.InviteByCode(d, plain)
	if inv.Status != store.InviteUsed {
		t.Errorf("code status = %s, the first (successful) consume must stand", inv.Status)
	}
	// A fresh code + taken name: no account, code still unused.
	plain2 := mkInvite(t, d, "keep", nil)
	if _, err := store.CreateUserWithInvite(d, "first", "hash3", plain2); !errors.Is(err, store.ErrExists) {
		t.Errorf("duplicate username (fresh code) = %v, want ErrExists", err)
	}
	inv2, _ := store.InviteByCode(d, plain2)
	if inv2.Status != store.InviteUnused {
		t.Errorf("code after rolled-back insert = %s, want unused", inv2.Status)
	}
}

func TestInviteExpiry(t *testing.T) {
	d := migratedDB(t)
	u := mkInviteUser(t, d, "late")
	past := utcMinusHour(t, 1)
	future := utcMinusHour(t, -1)

	dead, deadPlain, err := store.CreateInvite(d, "stale", 1, &past)
	if err != nil {
		t.Fatal(err)
	}
	if dead.Status != store.InviteExpired {
		t.Errorf("past-expiry create = %q, want expired", dead.Status)
	}
	if err := store.UseInvite(d, deadPlain, u); !errors.Is(err, store.ErrInviteExpired) {
		t.Errorf("expired use = %v, want ErrInviteExpired", err)
	}

	live := mkInvite(t, d, "fresh", &future)
	if err := store.UseInvite(d, live, u); err != nil {
		t.Errorf("unexpired use = %v, want nil", err)
	}
}

func TestInviteRevoke(t *testing.T) {
	d := migratedDB(t)
	u := mkInviteUser(t, d, "winner")
	plain := mkInvite(t, d, "kill-me", nil)
	used := mkInvite(t, d, "spent", nil)
	if err := store.UseInvite(d, used, u); err != nil {
		t.Fatal(err)
	}

	if changed, err := store.RevokeInvite(d, inviteID(t, d, plain)); err != nil || !changed {
		t.Fatalf("revoke = (%v, %v), want (true, nil)", changed, err)
	}
	inv, _ := store.InviteByCode(d, plain)
	if inv.Status != store.InviteRevoked || inv.RevokedAt == "" {
		t.Errorf("after revoke = %+v", inv)
	}
	if err := store.UseInvite(d, plain, u); !errors.Is(err, store.ErrInviteRevoked) {
		t.Errorf("revoked use = %v, want ErrInviteRevoked", err)
	}
	// Idempotent: revoking a revoked code is a no-op success — and it
	// reports changed=false so the API audits only the real revocation.
	if changed, err := store.RevokeInvite(d, inviteID(t, d, plain)); err != nil || changed {
		t.Errorf("double revoke = (%v, %v), want (false, nil)", changed, err)
	}
	// A used code cannot be revoked (revocation is not an undo).
	if _, err := store.RevokeInvite(d, inviteID(t, d, used)); !errors.Is(err, store.ErrInviteUsed) {
		t.Errorf("revoke used = %v, want ErrInviteUsed", err)
	}
	if _, err := store.RevokeInvite(d, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("revoke missing = %v, want ErrNotFound", err)
	}
}

func TestListInvites(t *testing.T) {
	d := migratedDB(t)
	u := mkInviteUser(t, d, "invitee")
	mkInvite(t, d, "first", nil)
	second := mkInvite(t, d, "second", nil)
	third := mkInvite(t, d, "third", nil)
	past := utcMinusHour(t, 1)
	if _, _, err := store.CreateInvite(d, "gone", 1, &past); err != nil {
		t.Fatal(err)
	}
	if err := store.UseInvite(d, second, u); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RevokeInvite(d, inviteID(t, d, third)); err != nil {
		t.Fatal(err)
	}

	list, err := store.ListInvites(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("list len = %d, want 4", len(list))
	}
	// Newest first: the expired one was created last.
	want := []string{store.InviteExpired, store.InviteRevoked, store.InviteUsed, store.InviteUnused}
	for i, w := range want {
		if list[i].Status != w {
			t.Errorf("list[%d].Status = %q, want %q", i, list[i].Status, w)
		}
	}
	if list[0].ID <= list[3].ID {
		t.Errorf("not newest-first: %d … %d", list[0].ID, list[3].ID)
	}
	used := list[2]
	if used.Label != "second" || used.UsedByName != "invitee" || used.UsedBy == nil || *used.UsedBy != u {
		t.Errorf("used row join = %+v", used)
	}
	if list[3].UsedByName != "" {
		t.Errorf("unused row has a user: %+v", list[3])
	}
}
