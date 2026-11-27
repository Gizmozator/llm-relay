// One-time invite codes (ticket #25): an admin mints a code, shows it once,
// and a friend redeems it on the public signup form. Same token discipline
// as peers/api_keys (CreatePeer): the code is crypto-random, only its
// SHA-256 hash is stored, and the plaintext is returned exactly once.
// Consumption is a single atomic UPDATE whose WHERE clause is the whole
// validity rule — the RowsAffected check is what makes double-spend under
// concurrency impossible without any pre-check being trustworthy.
package store

import (
	"database/sql"
	"errors"

	"llm-relay/internal/auth"
)

// Invite status values (derived, never stored — see inviteStatus).
const (
	InviteUnused  = "unused"
	InviteUsed    = "used"
	InviteRevoked = "revoked"
	InviteExpired = "expired"
)

// Use/revoke rejection causes. ErrInviteInvalid means "no such code" —
// the handler words it identically to the other causes on the public
// signup path so a guesser cannot tell a missing code from a spent one.
var (
	ErrInviteInvalid = errors.New("invite code invalid")
	ErrInviteUsed    = errors.New("invite code already used")
	ErrInviteExpired = errors.New("invite code expired")
	ErrInviteRevoked = errors.New("invite code revoked")
)

// Invite is one invite_codes row. ExpiresAt/UsedAt/RevokedAt are "" when
// unset; UsedByName is the joined username of the invitee ("" until used).
// Status is derived at read time: revoked > used > expired > unused.
type Invite struct {
	ID         int64  `json:"id"`
	Label      string `json:"label"`
	CreatedBy  int64  `json:"created_by"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
	UsedBy     *int64 `json:"used_by"`
	UsedAt     string `json:"used_at"`
	RevokedAt  string `json:"revoked_at"`
	UsedByName string `json:"used_by_name"`
	Status     string `json:"status"`
}

const inviteCols = `i.id, i.label, i.created_by, i.created_at, COALESCE(i.expires_at,''),
	i.used_by, COALESCE(i.used_at,''), COALESCE(i.revoked_at,''), COALESCE(u.username,'')`

// inviteStatus derives the display status. All timestamps are UTC RFC3339
// written by this package (or normalized to that shape by the handler), so
// the plain string compare is chronological — the same assumption the
// expiry term in UseInvite's SQL makes.
func inviteStatus(expiresAt string, used bool, revokedAt, now string) string {
	switch {
	case revokedAt != "":
		return InviteRevoked
	case used:
		return InviteUsed
	case expiresAt != "" && expiresAt <= now:
		return InviteExpired
	default:
		return InviteUnused
	}
}

func scanInvite(row interface{ Scan(...any) error }) (*Invite, error) {
	i := &Invite{}
	var usedBy sql.NullInt64
	if err := row.Scan(&i.ID, &i.Label, &i.CreatedBy, &i.CreatedAt, &i.ExpiresAt,
		&usedBy, &i.UsedAt, &i.RevokedAt, &i.UsedByName); err != nil {
		return nil, err
	}
	if usedBy.Valid {
		i.UsedBy = &usedBy.Int64
	}
	i.Status = inviteStatus(i.ExpiresAt, usedBy.Valid, i.RevokedAt, now())
	return i, nil
}

// CreateInvite mints a fresh code (returned in plaintext exactly once —
// everything after this call only ever sees the hash) and stores its
// SHA-256 digest. expiresAt is a normalized UTC RFC3339 string or nil for
// "never expires"; validating it is the caller's job (the handler refuses
// a past expiry rather than minting an already-dead code).
func CreateInvite(db *sql.DB, label string, createdBy int64, expiresAt *string) (*Invite, string, error) {
	plain, hash, err := auth.GenerateInviteCode()
	if err != nil {
		return nil, "", err
	}
	ts := now()
	var exp any
	if expiresAt != nil {
		exp = *expiresAt
	}
	res, err := db.Exec(`INSERT INTO invite_codes(code_hash, label, created_by, created_at, expires_at)
		VALUES(?,?,?,?,?)`, hash, label, createdBy, ts, exp)
	if err != nil {
		return nil, "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}
	inv := &Invite{ID: id, Label: label, CreatedBy: createdBy, CreatedAt: ts, Status: InviteUnused}
	if expiresAt != nil {
		inv.ExpiresAt = *expiresAt
	}
	inv.Status = inviteStatus(inv.ExpiresAt, false, "", ts)
	return inv, plain, nil
}

// ListInvites returns every invite newest first, with the invitee's
// username joined in (LEFT JOIN: used_by has no FK, and a deleted invitee
// must not drop the row — the name just reads empty).
func ListInvites(db *sql.DB) ([]Invite, error) {
	rows, err := db.Query(`SELECT ` + inviteCols + `
		FROM invite_codes i LEFT JOIN users u ON u.id = i.used_by
		ORDER BY i.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invite{}
	for rows.Next() {
		i, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *i)
	}
	return out, rows.Err()
}

// InviteByID resolves one row for the revoke handler's audit target.
func InviteByID(db *sql.DB, id int64) (*Invite, error) {
	i, err := scanInvite(db.QueryRow(`SELECT `+inviteCols+`
		FROM invite_codes i LEFT JOIN users u ON u.id = i.used_by WHERE i.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return i, err
}

// InviteByCode resolves a plaintext code to its row (the signup path's
// friendly pre-check; UseInvite below is the actual gate).
func InviteByCode(db *sql.DB, code string) (*Invite, error) {
	i, err := scanInvite(db.QueryRow(`SELECT `+inviteCols+`
		FROM invite_codes i LEFT JOIN users u ON u.id = i.used_by WHERE i.code_hash=?`,
		auth.HashKey(code)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return i, err
}

// UseInvite consumes code for userID. The UPDATE is the whole validity
// rule — live means unused, unrevoked and unexpired — and RowsAffected is
// the race-safe verdict: N concurrent signups with one code run as N
// serialized SQLite writes and exactly one sees 1. A zero-row update is
// re-read to tell the caller WHY (invalid/used/expired/revoked), so the
// signup handler can answer with a clear message without trusting the
// pre-check. Signup itself uses CreateUserWithInvite (one tx); this stays
// the standalone consume for tests and any future non-signup caller.
func UseInvite(db *sql.DB, code string, userID int64) error {
	ts := now()
	res, err := db.Exec(`UPDATE invite_codes SET used_by=?, used_at=?
		WHERE code_hash=? AND used_by IS NULL AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > ?)`,
		userID, ts, auth.HashKey(code), ts)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	return classifyInvite(db, code)
}

// CreateUserWithInvite atomically creates the signup account and consumes
// the invite code for it (ticket #40). The two writes used to be separate:
// a lost race (or any failure between them) left an account standing on a
// code that was not spent for it, and the handler's undo compensation can
// itself fail under exactly the write contention that triggered it — an
// invite could buy two accounts. One tx closes that window: either the
// account and the spent code commit together, or neither exists and no
// compensation is needed. The UPDATE keeps UseInvite's whole-validity
// WHERE clause, so the race-safe verdict is still RowsAffected; a zero-row
// update rolls the insert back and reports WHY via the same sentinels.
func CreateUserWithInvite(db *sql.DB, username, passHash, code string) (*User, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	user, err := createUser(tx, username, "", passHash, "user")
	if err != nil {
		return nil, err
	}
	ts := now()
	res, err := tx.Exec(`UPDATE invite_codes SET used_by=?, used_at=?
		WHERE code_hash=? AND used_by IS NULL AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > ?)`,
		user.ID, ts, auth.HashKey(code), ts)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, classifyInvite(tx, code)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return user, nil
}

// classifyInvite names the reason a consume failed, from the row's current
// state. A vanished row (deleted between UPDATE and read) is invalid.
func classifyInvite(q rowQuerier, code string) error {
	var expiresAt, revokedAt sql.NullString
	var usedBy sql.NullInt64
	err := q.QueryRow(`SELECT expires_at, used_by, revoked_at FROM invite_codes WHERE code_hash=?`,
		auth.HashKey(code)).Scan(&expiresAt, &usedBy, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInviteInvalid
	}
	if err != nil {
		return err
	}
	switch {
	case revokedAt.Valid && revokedAt.String != "":
		return ErrInviteRevoked
	case usedBy.Valid:
		return ErrInviteUsed
	case expiresAt.Valid && expiresAt.String != "" && expiresAt.String <= now():
		return ErrInviteExpired
	default:
		// Unreachable: a row that is unused, unrevoked and unexpired would
		// have matched the UPDATE above (state only moves forward).
		return ErrInviteInvalid
	}
}

// RevokeInvite kills an unused code for good. Revoking a used code is
// refused (the account it created stands — revocation is not an undo);
// revoking an already-revoked one is a no-op success (idempotent). The
// bool reports whether this call actually flipped the row, so the audit
// trail records one `invite.revoke` per real revocation — a retry or
// double-click must not forge a second revocation entry.
func RevokeInvite(db *sql.DB, id int64) (bool, error) {
	res, err := db.Exec(`UPDATE invite_codes SET revoked_at=?
		WHERE id=? AND used_by IS NULL AND revoked_at IS NULL`, now(), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		return true, nil
	}
	var usedBy sql.NullInt64
	var revokedAt sql.NullString
	err = db.QueryRow(`SELECT used_by, revoked_at FROM invite_codes WHERE id=?`, id).
		Scan(&usedBy, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch {
	case revokedAt.Valid && revokedAt.String != "":
		return false, nil // already revoked — idempotent, nothing changed
	case usedBy.Valid:
		return false, ErrInviteUsed
	default:
		// Unreachable for the same reason as classifyInvite's default.
		return false, ErrNotFound
	}
}
