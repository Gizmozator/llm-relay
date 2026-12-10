// Package store holds all SQL queries for llm-relay: domain CRUD and usage
// aggregation. Every function takes the shared *sql.DB.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/admission"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrConflict marks a request that clashes with existing data (name taken,
	// row still referenced). Handlers map it to 409 without string matching.
	ErrConflict = errors.New("conflict")
	ErrExists   = errors.New("already exists")
	// ErrInvalid marks client input-validation failures (blank name, bad
	// shape) — the caller's request was malformed, nothing clashed.
	// Handlers map it to 400.
	ErrInvalid = errors.New("invalid input")
	// ErrBadModality (#119) marks an ErrInvalid whose cause is specifically
	// a value outside the modality enum, so a door can answer "invalid
	// modality" without mislabeling every other ErrInvalid (bad backend id,
	// duplicate row) as a modality problem.
	ErrBadModality = errors.New("invalid modality")
	// ErrLastAdmin marks a user update that would leave the system with no
	// enabled admin (UpdateUser). Handlers map it to 400.
	ErrLastAdmin = errors.New("last enabled admin")
	// ErrCapFull marks a create that would push its owner past a per-account
	// cap (USER_BACKENDS_MAX, CreateBackendWithOwnerCapped). Handlers map it
	// to 400 with the cap message.
	ErrCapFull = errors.New("cap reached")
	// ErrKeyHasUsage marks a hard key delete (PurgeKey) refused because
	// usage_log still names the key. Handlers map it to 409 with the reason:
	// the caller's fallback is a revoke, not a retry.
	ErrKeyHasUsage = errors.New("key has usage history")
	// ErrKeyNotRevoked marks a hard key delete (PurgeKey) refused because the
	// key is still live. Handlers map it to 409 with the order of operations:
	// revoke first, then delete. See PurgeKey for why the order matters.
	ErrKeyNotRevoked = errors.New("key is still active")
)

// now is the store's clock. A variable (not a func) so tests can freeze or
// step it — CreateNotice pins ONE sample per transaction and its invariant
// test needs the clock to move between statements (see notices.go).
var now = func() string { return time.Now().UTC().Format(time.RFC3339) }

// ---------------------------------------------------------------- users

type User struct {
	ID              int64   `json:"id"`
	Username        string  `json:"username"`
	DisplayName     string  `json:"display_name"`
	Role            string  `json:"role"`
	Disabled        bool    `json:"disabled"`
	CreatedAt       string  `json:"created_at"`
	PriceMultiplier float64 `json:"price_multiplier"`
	PassChangedAt   string  `json:"pass_changed_at"`
	// TokensValidAfter is the per-user token epoch (ticket #57): dashboard
	// JWTs issued before this instant are dead at the middleware regardless
	// of their exp — the revocation anchor for long-lived remember-me
	// tokens. Bumped on password change, role change and admin sign-out-all
	// (see BumpUserTokenEpoch and UpdateUser). '' = no epoch (pre-0032 rows
	// only; the migration backfills and createUser stamps, so live rows
	// always carry one).
	TokensValidAfter string `json:"tokens_valid_after"`
	// FedRedLimit is the per-user fairness red-limit override (ticket #26):
	// the maximum red (negative net) this account may run before its /v1
	// consumption is cut off, in the global unit. nil = inherit the global
	// limit (the column is NULL); the negative sentinel (-1) = exempt, the
	// account is never cut off (#58). Admins are exempt and never consult
	// it.
	FedRedLimit *float64 `json:"fed_red_limit"`
	// PreviousUsername is the name the account was created with, stamped on
	// the FIRST rename and preserved through every later one (#134).
	// ADMIN-ONLY: it rides the admin user payloads (ListUsers, admin
	// create/update responses) and must never enter userView — the shape
	// login and /api/me serve the account's own client — nor any federated
	// surface. nil = never renamed.
	PreviousUsername *string `json:"previous_username,omitempty"`
}

const userCols = `id, username, display_name, role, disabled, created_at, price_multiplier,
	COALESCE(pass_changed_at,''), COALESCE(tokens_valid_after,''), fed_red_limit, previous_username`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var dis int
	var red sql.NullFloat64
	var prev sql.NullString
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &dis, &u.CreatedAt,
		&u.PriceMultiplier, &u.PassChangedAt, &u.TokensValidAfter, &red, &prev); err != nil {
		return nil, err
	}
	u.Disabled = dis != 0
	if red.Valid {
		v := red.Float64
		u.FedRedLimit = &v
	}
	if prev.Valid {
		v := prev.String
		u.PreviousUsername = &v
	}
	return u, nil
}

func CreateUser(db *sql.DB, username, displayName, passHash, role string) (*User, error) {
	return createUser(db, username, displayName, passHash, role)
}

// createUser is CreateUser's body on any executor (db or tx), so
// CreateUserWithInvite can insert the signup row inside the same
// transaction that consumes the invite code.
func createUser(q dbExec, username, displayName, passHash, role string) (*User, error) {
	ts := now()
	res, err := q.Exec(`INSERT INTO users(username, display_name, pass_hash, role, created_at, tokens_valid_after) VALUES(?,?,?,?,?,?)`,
		username, displayName, passHash, role, ts, ts)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{ID: id, Username: username, DisplayName: displayName, Role: role, CreatedAt: ts, TokensValidAfter: ts}, nil
}

func UserByName(db *sql.DB, username string) (*User, string, error) {
	u := &User{}
	var hash string
	var dis int
	err := db.QueryRow(`SELECT id, username, display_name, role, disabled, created_at, pass_hash FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &dis, &u.CreatedAt, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	u.Disabled = dis != 0
	return u, hash, nil
}

// UserByID returns the user row, or ErrNotFound. Context-free shim: it
// delegates to UserByIDContext with context.Background(), so a caller that
// has a ctx to give should call that one instead (#274).
func UserByID(db *sql.DB, id int64) (*User, error) {
	return UserByIDContext(context.Background(), db, id)
}

// UserByIDContext is UserByID with a caller context (#274): database/sql
// honors the ctx while acquiring a pooled connection, so a reader whose ctx
// is cancelled (a client that hung up mid-request) or hits its deadline
// stops waiting instead of parking under a pool wedge until the pool frees.
// Defense in depth — no reachable production saturation is claimed (the
// nested-reader source was refuted, #230); the wedge class itself is real
// (#49), and however it arises the hot-path reads must not ride it out.
func UserByIDContext(ctx context.Context, db *sql.DB, id int64) (*User, error) {
	u, err := scanUser(db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// MissingUserIDs is the batched form of UserByID for allowlist validation on
// save (#73): one IN-list query for the whole list instead of one round-trip
// per id. Returns the ids with no users row, deduped, in first-appearance
// order (so a caller can name one), and nil when every id exists. The caller
// bounds the list — SQLite's variable limit is 32766.
func MissingUserIDs(db *sql.DB, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := db.Query(`SELECT id FROM users WHERE id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	present := make(map[int64]bool, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		present[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []int64
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !present[id] && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// PasswordHashByUserID returns the stored bcrypt hash for password checks.
func PasswordHashByUserID(db *sql.DB, id int64) (string, error) {
	var hash string
	err := db.QueryRow(`SELECT pass_hash FROM users WHERE id=?`, id).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

func ListUsers(db *sql.DB) ([]User, error) {
	rows, err := db.Query(`SELECT ` + userCols + ` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// isUniqueErr reports whether err is a UNIQUE (or PRIMARY KEY) constraint
// violation. The typed driver check is primary; the substring match stays as
// a fallback so wrapped or driver-agnostic errors are still classified.
// The driver reports EXTENDED codes: FK (787), CHECK (275) and NOT NULL
// (1299) violations share the primary code 19 with UNIQUE (2067) and PK
// (1555), so a bare-19 match would misread them as "name taken" — only the
// two unique-flavoured extended codes count, and any other 19-family code is
// decided by its message instead.
func isUniqueErr(err error) bool {
	var serr *sqlite.Error
	if errors.As(err, &serr) {
		switch serr.Code() {
		case 2067, 1555: // SQLITE_CONSTRAINT_UNIQUE, SQLITE_CONSTRAINT_PRIMARYKEY
			return true
		}
		if serr.Code()&0xff == 19 { // SQLITE_CONSTRAINT family, not unique
			return false
		}
	}
	return strings.Contains(err.Error(), "UNIQUE")
}

func UpdateUser(db *sql.DB, id int64, passwordHash *string, disabled *bool, role *string, displayName *string, priceMultiplier *float64) (*User, error) {
	return UpdateUserWithUsername(db, id, nil, passwordHash, disabled, role, displayName, priceMultiplier)
}

// UpdateUserWithUsername is UpdateUser plus the #134 rename in the SAME
// transaction: a combined PATCH (rename + any other field) is all-or-nothing
// — a taken name (ErrExists) or the last-admin guard (ErrLastAdmin) refuses
// the WHOLE PATCH with nothing landed, instead of renaming first and failing
// a later guard (review #134). username == nil leaves the name alone; a
// rename to the account's current name is a no-op that must not stamp
// previous_username with itself.
func UpdateUserWithUsername(db *sql.DB, id int64, username *string, passwordHash *string, disabled *bool, role *string, displayName *string, priceMultiplier *float64) (*User, error) {
	// One transaction: a mid-way failure must not leave a half-applied edit.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Last-admin guard inside this transaction: a count taken outside could
	// pass while a concurrent request demotes the only other enabled admin
	// (TOCTOU), and the two edits together would leave zero admins. The
	// write tx (_txlock=immediate) serializes against the concurrent one.
	if (disabled != nil && *disabled) || (role != nil && *role != "admin") {
		var curRole string
		var curDisabled int
		err := tx.QueryRow(`SELECT role, disabled FROM users WHERE id=?`, id).Scan(&curRole, &curDisabled)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if curRole == "admin" && curDisabled == 0 {
			var others int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0 AND id<>?`, id).Scan(&others); err != nil {
				return nil, err
			}
			if others == 0 {
				return nil, ErrLastAdmin
			}
		}
	}
	if username != nil {
		// The rename rides this same tx (see UpdateUserWithUsername's
		// contract). Collision semantics match LOGIN lookup exactly — see
		// RenameUser's doc — and the UNIQUE constraint is the authority:
		// the pre-check only maps a clash to the clean ErrExists sentinel,
		// the unique-error mapping backstops the race the tx lock excludes.
		var old string
		var prev sql.NullString
		if err := tx.QueryRow(`SELECT username, previous_username FROM users WHERE id=?`, id).
			Scan(&old, &prev); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		if old != *username {
			var taken int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE username=? AND id<>?`, *username, id).
				Scan(&taken); err != nil {
				return nil, err
			}
			if taken > 0 {
				return nil, ErrExists
			}
			// The FIRST rename stamps previous_username with the old name;
			// later renames keep it (COALESCE), so the original survives any
			// number of renames. tokens_valid_after is NOT touched: a rename
			// revokes nothing — sessions and API keys keep working.
			if _, err := tx.Exec(`UPDATE users SET username=?, previous_username=COALESCE(previous_username,?) WHERE id=?`,
				*username, old, id); err != nil {
				if isUniqueErr(err) {
					return nil, ErrExists
				}
				return nil, err
			}
		}
	}
	if priceMultiplier != nil {
		if _, err := tx.Exec(`UPDATE users SET price_multiplier=? WHERE id=?`, *priceMultiplier, id); err != nil {
			return nil, err
		}
	}
	if displayName != nil {
		if _, err := tx.Exec(`UPDATE users SET display_name=? WHERE id=?`, *displayName, id); err != nil {
			return nil, err
		}
	}
	if passwordHash != nil {
		// Stamping pass_changed_at AND the token epoch invalidates JWTs
		// issued earlier (see Auth): rotating a password must revoke
		// sessions a thief may already hold, remember-me tokens included.
		ts := now()
		if _, err := tx.Exec(`UPDATE users SET pass_hash=?, pass_changed_at=?, tokens_valid_after=? WHERE id=?`, *passwordHash, ts, ts, id); err != nil {
			return nil, err
		}
	}
	if disabled != nil {
		v := 0
		if *disabled {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE users SET disabled=? WHERE id=?`, v, id); err != nil {
			return nil, err
		}
	}
	if role != nil {
		// A role change bumps the token epoch (ticket #57): the old token
		// carries the old role, and the middleware's role belt would reject
		// it anyway — bumping the epoch kills every stale session at once
		// instead of only the one presenting the mismatching token.
		if _, err := tx.Exec(`UPDATE users SET role=?, tokens_valid_after=? WHERE id=?`, *role, now(), id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return UserByID(db, id)
}

// RenameUser changes the account's username (#134) as its own transaction;
// it is UpdateUserWithUsername with the other fields left alone, so collision
// and original-name semantics live in exactly one place (see
// UpdateUserWithUsername's doc for the rename contract: login-exact
// collision check, COALESCE-preserved original name, untouched token epoch).
func RenameUser(db *sql.DB, id int64, username string) (*User, error) {
	return UpdateUserWithUsername(db, id, &username, nil, nil, nil, nil, nil)
}

// BumpUserTokenEpoch moves the user's token epoch to now(): every dashboard
// JWT minted before this call is dead at the middleware, whatever its exp
// says — the revocation path behind admin "sign out all sessions"
// (ticket #57). Returns ErrNotFound for an unknown id.
func BumpUserTokenEpoch(db *sql.DB, id int64) error {
	res, err := db.Exec(`UPDATE users SET tokens_valid_after=? WHERE id=?`, now(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetUserFedRedLimit writes the per-user fairness red-limit override
// (ticket #26). nil clears it (the column goes back to NULL = inherit the
// global limit). Since #58 the negative off sentinel (store.FedRedOff) is
// a legal value meaning "exempt — never cut off". The value is stored as
// given — validation (≥ 0, the sentinel, finite) is the caller's job, same
// split as UpdateUser's price multiplier.
func SetUserFedRedLimit(db *sql.DB, id int64, limit *float64) error {
	var v any
	if limit != nil {
		v = *limit
	}
	res, err := db.Exec(`UPDATE users SET fed_red_limit=? WHERE id=?`, v, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func UserCount(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// ErrUserHasPeers blocks deleting an account that still owns federation
// servers: the peer rows carry no other owner, and silently orphaning
// hardware ownership would break the fairness ledger. The admin must
// delete (or reassign) the servers first.
var ErrUserHasPeers = errors.New("user still owns federation servers")

// DeleteUser removes an account for good. Guarded like UpdateUser's
// demote path: the last enabled admin cannot be deleted (checked inside
// the write transaction, no TOCTOU). What happens to the rows that point
// at the user:
//
//   - api_keys: deleted with the account (the keys die with their owner).
//     Their NAMES do not go with them: every usage row carries its own
//     key_name snapshot (0041), so the ledger keeps naming the key that
//     served (#153) — this delete used to blank the key column across the
//     account's whole history;
//   - fed_allowlist: FK ON DELETE CASCADE drops the share entries;
//   - backends.owner_user_id: cleared — the backend stays, fairness
//     ownership becomes unowned;
//   - usage_log: user_id has no FK by design — the history rows survive
//     with a dangling id (the Usage page shows them as an unknown user);
//   - peers: NOT NULL owner with no cascade — deletion is refused with
//     ErrUserHasPeers instead.
//
// The audit trail keeps the username snapshot of every past act, so a
// deleted account's history stays attributed (plan 2026-11-25-audit-log-v1).
//
// No usage guard here, deliberately: an admin must be able to remove a
// departed account, and since 0041 nothing in the ledger depends on the key
// rows surviving.
func DeleteUser(db *sql.DB, id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	var disabled int
	err = tx.QueryRow(`SELECT role, disabled FROM users WHERE id=?`, id).Scan(&role, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if role == "admin" && disabled == 0 {
		var others int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0 AND id<>?`, id).Scan(&others); err != nil {
			return err
		}
		if others == 0 {
			return ErrLastAdmin
		}
	}
	var peers int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM peers WHERE owner_user_id=?`, id).Scan(&peers); err != nil {
		return err
	}
	if peers > 0 {
		return ErrUserHasPeers
	}
	if _, err := tx.Exec(`DELETE FROM api_keys WHERE user_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE backends SET owner_user_id=NULL WHERE owner_user_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- api keys

type APIKey struct {
	ID         int64   `json:"id"`
	UserID     int64   `json:"-"`
	Name       string  `json:"name"`
	Prefix     string  `json:"prefix"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
	RevokedAt  *string `json:"revoked_at"`
	// HasUsage is the usage half of "can this row be hard-deleted?" (#148 — the
	// other half is that the key is already revoked) and is filled by ListKeys
	// ONLY — KeyByID/KeyByHash leave it false, so never read it off those. It is
	// the same predicate PurgeKey guards on, which is what makes the page's
	// "cannot delete" state and the server's refusal impossible to disagree
	// about; last_used_at could not do that job (the key touch is best-effort,
	// and a retention pass drops usage rows without touching it).
	HasUsage bool `json:"has_usage"`
}

func CreateKey(db *sql.DB, userID int64, name, hash, prefix string) (*APIKey, error) {
	// #136: sample the clock ONCE (the createUser pattern): two now() calls
	// straddling a second boundary handed back a CreatedAt that was not the
	// stored api_keys.created_at, so the create response and the first
	// ListKeys disagreed.
	ts := now()
	res, err := db.Exec(`INSERT INTO api_keys(user_id, name, key_hash, key_prefix, created_at) VALUES(?,?,?,?,?)`,
		userID, name, hash, prefix, ts)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &APIKey{ID: id, UserID: userID, Name: name, Prefix: prefix, CreatedAt: ts}, nil
}

// KeyByHash resolves an active (non-revoked) key together with its owner.
func KeyByHash(db *sql.DB, hash string) (*APIKey, *User, error) {
	k := &APIKey{}
	u := &User{}
	var dis int
	err := db.QueryRow(`SELECT k.id, k.user_id, k.name, k.key_prefix, k.created_at, k.last_used_at, k.revoked_at,
	                       u.id, u.username, u.role, u.disabled, u.price_multiplier
	                    FROM api_keys k JOIN users u ON u.id = k.user_id
	                    WHERE k.key_hash = ?`, hash).
		Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt,
			&u.ID, &u.Username, &u.Role, &dis, &u.PriceMultiplier)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if k.RevokedAt != nil || dis != 0 {
		return nil, nil, ErrNotFound
	}
	u.Disabled = dis != 0
	return k, u, nil
}

// ListKeys returns one user's keys, active ones first: revoked rows sort last
// (#148) so a list that has been in service for months still opens on the keys
// that work. The order is `revoked_at IS NOT NULL, id` — SQLite evaluates the
// IS NOT NULL to 0/1, so live keys keep the historical creation order (id) and
// revoked ones follow in it. Each row carries has_usage, the hard-delete
// verdict (see APIKey.HasUsage and PurgeKey); the EXISTS rides the
// idx_usage_key_ts prefix, so it costs one index probe per row.
func ListKeys(db *sql.DB, userID int64) ([]APIKey, error) {
	rows, err := db.Query(`SELECT k.id, k.user_id, k.name, k.key_prefix, k.created_at, k.last_used_at, k.revoked_at,
		EXISTS(SELECT 1 FROM usage_log u WHERE u.api_key_id = k.id)
		FROM api_keys k WHERE k.user_id=? ORDER BY k.revoked_at IS NOT NULL, k.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt,
			&k.HasUsage); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// KeyBelongsToUser reports whether the key row exists and is owned by
// userID. The usage routes use it to reject a foreign key_id filter (#44)
// before it reaches the ledger query. Revoked keys still count: their usage
// rows remain readable, so their ids stay filterable. A hard-deleted key
// (PurgeKey) is not filterable any more — and cannot need to be: the purge
// refuses any key usage_log still names, so every key with filterable
// usage still has its row (#148).
func KeyBelongsToUser(db *sql.DB, keyID, userID int64) (bool, error) {
	var one int
	err := db.QueryRow(`SELECT 1 FROM api_keys WHERE id=? AND user_id=?`, keyID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// KeyByID loads one key row by id (no ownership check here — callers that
// scope must check ownership themselves, e.g. KeyBelongsToUser). The chat
// page (#87) resolves the selected key this way: the row carries revoked_at,
// which the dispatch needs to refuse a revoked key before any proxy work.
func KeyByID(db *sql.DB, id int64) (*APIKey, error) {
	k := &APIKey{}
	err := db.QueryRow(`SELECT id, user_id, name, key_prefix, created_at, last_used_at, revoked_at
		FROM api_keys WHERE id=?`, id).
		Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return k, nil
}

func RevokeKey(db *sql.DB, id, userID int64) error {
	res, err := db.Exec(`UPDATE api_keys SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at IS NULL`, now(), id, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PurgeKey removes a key row for good. RevokeKey is the normal end of a key's
// life (the row stays, so the key stays listable and filterable); this is the one
// that actually shrinks the list, and it is allowed only for a key that is
// already revoked AND that nothing in usage_log names.
//
// Both guards sit inside the DELETE, so the verdict and the removal are one
// statement and nothing can slip between a check and the cut. The revoke
// precondition is not ceremony: usage is recorded asynchronously (the proxy
// authenticates a request when it starts and never re-checks the key, and the
// recorder inserts the row when the response ends), so a LIVE key can always
// have a request in flight whose row will land after this delete. Requiring
// the revoke first stops any new request from authenticating, which shrinks
// that to the requests already in flight at revoke time — a window this
// function cannot close. The docs say this out loud; do not describe the guard
// as absolute.
//
// HISTORY NOTE (#152/#153): these guards used to be the only thing keeping a
// purge from blanking a key's name in every row it served, because the usage
// views resolved the name by joining api_keys. Migration 0041 ended that: every
// usage row now carries its own key_name snapshot, so a late row landing after
// this delete keeps its name and the account delete (#153) never blanked
// anything either. The guards are kept UNCHANGED — what they now protect is
// #44's by-key filter (a purged id is no longer resolvable, so its rows could
// not be filtered even though they still name the key) and the list's own
// history. Whether a revoked key that served should become freely deletable is a
// PRODUCT decision for the owner, not part of this fix; do not quietly drop the
// NOT EXISTS check here on the strength of 0041.
//
// Ownership is in the same WHERE clause as RevokeKey's, so a foreign id and a
// missing one are the same ErrNotFound. Only after nothing was deleted does the
// function read the row back to say WHY — and it checks ownership first, so a
// foreign key never leaks its state to a stranger.
func PurgeKey(db *sql.DB, id, userID int64) error {
	res, err := db.Exec(`DELETE FROM api_keys WHERE id=? AND user_id=? AND revoked_at IS NOT NULL
		AND NOT EXISTS(SELECT 1 FROM usage_log WHERE api_key_id=?)`, id, userID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var revokedAt sql.NullString
	err = db.QueryRow(`SELECT revoked_at FROM api_keys WHERE id=? AND user_id=?`, id, userID).Scan(&revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var served bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM usage_log WHERE api_key_id=?)`, id).Scan(&served); err != nil {
		return err
	}
	// The usage refusal wins over the live-key one: it is the reason revoking
	// will not fix, so a live key that also served is told the permanent truth
	// instead of an order of operations that still ends in a 409.
	if served {
		return ErrKeyHasUsage
	}
	if !revokedAt.Valid {
		return ErrKeyNotRevoked
	}
	// Ours, revoked, no usage, and gone anyway: it was deleted in between. Same
	// answer as a missing row, because that is what it is now.
	return ErrNotFound
}

// TouchKeyContext stamps a key's last-used time under a caller context
// (scan2 #76). The old context-free TouchKey wrapper is gone (ocr round):
// the recorder — the only writer of last_used_at — always runs bounded,
// and an exported unbounded form only invited the wedge this retires.
func TouchKeyContext(ctx context.Context, db *sql.DB, id int64, ts string) error {
	return TouchKeyExec(ctx, db, id, ts)
}

// TouchKeyExec stamps last_used_at through a caller-supplied executor (#193),
// so the recorder's batch transaction carries each key's touch beside the
// rows that earned it. Best-effort in both forms: an UPDATE that matches no
// row is not an error (a purged key), and a failing touch must never cost a
// usage row — the recorder's salvage path lands the rows and logs the touch.
func TouchKeyExec(ctx context.Context, ex UsageExec, id int64, ts string) error {
	_, err := ex.ExecContext(ctx, `UPDATE api_keys SET last_used_at=? WHERE id=?`, ts, id)
	return err
}

// ---------------------------------------------------------------- backends

type Backend struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	BaseURL        string  `json:"base_url"`
	HasKey         bool    `json:"has_key"`
	Enabled        bool    `json:"enabled"`
	Draining       bool    `json:"draining"`
	LastProbeAt    *string `json:"last_probe_at"`
	LastProbeError *string `json:"last_probe_error"`
	ServerVersion  *string `json:"server_version"`
	CreatedAt      string  `json:"created_at"`
	ModelCount     int     `json:"model_count"`
	// OwnerUserID is the fairness-credit owner (ticket #12): the user credited
	// in the federation ledger when this backend's own hardware serves. nil =
	// the SERVER owns the backend (ticket #47): free for this relay's own
	// users and, on a hub, for the whole federation family — usage arriving
	// from upstream is metered normally and earns the peer-owner credit.
	OwnerUserID *int64 `json:"owner_user_id"`
	APIKey      string `json:"-"`
}

const backendCols = `id, name, base_url, COALESCE(api_key,''), enabled, draining, last_probe_at, last_probe_error, server_version, created_at, owner_user_id`

func scanBackend(row interface{ Scan(...any) error }) (*Backend, error) {
	b := &Backend{}
	targets, finalize := backendScanTargets(b)
	if err := row.Scan(targets...); err != nil {
		return nil, err
	}
	finalize()
	return b, nil
}

// backendScanTargets is the single source of truth for the backendCols /
// backendJoinCols scan order: scanBackend and modelBackendScanTargets share
// it, so a reorder or same-width swap can never mis-bind one scan and not
// the other. finalize applies the int→bool conversions after a successful
// Scan.
func backendScanTargets(b *Backend) (targets []any, finalize func()) {
	var key string
	var en, dr int
	targets = []any{
		&b.ID, &b.Name, &b.BaseURL, &key, &en, &dr, &b.LastProbeAt, &b.LastProbeError,
		&b.ServerVersion, &b.CreatedAt, &b.OwnerUserID,
	}
	finalize = func() {
		b.HasKey = key != ""
		b.APIKey = key
		b.Enabled = en != 0
		b.Draining = dr != 0
	}
	return targets, finalize
}

func CreateBackend(db *sql.DB, name, baseURL, apiKey string) (*Backend, error) {
	return CreateBackendWithOwner(db, name, baseURL, apiKey, nil)
}

// CreateBackendWithOwner inserts a backend and, when owner is non-nil, points
// its fairness credit at that user in the same INSERT (ticket #12). The
// owner-existence guard RIDES THE INSERT (#285, the #250 fold shape): the
// UserExists pre-check reads one pooled connection and the write runs on
// another, so a user deleted in between used to raise a raw FK violation —
// a 500 at AdminCreateBackend where the contract answers ErrInvalid/400.
// Inside the statement the deletion can only make the INSERT match zero
// rows, and the existence predicate is the ONLY refusal it admits (a name
// clash still arrives as an error, and an ownerless create satisfies
// "? IS NULL" trivially), so n==0 classifies straight back into the
// documented error without a re-read. The pre-check stays as a fast path
// (disclosed: its mutant survives by design).
func CreateBackendWithOwner(db *sql.DB, name, baseURL, apiKey string, owner *int64) (*Backend, error) {
	if owner != nil {
		ok, err := UserExists(db, *owner)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
		}
	}
	res, err := db.Exec(`INSERT INTO backends(name, base_url, api_key, owner_user_id, created_at)
		SELECT ?,?,?,?,?
		WHERE (? IS NULL OR EXISTS (SELECT 1 FROM users WHERE id=?))`,
		name, strings.TrimRight(baseURL, "/"), nullable(apiKey), owner, now(), owner, owner)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		// The in-statement guard refused: the owner went between the
		// pre-check and the write (the #285 window).
		return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return BackendByID(db, id)
}

// UserExists reports whether a user id is present. Used to validate an
// owner_user_id before a write so the caller gets a clear ErrInvalid instead
// of a raw foreign-key violation from the driver.
func UserExists(db *sql.DB, id int64) (bool, error) {
	var one int
	err := db.QueryRow(`SELECT 1 FROM users WHERE id=?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// SetBackendOwner points a backend's fairness credit at a user (ticket #12):
// usage this backend's own hardware serves is credited to owner in the
// federation ledger, mirroring how a spoke's capacity credits the peer's
// owner. owner nil clears it (back to uncredited hub hardware). The
// owner-existence guard RIDES THE UPDATE (#285, the #250 fold shape): a
// user deleted between the pre-check and the write used to raise a raw FK
// violation — a 500 at the admin PATCH door where the contract splits
// 400/404. Inside the statement the deletion can only make the UPDATE match
// zero rows; the post-write classification read (#250's B.105 pattern — the
// write already happened-or-not, so it cannot reintroduce the race) keeps
// the documented split exactly: a vanished row stays ErrNotFound even when
// the owner went with it (the pre-fold n==0 could not tell those apart
// either), and an owner gone from a live row is ErrInvalid. A clearing
// (owner nil) has no FK exposure — "? IS NULL" is trivially true — so its
// n==0 is the vanished row alone. The pre-check stays as a fast path
// (disclosed: its mutant survives by design).
func SetBackendOwner(db *sql.DB, id int64, owner *int64) (*Backend, error) {
	if owner != nil {
		ok, err := UserExists(db, *owner)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
		}
	}
	res, err := db.Exec(`UPDATE backends SET owner_user_id=? WHERE id=? AND (? IS NULL OR EXISTS (SELECT 1 FROM users WHERE id=?))`,
		owner, id, owner, owner)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		if owner == nil {
			return nil, ErrNotFound
		}
		// Classify the guard refusal with a post-write read: row-gone keeps
		// answering ErrNotFound exactly as the pre-fold n==0 did, owner-gone
		// on a live row is the #285 window.
		var bExists, oExists int
		err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM backends WHERE id=?), (SELECT COUNT(*) FROM users WHERE id=?)`,
			id, *owner).Scan(&bExists, &oExists)
		if err != nil {
			return nil, err
		}
		if bExists == 0 {
			return nil, ErrNotFound
		}
		if oExists == 0 {
			return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
		}
		// Unreachable while the predicate holds: n==0 demanded a refuser
		// (a same-value re-point still counts its matched row — probe-
		// verified, #285). ErrNotFound is the honest last answer.
		return nil, ErrNotFound
	}
	return BackendByID(db, id)
}

func BackendByID(db *sql.DB, id int64) (*Backend, error) {
	b, err := scanBackend(db.QueryRow(`SELECT `+backendCols+` FROM backends WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		b.ModelCount, err = BackendModelCount(db, id)
	}
	return b, err
}

func ListBackends(db *sql.DB) ([]Backend, error) {
	// The trailing column is the EFFECTIVE fairness owner: the explicit
	// owner_user_id, or for a synthetic peer://<id> backend the peer's
	// OWNER. Materialization never writes owner_user_id on the row — the
	// ownership of federated hardware lives on the peers row (that is what
	// the fairness ledger credits through) — so the admin Backends Owner
	// column would otherwise show "—" for every federation backend.
	// Display resolution only: no logic reads OwnerUserID off these rows
	// (the fairness SQL resolves owners itself). hub:// rows (a spoke's
	// view of the hub) have no peers row and stay unowned.
	rows, err := db.Query(`SELECT ` + backendCols + `,
		(SELECT COUNT(*) FROM models m WHERE m.backend_id = backends.id),
		COALESCE(backends.owner_user_id,
			(SELECT p.owner_user_id FROM peers p WHERE 'peer://'||p.id = backends.base_url))
		FROM backends ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Backend{}
	for rows.Next() {
		b := &Backend{}
		targets, finalize := backendScanTargets(b)
		// backendCols plus the trailing ModelCount and effective-owner columns.
		var effOwner sql.NullInt64
		if err := rows.Scan(append(targets, &b.ModelCount, &effOwner)...); err != nil {
			return nil, err
		}
		finalize()
		if effOwner.Valid {
			b.OwnerUserID = &effOwner.Int64
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

func UpdateBackend(db *sql.DB, id int64, name, baseURL *string, apiKey *string, enabled, draining *bool) (*Backend, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if name != nil {
		if _, err := tx.Exec(`UPDATE backends SET name=? WHERE id=?`, *name, id); err != nil {
			if isUniqueErr(err) {
				return nil, fmt.Errorf("%w: backend name taken", ErrConflict)
			}
			return nil, err
		}
	}
	if baseURL != nil {
		if _, err := tx.Exec(`UPDATE backends SET base_url=? WHERE id=?`, strings.TrimRight(*baseURL, "/"), id); err != nil {
			return nil, err
		}
	}
	if apiKey != nil {
		if _, err := tx.Exec(`UPDATE backends SET api_key=? WHERE id=?`, nullable(*apiKey), id); err != nil {
			return nil, err
		}
	}
	if enabled != nil {
		v := 0
		if *enabled {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE backends SET enabled=? WHERE id=?`, v, id); err != nil {
			return nil, err
		}
	}
	if draining != nil {
		v := 0
		if *draining {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE backends SET draining=? WHERE id=?`, v, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return BackendByID(db, id)
}

// DeleteBackend removes an admin backend. #136: the model-count guard and
// the DELETE run in ONE tx — as two autocommit statements a concurrent
// AddModels/CreateModel could attach a model between them, and the DELETE
// then aborted on the raw FK violation (models.backend_id has no cascade,
// FKs are on) that the handler surfaced as a 500 instead of the intended
// ErrConflict. BEGIN IMMEDIATE (DSN _txlock) serializes the writers, so the
// count is true for the delete that follows.
func DeleteBackend(db *sql.DB, id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: backend still has catalog models; remove them first", ErrConflict)
	}
	res, err := tx.Exec(`DELETE FROM backends WHERE id=?`, id)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func BackendModelCount(db *sql.DB, id int64) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, id).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func RecordProbe(db *sql.DB, id int64, probeErr, version *string) error {
	_, err := db.Exec(`UPDATE backends SET last_probe_at=?, last_probe_error=?,
		server_version=COALESCE(?, server_version) WHERE id=?`,
		now(), probeErr, version, id)
	return err
}

// ---------------------------------------------------------------- models

type Model struct {
	ID              int64  `json:"id"`
	BackendID       int64  `json:"backend_id"`
	BackendName     string `json:"backend_name"`
	Name            string `json:"name"`
	UpstreamModel   string `json:"upstream_model"`
	Visibility      string `json:"visibility"`
	Enabled         bool   `json:"enabled"`
	PriceIn         int64  `json:"price_in"`
	PriceOut        int64  `json:"price_out"`
	PriceCacheRead  int64  `json:"price_cache_read"`
	PriceCacheWrite int64  `json:"price_cache_write"`
	// PriceImage (#118): micro-units PER IMAGE — deliberately NOT the
	// per-1M unit the token prices above use (images are discrete events).
	// Mixing the two units puts the ledger out by 10^6; every reader says
	// the unit out loud. 0 = free.
	PriceImage       int64 `json:"price_image"`
	ContextLength    int64 `json:"context_length"`
	ConcurrencyLimit int64 `json:"concurrency_limit"`
	BusyThresholdPct int64 `json:"busy_threshold_pct"`
	// Output-token limits carried from the engine (#37), in the engine's own
	// field names so clients see the same shape through the relay as at the
	// engine: MaxTokensCap is the hard per-request output ceiling,
	// MaxTokensDefault what the engine generates when the client omits
	// max_tokens. 0 = unset; informational in v1 (the relay does not clamp
	// request max_tokens).
	MaxTokensCap     int64   `json:"max_tokens_cap"`
	MaxTokensDefault int64   `json:"max_tokens_default"`
	BenchTokPerS     float64 `json:"bench_tok_per_s"`
	BenchPPTokPerS   float64 `json:"bench_pp_tok_per_s"`
	BenchAt          string  `json:"bench_at"`
	// FedVisibility: 'off' | 'all' | 'allowlist' | 'owner' (federation sharing
	// switch, plan 2026-11-22-relay-federation; ticket #21 widened it).
	// FedUserIDs is the allowlist side: user ids when FedVisibility==
	// "allowlist", empty otherwise (a spoke passes the list through its owner).
	FedVisibility string  `json:"fed_visibility"`
	FedUserIDs    []int64 `json:"fed_user_ids"`
	// FedPeerIDs is the BORROWED-row allowlist side (#116): peer ids when
	// FedVisibility=="allowlist" on a materialized row, empty otherwise.
	// Peer-based on purpose — usernames never cross spokes, so a borrowed
	// row's allowlist names the hub's own peer rows (fed_peer_allowlist).
	FedPeerIDs []int64 `json:"fed_peer_ids"`
	// Alias is the compat name (ticket #24): a second, globally unique name
	// the row also answers to. The materializer moves a renamed federated
	// row's old name here so old clients keep resolving; admins may set it on
	// local models to rename without breaking callers. "" = none.
	Alias string `json:"alias"`
	// FedWireName is the peer's wire name for a materialized row (ticket
	// #52): what forwarding rewrites to, kept separate from Alias so an
	// admin can re-claim the alias for a local nickname without breaking
	// serving. "" on local rows (no peer, no wire name).
	FedWireName string `json:"fed_wire_name"`
	// Admission fast-pass config (ticket #33) — concurrency_limit above is
	// the permanent gate; these knobs shape the priority side. Mode:
	// 'off' | 'owner' | 'allowlist' (who jumps the batch queue).
	// FastpassUserIDs is the allowlist side (local ids; empty unless mode
	// is allowlist). FastpassSchedule is "HH:MM-HH:MM" server-local, "" =
	// all day. FastpassLimit is the dynamic limit while the priority
	// window is armed (0 = dynamic limit off). FastpassSlots is P, the max
	// concurrent priority streams (0 = unlimited).
	FastpassMode     string  `json:"fastpass_mode"`
	FastpassUserIDs  []int64 `json:"fastpass_user_ids"`
	FastpassSchedule string  `json:"fastpass_schedule"`
	FastpassLimit    int64   `json:"fastpass_limit"`
	FastpassSlots    int64   `json:"fastpass_slots"`
	// PricePending (ticket #59): a materialized row whose provider re-pushed
	// different prices. The new prices are NOT applied — they wait in the
	// Pending* fields — and the row does not serve until the admin accepts
	// (applies them) or the provider re-pushes the stored prices (auto-
	// clear). Separate from Enabled on purpose: the frame re-enables rows on
	// every push, so gating on Enabled would let a re-push lift its own gate.
	// Always false on local rows.
	PricePending bool `json:"price_pending"`
	// FedProviderOnline (#113): the PROVIDER's own health verdict for the
	// backend behind a materialized row — "the provider says its engine
	// answers", stamped from the provider's health cache and re-pushed on
	// every health transition. The effective online of a borrowed row is
	// "channel alive AND this flag" (the live view folds both; the
	// federation Servers chips show the flag). Always true on local rows
	// (the health cache probes them directly), and on rows materialized
	// from a pre-#113 provider (absent flag = assume online).
	FedProviderOnline bool `json:"fed_provider_online"`
	// PendingPrice* are the provider's proposed prices while PricePending
	// (micro-units, same shape as Price*). nil = no proposal: the state
	// after a REJECT, where the row stays gated (the mismatch persists until
	// the provider complies) but there is nothing left to apply.
	PendingPriceIn         *int64 `json:"pending_price_in,omitempty"`
	PendingPriceOut        *int64 `json:"pending_price_out,omitempty"`
	PendingPriceCacheRead  *int64 `json:"pending_price_cache_read,omitempty"`
	PendingPriceCacheWrite *int64 `json:"pending_price_cache_write,omitempty"`
	// InputModalities / OutputModalities (#119): what this model eats and
	// produces, over the fixed enum text|image|video|audio (stored CSV,
	// parsed to a sorted deduped set here; unknown stored tokens parse out
	// and never match). The proxy's input gate reads InputModalities as
	// the EFFECTIVE truth — engine claims are never consulted at request
	// time — and /v1/models always emits both arrays. Text is never
	// blocked even if absent (fail-open on text, Decision 3).
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	// ModalitiesSource (#119): 'auto' = nobody chose (discovery seeded or
	// plain default), 'manual' = an admin/owner set the pair. Any admin or
	// owner PATCH flips it to manual; a re-scan never touches modalities;
	// the drawer's re-detect re-seeds and resets to auto.
	ModalitiesSource string `json:"modalities_source"`
	// HasRawEntry (#132): a stored /v1/models entry exists for this row, so
	// the drawer can offer "Report wrong detection" without fetching the
	// body first. Deliberately a BOOLEAN, not the entry: the entry is up to
	// 8 KiB and modelCols rides hot paths (the proxy's catalog scan, group
	// member folds) that must not pay for a diagnostic blob. The body has
	// its own endpoint (GET /api/admin/models/{id}/raw-entry). False on
	// federated rows — the spoke never sees the origin engine's entry.
	HasRawEntry bool `json:"has_raw_entry"`
	// ModelUID (#169) is this box's stable identity for the model: a UUID
	// v4 minted at creation/sync (AddModels, CreateModel) or carried in by
	// a materialization frame, cached here so the usage writer can stamp
	// usage_log.model_uid without a second query. The durable truth is the
	// model_identity table (migration 0045), which outlives the row; this
	// column dies with it. "" = no identity (a pre-#169 row, or a row
	// materialized from a pre-#169 frame). Deliberately NOT an API field:
	// the UUID is internal identity plumbing, not a user-facing surface.
	ModelUID string `json:"-"`
}

const modelCols = `m.id, m.backend_id, b.name, m.name, m.upstream_model, m.visibility, m.enabled,
	m.price_in, m.price_out, m.price_cache_read, m.price_cache_write, m.price_image,
	m.context_length, m.concurrency_limit, m.busy_threshold_pct,
	m.max_tokens_cap, m.max_tokens_default, m.bench_tok_per_s,
	m.bench_pp_tok_per_s, COALESCE(m.bench_at,''), m.fed_visibility,
	COALESCE((SELECT GROUP_CONCAT(fa.user_id) FROM fed_allowlist fa WHERE fa.model_id=m.id), ''),
	COALESCE((SELECT GROUP_CONCAT(fp.peer_id) FROM fed_peer_allowlist fp WHERE fp.model_id=m.id), ''),
	COALESCE(m.alias,''), COALESCE(m.fed_wire_name,''), m.fastpass_mode, m.fastpass_user_ids,
	m.fastpass_schedule, m.fastpass_limit, m.fastpass_slots,
	m.price_pending, m.pending_price_in, m.pending_price_out,
	m.pending_price_cache_read, m.pending_price_cache_write,
	m.fed_provider_online, m.input_modalities, m.output_modalities,
	m.modalities_source, m.raw_entry IS NOT NULL, COALESCE(m.model_uid,'')`

// backendJoinCols is backendCols qualified for joins where backends is b.
const backendJoinCols = `b.id, b.name, b.base_url, COALESCE(b.api_key,''), b.enabled, b.draining,
	b.last_probe_at, b.last_probe_error, b.server_version, b.created_at, b.owner_user_id`

func scanModel(row interface{ Scan(...any) error }) (*Model, error) {
	m := &Model{}
	targets, finalize := modelScanTargets(m)
	if err := row.Scan(targets...); err != nil {
		return nil, err
	}
	finalize()
	return m, nil
}

// modelScanTargets is the single source of truth for the modelCols scan
// order: scanModel and modelBackendScanTargets share it, so a reorder or
// same-width swap inside modelCols can never mis-bind one scan and not the
// other. finalize applies the int→bool conversions after a successful Scan.
func modelScanTargets(m *Model) (targets []any, finalize func()) {
	var en int
	var fedUsers, fedPeers, fpUsers string
	var pricePending int
	var providerOnline int
	var hasRawEntry int
	var pIn, pOut, pCR, pCW sql.NullInt64
	var inCSV, outCSV string
	targets = []any{
		&m.ID, &m.BackendID, &m.BackendName, &m.Name, &m.UpstreamModel, &m.Visibility, &en,
		&m.PriceIn, &m.PriceOut, &m.PriceCacheRead, &m.PriceCacheWrite, &m.PriceImage,
		&m.ContextLength, &m.ConcurrencyLimit, &m.BusyThresholdPct,
		&m.MaxTokensCap, &m.MaxTokensDefault, &m.BenchTokPerS,
		&m.BenchPPTokPerS, &m.BenchAt, &m.FedVisibility, &fedUsers, &fedPeers, &m.Alias,
		&m.FedWireName,
		&m.FastpassMode, &fpUsers, &m.FastpassSchedule, &m.FastpassLimit, &m.FastpassSlots,
		&pricePending, &pIn, &pOut, &pCR, &pCW,
		&providerOnline, &inCSV, &outCSV, &m.ModalitiesSource, &hasRawEntry,
		&m.ModelUID,
	}
	finalize = func() {
		m.Enabled = en != 0
		m.FedUserIDs = parseIDList(fedUsers)
		m.FedPeerIDs = parseIDList(fedPeers)
		m.FastpassUserIDs = parseIDList(fpUsers)
		m.PricePending = pricePending != 0
		m.FedProviderOnline = providerOnline != 0
		m.HasRawEntry = hasRawEntry != 0
		m.PendingPriceIn = nullInt64Ptr(pIn)
		m.PendingPriceOut = nullInt64Ptr(pOut)
		m.PendingPriceCacheRead = nullInt64Ptr(pCR)
		m.PendingPriceCacheWrite = nullInt64Ptr(pCW)
		// Unknown stored tokens parse out of the set (displayed raw is the
		// door's problem to refuse on write; a legacy surprise here must
		// never match or gate — ParseModalities drops it).
		m.InputModalities, _ = ParseModalities(inCSV)
		m.OutputModalities, _ = ParseModalities(outCSV)
		if m.InputModalities == nil {
			m.InputModalities = []string{}
		}
		if m.OutputModalities == nil {
			m.OutputModalities = []string{}
		}
	}
	return targets, finalize
}

// nullInt64Ptr copies a scanned nullable integer into an *int64 (nil for
// NULL) so the Model struct never hands out a pointer into a reused scan
// target.
func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// parseIDList reads the GROUP_CONCAT projection of an id list ("1,7"; the
// query COALESCEs the empty case to ""). Malformed entries are skipped:
// the column is machine-written, a surprise there must not fail the whole
// model scan.
func parseIDList(s string) []int64 {
	out := []int64{}
	if s == "" {
		return out
	}
	for _, part := range strings.Split(s, ",") {
		if n, err := strconv.ParseInt(part, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// modelBackendScanTargets returns the scan targets for modelCols +
// backendJoinCols in exact projection order — shared by scanModelAndBackend
// and scanGroupMember (which prepends its own membership targets), so no
// scan hand-copies the projection.
func modelBackendScanTargets(m *Model, b *Backend) (targets []any, finalize func()) {
	mt, mfin := modelScanTargets(m)
	bt, bfin := backendScanTargets(b)
	targets = append(mt, bt...)
	finalize = func() {
		mfin()
		bfin()
	}
	return targets, finalize
}

// scanModelAndBackend reads modelCols + backendJoinCols from one row: the
// joined shape group members and name resolution share. Backend.ModelCount
// stays zero — the join does not count.
func scanModelAndBackend(row interface{ Scan(...any) error }) (*Model, *Backend, error) {
	m := &Model{}
	b := &Backend{}
	targets, finalize := modelBackendScanTargets(m, b)
	if err := row.Scan(targets...); err != nil {
		return nil, nil, err
	}
	finalize()
	return m, b, nil
}

func CreateModel(db *sql.DB, backendID int64, upstreamModel, name string) (*Model, error) {
	if name == "" {
		name = upstreamModel
	}
	// Guard and insert in one tx (see CreateGroup): the group-name check and
	// the write must not interleave with a concurrent CreateGroup.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := assertNoGroupName(tx, name); err != nil {
		return nil, err
	}
	if err := assertAliasFree(tx, 0, name, false); err != nil {
		return nil, err
	}
	// #169: a manually created model is born with its own identity, exactly
	// like a synced one — the UUID is minted here (the origin), cached on
	// the row and recorded in the durable model_identity table, so a later
	// share publishes it and a receiver's materialized row ties back.
	uid, err := newModelUID()
	if err != nil {
		return nil, err
	}
	res, err := tx.Exec(`INSERT INTO models(backend_id, upstream_model, name, busy_threshold_pct, model_uid) VALUES(?,?,?,80,?)`,
		backendID, upstreamModel, name, uid)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := upsertModelIdentity(tx, uid, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

func ModelByID(db *sql.DB, id int64) (*Model, error) {
	m, err := scanModel(db.QueryRow(`SELECT `+modelCols+` FROM models m JOIN backends b ON b.id=m.backend_id WHERE m.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// ModelNameTakenOnOtherBackend reports whether a model row owned by a
// DIFFERENT backend already carries this display name. Names are unique per
// backend (0010), so a cross-backend clash is legal SQL but an ambiguous
// catalog: the headless bootstrap uses this to refuse to shadow a row it
// does not own.
func ModelNameTakenOnOtherBackend(db *sql.DB, backendID int64, name string) (bool, error) {
	var one int
	err := db.QueryRow(`SELECT 1 FROM models WHERE name=? AND backend_id<>? LIMIT 1`,
		name, backendID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ModelByName resolves an enabled catalog model together with its enabled
// backend. Names are unique per backend since 0010, so several rows can share
// one name: public visibility wins, then the lowest id. Internal members stay
// directly resolvable (pin/debug). Group-aware resolution is ResolveTarget in
// groups.go — this function is the model-only path.
// ModelByName resolves a requested model name to its row: the exact canonical
// name first, then the alias (ticket #24 — a renamed federated row keeps
// answering to its old name, and an admin can give a local model a compat
// name). Public rows win over internal ones at the same precedence level,
// then the lowest id, so a name that several rows could answer to resolves
// deterministically (the same tie-break the pre-alias query used).
// A price-gated row (#59) is NOT resolvable: serving a borrowed row whose
// provider repriced it without local approval is exactly what the gate
// prevents, and the row answers the same 404 as a disabled one — no new
// error shape for the client to learn.
func ModelByName(db *sql.DB, name string) (*Model, *Backend, error) {
	m, b, err := scanModelAndBackend(db.QueryRow(`SELECT `+modelCols+`, `+backendJoinCols+`
		FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE (m.name=? OR m.alias=?) AND m.enabled=1 AND b.enabled=1 AND m.price_pending=0
		ORDER BY CASE WHEN m.name=? THEN 0 ELSE 1 END,
			CASE WHEN m.visibility='public' THEN 0 ELSE 1 END, m.id
		LIMIT 1`, name, name, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	return m, b, err
}

func ListModels(db *sql.DB) ([]Model, error) {
	// #298: the m.id secondary keeps same-name rows (0010 relaxed
	// models.name to UNIQUE(backend_id, name)) in a total order — the
	// idiom ListPublicModels documents further down.
	rows, err := db.Query(`SELECT ` + modelCols + `
		FROM models m JOIN backends b ON b.id=m.backend_id ORDER BY m.name, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Model{}
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// ListPublicModels returns only models visible and usable right now: enabled,
// visibility=public, on an enabled backend — the set the relay lists and
// serves directly. Internal members are hidden but stay requestable by name.
// Price-gated rows (#59) are excluded: the catalog never advertises what
// ResolveTarget refuses to serve (advertised ⇔ resolvable).
// Ordered by name then id so a shared name appears in ModelByName's
// tie-break order (ListPublicCatalog keeps the first, i.e. lowest id).
// For the /v1/models listing that also shows groups use ListPublicCatalog.
func ListPublicModels(db *sql.DB) ([]Model, error) {
	rows, err := db.Query(`SELECT ` + modelCols + `
		FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.enabled=1 AND b.enabled=1 AND m.visibility='public' AND m.price_pending=0
		ORDER BY m.name, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Model{}
	seen := map[string]bool{}
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		// Since 0010 two backends may carry the same name; the public
		// catalog is keyed by name (both callers emit one entry per row),
		// so keep the first row per name — ordered by (name, id), so the
		// lowest id wins, matching ModelByName's tie-break.
		if seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		out = append(out, *m)
	}
	return out, rows.Err()
}

// UpdateModelMeta sets the admin-managed model meta fields (nil = leave).
// A manually set bench speed clears bench_at: the stored value is then a
// configured speed, not a measured benchmark result.
func UpdateModelMeta(db *sql.DB, id int64, contextLength, concurrencyLimit, busyThresholdPct *int64, benchTokPerS, benchPPTokPerS *float64, maxTokensCap, maxTokensDefault *int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateModelMetaTx(tx, id, contextLength, concurrencyLimit, busyThresholdPct,
		benchTokPerS, benchPPTokPerS, maxTokensCap, maxTokensDefault); err != nil {
		return err
	}
	return tx.Commit()
}

func updateModelMetaTx(tx *sql.Tx, id int64, contextLength, concurrencyLimit, busyThresholdPct *int64, benchTokPerS, benchPPTokPerS *float64, maxTokensCap, maxTokensDefault *int64) error {
	if contextLength != nil {
		if _, err := tx.Exec(`UPDATE models SET context_length=? WHERE id=?`, *contextLength, id); err != nil {
			return err
		}
	}
	if concurrencyLimit != nil {
		if _, err := tx.Exec(`UPDATE models SET concurrency_limit=? WHERE id=?`, *concurrencyLimit, id); err != nil {
			return err
		}
	}
	if busyThresholdPct != nil {
		if _, err := tx.Exec(`UPDATE models SET busy_threshold_pct=? WHERE id=?`, *busyThresholdPct, id); err != nil {
			return err
		}
	}
	if benchTokPerS != nil {
		if _, err := tx.Exec(`UPDATE models SET bench_tok_per_s=?, bench_at=NULL WHERE id=?`, *benchTokPerS, id); err != nil {
			return err
		}
	}
	if benchPPTokPerS != nil {
		if _, err := tx.Exec(`UPDATE models SET bench_pp_tok_per_s=?, bench_at=NULL WHERE id=?`, *benchPPTokPerS, id); err != nil {
			return err
		}
	}
	if maxTokensCap != nil {
		if _, err := tx.Exec(`UPDATE models SET max_tokens_cap=? WHERE id=?`, *maxTokensCap, id); err != nil {
			return err
		}
	}
	if maxTokensDefault != nil {
		if _, err := tx.Exec(`UPDATE models SET max_tokens_default=? WHERE id=?`, *maxTokensDefault, id); err != nil {
			return err
		}
	}
	return nil
}

// UpdateModelBench stores the latest benchmark result for a model. A nil PP
// speed (the prefill pass failed) keeps the previously stored value: one
// flaky pass must not wipe a good measurement.
func UpdateModelBench(db *sql.DB, id int64, tokPerS float64, ppTokPerS *float64, at string) error {
	if ppTokPerS == nil {
		_, err := db.Exec(`UPDATE models SET bench_tok_per_s=?, bench_at=? WHERE id=?`, tokPerS, at, id)
		return err
	}
	_, err := db.Exec(`UPDATE models SET bench_tok_per_s=?, bench_pp_tok_per_s=?, bench_at=? WHERE id=?`,
		tokPerS, *ppTokPerS, at, id)
	return err
}

// ModalitySeed (#119): the detected modality values a discovery proposal
// carries for one upstream id. Creation-from-proposal stores them with
// source 'auto' (the seed is a guess, not a choice); rows created without
// a seed keep the column defaults (text/text, auto).
type ModalitySeed struct {
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

// AddModels bulk-inserts discovered upstream ids for one backend in a single
// transaction. A name already taken on this backend is skipped and reported,
// never silently swallowed — as is a name owned by another row's ALIAS
// (ticket #24: two canonical spellings of one name would split resolution).
// The same name on a different backend is a normal
// insert since 0010 (UNIQUE(backend_id, name)): two machines may each serve
// qwen3-coder; grouping them is a later, human decision. A name owned by a
// group is deliberately NOT skipped: a freshly added replica syncing its
// catalog is exactly the row meant to join that group, so the row is created
// and sits shadowed by the group (resolution and the public catalog prefer
// the group) until an admin claims it as a member.
//
// seeds (optional, #119) carries the probe's detected modalities per
// upstream id: a NEW row is born with them (source stays 'auto'). A skipped
// (already-existing) row is never touched — a re-scan does not overwrite
// modalities on existing rows, whether auto-seeded or admin-set.
func AddModels(db *sql.DB, backendID int64, upstreamIDs []string, seeds map[string]ModalitySeed) ([]Model, []string, error) {
	// Validate every seed before the first write (validate-then-mutate):
	// one bogus token must not abort the batch after half of it landed.
	// A seed with both lists empty is no seed at all (the column defaults
	// text/text are the honest birth value); an empty direction keeps the
	// 'text' default too — detection never yields an empty set, and a
	// silently empty CSV here would mean "accepts nothing but text".
	type seedCSV struct{ in, out string }
	compiled := map[string]seedCSV{}
	for mid, s := range seeds {
		if len(s.InputModalities) == 0 && len(s.OutputModalities) == 0 {
			continue
		}
		inCSV, err := ModalitiesCSV(s.InputModalities)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w: %s: %s", ErrInvalid, ErrBadModality, mid, err.Error())
		}
		if inCSV == "" {
			inCSV = ModalityText
		}
		outCSV, err := ModalitiesCSV(s.OutputModalities)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w: %s: %s", ErrInvalid, ErrBadModality, mid, err.Error())
		}
		if outCSV == "" {
			outCSV = ModalityText
		}
		compiled[mid] = seedCSV{inCSV, outCSV}
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	// Alias guard (ticket #24): a discovered id equal to ANOTHER row's alias
	// would create two canonical spellings of one name — the alias rewrite
	// and the plain name would resolve to different rows. Discovery cannot
	// rename an upstream id, so such a name is skipped and reported, exactly
	// like a same-backend name clash. #136: the guard used to be one COUNT
	// per id INSIDE the write tx — N unindexed scans while holding the
	// immediate write lock on a full sync. The alias set is small (only
	// aliased rows carry one), so read it once and check in memory; the
	// verdict per id is identical.
	aliasTaken := map[string]bool{}
	arows, err := tx.Query(`SELECT alias FROM models WHERE alias IS NOT NULL AND alias != ''`)
	if err != nil {
		return nil, nil, err
	}
	for arows.Next() {
		var a string
		if err := arows.Scan(&a); err != nil {
			arows.Close()
			return nil, nil, err
		}
		aliasTaken[a] = true
	}
	err = arows.Err()
	arows.Close()
	if err != nil {
		return nil, nil, err
	}
	var ids []int64
	skipped := []string{}
	for _, mid := range upstreamIDs {
		if aliasTaken[mid] {
			skipped = append(skipped, mid)
			continue
		}
		// busy_threshold_pct=80 explicitly: the column default is 0
		// (SQLite cannot ALTER defaults), and synced models must show the
		// real default like everything else. A detected-modality seed
		// (#119) rides the same INSERT — the row is BORN with its detected
		// values and source 'auto' (the column default), so creation from
		// a proposal never passes through the PATCH door and never flips
		// the source to manual.
		//
		// #169: every synced row is BORN with its own identity — a fresh
		// UUID v4 minted HERE (the origin), cached on the row
		// (models.model_uid) and recorded in the durable model_identity
		// table. A row that already exists (the unique-clash skip below)
		// keeps whatever identity it carries — a pre-#169 row stays NULL
		// until a deletion + re-sync mints a fresh one (owner decision: a
		// re-synced local model does NOT re-link).
		uid, err := newModelUID()
		if err != nil {
			return nil, nil, err
		}
		var res sql.Result
		if sc, ok := compiled[mid]; ok {
			res, err = tx.Exec(`INSERT INTO models(backend_id, upstream_model, name,
				busy_threshold_pct, input_modalities, output_modalities, model_uid) VALUES(?,?,?,80,?,?,?)`,
				backendID, mid, mid, sc.in, sc.out, uid)
		} else {
			res, err = tx.Exec(`INSERT INTO models(backend_id, upstream_model, name, busy_threshold_pct, model_uid) VALUES(?,?,?,80,?)`,
				backendID, mid, mid, uid)
		}
		if err != nil {
			if isUniqueErr(err) {
				skipped = append(skipped, mid)
				continue
			}
			return nil, nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, nil, err
		}
		if err := upsertModelIdentity(tx, uid, id); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	// #136: fetch the created rows in ONE query per chunk instead of N
	// ModelByID round-trips (each a full modelCols read with three
	// correlated subqueries). Chunked so a huge sync stays under SQLite's
	// bound-parameter limit; assembled in ids order so the caller still
	// sees the upstreamIDs order.
	created := make([]Model, 0, len(ids))
	for start := 0; start < len(ids); start += 900 {
		end := min(start+900, len(ids))
		chunk := ids[start:end]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		mrows, err := db.Query(`SELECT `+modelCols+` FROM models m
			JOIN backends b ON b.id=m.backend_id WHERE m.id IN (`+ph+`)`, args...)
		if err != nil {
			return created, skipped, err
		}
		byID := map[int64]*Model{}
		for mrows.Next() {
			m, err := scanModel(mrows)
			if err != nil {
				mrows.Close()
				return created, skipped, err
			}
			byID[m.ID] = m
		}
		err = mrows.Err()
		mrows.Close()
		if err != nil {
			return created, skipped, err
		}
		for _, id := range chunk {
			m, ok := byID[id]
			if !ok {
				// The row vanished between commit and read (a concurrent
				// delete): the same honest answer the per-id loop gave.
				return created, skipped, ErrNotFound
			}
			created = append(created, *m)
		}
	}
	return created, skipped, nil
}

func ModelIDsForBackend(db *sql.DB, backendID int64) (map[string]int64, error) {
	rows, err := db.Query(`SELECT upstream_model, id FROM models WHERE backend_id=?`, backendID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var mid int64
		if err := rows.Scan(&id, &mid); err != nil {
			return nil, err
		}
		out[id] = mid
	}
	return out, rows.Err()
}

func UpdateModel(db *sql.DB, id int64, name *string, enabled *bool, prices [4]*int64) (*Model, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := updateModelTx(tx, id, name, enabled, prices); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

func updateModelTx(tx *sql.Tx, id int64, name *string, enabled *bool, prices [4]*int64) error {
	if name != nil {
		// No-op rename (the UI PUT echoes the current name) must not trip
		// the group guard: a member model legitimately carries the group's
		// name, and rejecting its own name back to the caller would make
		// such rows uneditable.
		var cur string
		if err := tx.QueryRow(`SELECT name FROM models WHERE id=?`, id).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if *name != cur {
			if err := assertNoGroupName(tx, *name); err != nil {
				return err
			}
			if err := assertAliasFree(tx, id, *name, false); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE models SET name=? WHERE id=?`, *name, id); err != nil {
				if isUniqueErr(err) {
					return fmt.Errorf("%w: model name taken", ErrConflict)
				}
				return err
			}
		}
	}
	if enabled != nil {
		v := 0
		if *enabled {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE models SET enabled=? WHERE id=?`, v, id); err != nil {
			return err
		}
	}
	cols := []string{"price_in", "price_out", "price_cache_read", "price_cache_write"}
	for i, p := range prices {
		if p != nil {
			q := fmt.Sprintf(`UPDATE models SET %s=? WHERE id=?`, cols[i])
			if _, err := tx.Exec(q, *p, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// updateModelPriceImageTx writes the per-image price (#118) inside the
// PATCH tx. Separate from updateModelTx's [4] token-price array: that
// signature is UpdateModel's long-standing contract (and the federation
// fold's), and price_image rides a different UNIT (micro-units per image,
// not per 1M), so it travels as its own patch field rather than a fifth
// array slot that would invite the 10^6 unit mix-up.
// Consequence (review #118): the federation fold never carries
// price_image — materialized rows keep 0. That is sound while image
// traffic is explicitly refused over the federation (fedImageRefused,
// #118): a borrowed row has no image price to fold because no peer can
// bill one here. A future image-federation ticket must extend the fold
// AND remove the refusal together, or borrowed image rows bill free.
func updateModelPriceImageTx(tx *sql.Tx, id int64, price *int64) error {
	if price == nil {
		return nil
	}
	// #118 ocr: the [4]-array token path's non-negativity is validated
	// upstream at the door; this separate door validates HERE — a negative
	// per-image price would bill negative cost (free images plus a
	// growing credit) straight into the ledger sum.
	if *price < 0 {
		return fmt.Errorf("%w: price_image must be >= 0", ErrInvalid)
	}
	_, err := tx.Exec(`UPDATE models SET price_image=? WHERE id=?`, *price, id)
	return err
}

// UpdateModelVisibility is the manual visibility editor (admin API): it
// applies 'public' or 'internal' verbatim, ErrInvalid for anything else and
// ErrNotFound for an unknown id. Membership still overrides it: joining a
// group forces internal and leaving restores public (UpdateGroup), so a
// hand-set value on a member survives only until the next membership edit.
// Re-exposing a serving group's member as public is allowed on purpose —
// ResolveTarget keeps the group in front while it can serve.
func UpdateModelVisibility(db *sql.DB, id int64, visibility string) (*Model, error) {
	if visibility != "public" && visibility != "internal" {
		return nil, fmt.Errorf("%w: visibility must be public or internal", ErrInvalid)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := updateModelVisibilityTx(tx, id, visibility); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

func updateModelVisibilityTx(tx *sql.Tx, id int64, visibility string) error {
	res, err := tx.Exec(`UPDATE models SET visibility=? WHERE id=?`, visibility, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// updateModelFastpassTx applies and validates the admission fast-pass
// fields (ticket #33) inside the PATCH transaction. Validation runs against
// the EFFECTIVE post-PATCH values — current row plus this patch — so every
// invariant holds for the state the write produces, in both directions.
//
// THE MASTER-SWITCH RULE: fastpass_mode is the switch, the other four
// columns are its satellites. When the effective mode is "off" the
// satellites are inert at runtime, so the write CLEARS them to defaults
// (user ids, schedule, limit, slots) instead of validating them — a stale
// satellite would be a lie the UI could later re-apply (same rule as
// fed_visibility clearing fed_user_ids), and validating inert columns would
// let a long-dead limit block an unrelated edit (e.g. lowering
// concurrency_limit under mode=off). Values SENT together with mode=off are
// dropped, not rejected: off wins, and the atomic "turn everything off"
// PATCH must never 400.
//
// With the mode on (owner|allowlist):
//   - fastpass_mode ∈ {off, owner, allowlist}; a non-empty schedule must
//     parse as HH:MM-HH:MM (server-local; end < start wraps midnight).
//   - at least one gate: concurrency_limit > 0 OR fastpass_limit > 0 (a
//     fast-pass with no queue in either state does nothing). Zeroing both
//     gates while fast-pass is on is refused the same way.
//   - a non-zero fastpass_limit must be ≥ 1 and ≤ concurrency_limit when
//     that is set (the armed limit may not exceed the permanent one).
//   - a non-zero fastpass_slots must be ≥ 1 and ≤ the model's gate
//     (concurrency_limit, else fastpass_limit when that is the only gate —
//     the runtime clamps P to min(P, fastpass_limit) while armed).
//   - fastpass_user_ids may only be SENT together with mode = allowlist
//     (same pairing rule as fed_user_ids ↔ fed_visibility); moving the mode
//     away from allowlist CLEARS the stored list (mirrors the fed pair).
//
// The concurrency_limit column was already written by updateModelMetaTx in
// this tx, so the read below sees the effective value.
func updateModelFastpassTx(tx *sql.Tx, id int64, p ModelPatch) error {
	touched := p.FastpassMode != nil || p.FastpassUserIDs != nil || p.FastpassSchedule != nil ||
		p.FastpassLimit != nil || p.FastpassSlots != nil || p.ConcurrencyLimit != nil
	if !touched {
		return nil
	}
	var conc, limit, slots int64
	var mode, schedule, idsRaw string
	err := tx.QueryRow(`SELECT concurrency_limit, fastpass_mode, fastpass_limit,
		fastpass_slots, fastpass_schedule, fastpass_user_ids FROM models WHERE id=?`, id).
		Scan(&conc, &mode, &limit, &slots, &schedule, &idsRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if p.FastpassMode != nil {
		mode = *p.FastpassMode
	}
	if p.FastpassLimit != nil {
		limit = *p.FastpassLimit
	}
	if p.FastpassSlots != nil {
		slots = *p.FastpassSlots
	}
	if p.FastpassSchedule != nil {
		schedule = *p.FastpassSchedule
	}
	if mode != admission.ModeOff && mode != admission.ModeOwner && mode != admission.ModeAllowlist {
		return fmt.Errorf("%w: fastpass_mode must be off, owner or allowlist", ErrInvalid)
	}
	// #136: only validated when the gate is ON. With mode off the schedule is
	// an inert column the off branch clears — validating it there let a stale
	// stored value (echoed back by the UI together with fastpass_mode:"off")
	// 400 the atomic "turn everything off" PATCH, contradicting the master-
	// switch rule directly above ("inert columns must not refuse an edit").
	if mode != admission.ModeOff && schedule != "" {
		if _, _, serr := admission.ParseSchedule(schedule); serr != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, serr)
		}
	}

	cols := []string{}
	args := []any{}
	set := func(col string, v any) {
		cols = append(cols, col+"=?")
		args = append(args, v)
	}
	write := func() error {
		if len(cols) == 0 {
			return nil // only concurrency_limit was mentioned: nothing to write
		}
		args = append(args, id)
		_, err := tx.Exec(`UPDATE models SET `+strings.Join(cols, ", ")+` WHERE id=?`, args...)
		return err
	}

	if mode == admission.ModeOff {
		// Master switch off: reset every satellite that is not already at
		// its default. No cross-field validation — inert columns must not
		// refuse an edit (see the rule above).
		if p.FastpassMode != nil {
			set("fastpass_mode", admission.ModeOff)
		}
		if idsRaw != "" {
			set("fastpass_user_ids", "")
		}
		if schedule != "" {
			set("fastpass_schedule", "")
		}
		if limit != 0 {
			set("fastpass_limit", 0)
		}
		if slots != 0 {
			set("fastpass_slots", 0)
		}
		return write()
	}

	// Mode on: full invariant set against the effective values.
	if conc <= 0 && limit <= 0 {
		return fmt.Errorf("%w: fastpass_mode=%s needs concurrency_limit or fastpass_limit above 0", ErrInvalid, mode)
	}
	if limit != 0 {
		if limit < 1 {
			return fmt.Errorf("%w: fastpass_limit must be 0 (dynamic limit off) or ≥ 1", ErrInvalid)
		}
		if conc > 0 && limit > conc {
			return fmt.Errorf("%w: fastpass_limit must not exceed concurrency_limit", ErrInvalid)
		}
	}
	if slots != 0 {
		if slots < 1 {
			return fmt.Errorf("%w: fastpass_slots must be 0 (unlimited) or ≥ 1", ErrInvalid)
		}
		gate := conc
		if gate == 0 {
			gate = limit
		}
		if gate > 0 && slots > gate {
			return fmt.Errorf("%w: fastpass_slots must not exceed the model's limit", ErrInvalid)
		}
	}
	if p.FastpassUserIDs != nil && mode != admission.ModeAllowlist {
		return fmt.Errorf("%w: fastpass_user_ids requires fastpass_mode=allowlist", ErrInvalid)
	}
	if p.FastpassMode != nil {
		set("fastpass_mode", mode)
	}
	if p.FastpassSchedule != nil {
		set("fastpass_schedule", schedule)
	}
	if p.FastpassLimit != nil {
		set("fastpass_limit", limit)
	}
	if p.FastpassSlots != nil {
		set("fastpass_slots", slots)
	}
	switch {
	case p.FastpassUserIDs != nil:
		set("fastpass_user_ids", joinIDList(*p.FastpassUserIDs))
	case mode != admission.ModeAllowlist && idsRaw != "":
		// The mode moved allowlist → owner: the stored list is now a lie
		// (the fed pair clears on the same transition).
		set("fastpass_user_ids", "")
	}
	return write()
}

// joinIDList is parseIDList's inverse: the TEXT id-list column shape
// ("1,7"), empty list = "".
func joinIDList(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// ModelPatch carries every field the admin model PATCH can touch. Nil
// pointers (and FedVisibility == "") leave the field unchanged.
type ModelPatch struct {
	Name    *string
	Enabled *bool
	Prices  [4]*int64
	// PriceImage (#118): the per-image price in micro-units PER IMAGE
	// (not per 1M — see Model.PriceImage). nil = leave alone. Rides the
	// same door as Prices: refused on synthetic rows, editable wherever
	// the token prices are.
	PriceImage       *int64
	Visibility       *string
	ContextLength    *int64
	ConcurrencyLimit *int64
	BusyThresholdPct *int64
	// Output-token limits (#37), nil = leave alone; the caller validates
	// ≥0 (same rule as context_length).
	MaxTokensCap     *int64
	MaxTokensDefault *int64
	BenchTokPerS     *float64
	BenchPPTokPerS   *float64
	FedVisibility    string
	FedUserIDs       *[]int64
	// Alias replaces the compat name (nil = leave alone, "" = clear).
	Alias *string
	// Admission fast-pass (ticket #33), nil = leave alone. The cross-field
	// invariants are validated against the EFFECTIVE post-PATCH values
	// (current row + this patch) inside the transaction — see
	// updateModelFastpassTx — so "zeroing both gates while fast-pass is on"
	// is caught even though the patch only mentions concurrency_limit.
	FastpassMode     *string
	FastpassUserIDs  *[]int64
	FastpassSchedule *string
	FastpassLimit    *int64
	FastpassSlots    *int64
	// InputModalities / OutputModalities (#119): the declared capability
	// arrays (JSON string arrays on the wire). nil = leave alone. Setting
	// EITHER one flips modalities_source to 'manual' — "auto" must mean
	// nobody chose (Decision 5). Unknown enum values are ErrInvalid (→400).
	InputModalities  *[]string
	OutputModalities *[]string
}

// UpdateModelPatch applies a whole admin PATCH in ONE transaction: the
// separate per-field calls it replaces could commit the early fields and
// fail on a later one, leaving a half-applied edit the client was told
// failed. Error taxonomy is the same as the individual calls.
// updateModelAliasTx sets or clears one model's compat alias (ticket #24).
// An alias is a globally unique second name, so it may not collide with any
// other row's name or alias (ErrConflict → 409), and setting a row's alias to
// its own canonical name is rejected as pointless rather than silently
// clearing. Clearing writes NULL: the unique index ignores NULLs, so any
// number of rows may have no alias.
func updateModelAliasTx(tx *sql.Tx, id int64, alias string) error {
	alias = strings.TrimSpace(alias)
	var own string
	if err := tx.QueryRow(`SELECT name FROM models WHERE id=?`, id).Scan(&own); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if alias == own {
		return fmt.Errorf("%w: alias must differ from the model's own name", ErrInvalid)
	}
	if alias != "" {
		if err := assertAliasFree(tx, id, alias, true); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE models SET alias=? WHERE id=?`, nullable(alias), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func UpdateModelPatch(db *sql.DB, id int64, p ModelPatch) (*Model, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := updateModelPatchTx(tx, id, p); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

// updateModelPatchTx is the whole PATCH body, shared by the admin
// UpdateModelPatch and the owner-guarded UpdateModelPatchOwned (#36) so the
// two paths can never drift in field handling or validation. Callers own the
// transaction: the guard SELECT of the owned variant runs in the SAME tx,
// before this, so the guard and the writes cannot interleave with an owner
// change (_txlock=immediate serializes writers).
func updateModelPatchTx(tx *sql.Tx, id int64, p ModelPatch) error {
	if err := updateModelTx(tx, id, p.Name, p.Enabled, p.Prices); err != nil {
		return err
	}
	if err := updateModelPriceImageTx(tx, id, p.PriceImage); err != nil {
		return err
	}
	if p.Alias != nil {
		if err := updateModelAliasTx(tx, id, *p.Alias); err != nil {
			return err
		}
	}
	if p.Visibility != nil {
		if *p.Visibility != "public" && *p.Visibility != "internal" {
			return fmt.Errorf("%w: visibility must be public or internal", ErrInvalid)
		}
		if err := updateModelVisibilityTx(tx, id, *p.Visibility); err != nil {
			return err
		}
	}
	if err := updateModelMetaTx(tx, id, p.ContextLength, p.ConcurrencyLimit,
		p.BusyThresholdPct, p.BenchTokPerS, p.BenchPPTokPerS,
		p.MaxTokensCap, p.MaxTokensDefault); err != nil {
		return err
	}
	if err := updateModelFastpassTx(tx, id, p); err != nil {
		return err
	}
	if err := updateModelModalitiesTx(tx, id, p); err != nil {
		return err
	}
	if p.FedVisibility != "" {
		// PATCH semantics for the allowlist pair: an unmentioned list does
		// not change, so switching to allowlist without naming one keeps the
		// stored list (it may still hold the previous allowlist). Switching
		// to off/all/owner clears it on purpose: those modes share with
		// nobody/everybody/the backend owner, so a stale list would be a lie
		// the UI could later re-apply.
		var ids []int64
		switch {
		case p.FedUserIDs != nil:
			ids = *p.FedUserIDs
		case p.FedVisibility == FedVisAllowlist:
			var ferr error
			if ids, ferr = modelFedAllowlistTx(tx, id); ferr != nil {
				return ferr
			}
		}
		if err := setModelFedVisibilityTx(tx, id, p.FedVisibility, ids); err != nil {
			return err
		}
	}
	return nil
}

// updateModelModalitiesTx applies the declared modality arrays (#119)
// inside the PATCH tx — the shared admin/owner door. Setting either array
// writes it (validated CSV) AND flips modalities_source to 'manual': the
// pair shares one source flag on purpose (Decision 5 — per-field source is
// overkill for two fields, and "auto" must mean nobody chose). A PATCH
// that mentions neither leaves all three columns alone, so a re-scan or an
// unrelated edit can never disturb a row's declared modalities.
func updateModelModalitiesTx(tx *sql.Tx, id int64, p ModelPatch) error {
	if p.InputModalities == nil && p.OutputModalities == nil {
		return nil
	}
	// Read the stored pair first: the direction this PATCH does NOT
	// mention is rewritten unchanged, so one UPDATE carries the whole
	// post-PATCH state (and a missing row answers ErrNotFound here,
	// before any write, whichever direction was mentioned).
	var inCSV, outCSV string
	if err := tx.QueryRow(`SELECT input_modalities, output_modalities FROM models WHERE id=?`, id).
		Scan(&inCSV, &outCSV); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if p.InputModalities != nil {
		if err := ValidateModalities("input_modalities", *p.InputModalities); err != nil {
			return err
		}
		csv, err := ModalitiesCSV(*p.InputModalities)
		if err != nil {
			return err
		}
		inCSV = csv
	}
	if p.OutputModalities != nil {
		if err := ValidateModalities("output_modalities", *p.OutputModalities); err != nil {
			return err
		}
		csv, err := ModalitiesCSV(*p.OutputModalities)
		if err != nil {
			return err
		}
		outCSV = csv
	}
	res, err := tx.Exec(`UPDATE models SET input_modalities=?, output_modalities=?,
		modalities_source=? WHERE id=?`, inCSV, outCSV, ModalitiesManual, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetModelModalitiesAuto writes a freshly detected modality pair and stamps
// the source back to 'auto' (the drawer's re-detect action, #119): the
// values are the engine's/heuristics' again, so "nobody chose" is the truth
// until the next manual edit. Validation is the door's (ErrInvalid on an
// unknown token) so a caller can never seed garbage past the enum.
//
// It is SetModelDetection with no raw entry: the stored evidence of what the
// engine said (#132) is left exactly as it was.
func SetModelModalitiesAuto(db *sql.DB, id int64, in, out []string) (*Model, error) {
	return SetModelDetection(db, id, in, out, nil)
}

// SetModelDetection is SetModelModalitiesAuto plus the raw /v1/models entry
// the pair was read from (#132): the drawer's re-detect writes the guess and
// its evidence in ONE UPDATE, so a modal can never show a pair from one
// probe and the JSON from another. `raw` is the engine's bytes verbatim; the
// bound is the writer's (BoundRawEntry) — an oversized entry lands truncated
// with a marker rather than failing the re-detect. raw == nil or empty means
// "no entry to store, leave the column alone".
func SetModelDetection(db *sql.DB, id int64, in, out []string, raw []byte) (*Model, error) {
	// #119 ocr: re-detect must never persist an empty pair — an empty
	// input set would (via the fail-open rule) admit everything while
	// advertising nothing, and an empty output set is a silent lie on
	// /v1/models. Detection always produces >= [text]; this is the
	// backstop for any other caller.
	if len(in) == 0 || len(out) == 0 {
		return nil, fmt.Errorf("%w: modalities must carry at least one value per direction", ErrInvalid)
	}
	inCSV, err := ModalitiesCSV(in)
	if err != nil {
		return nil, err
	}
	outCSV, err := ModalitiesCSV(out)
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The bound is the writer's, not the caller's: no caller can slip a
	// 4 MiB engine blob past it into the DB (the marker inside the stored
	// text is the trail — internal/store has no logger, and the modal shows
	// the marker to whoever needs to see it).
	stored, _ := BoundRawEntry(raw)
	var res sql.Result
	if stored == "" {
		res, err = tx.Exec(`UPDATE models SET input_modalities=?, output_modalities=?,
			modalities_source=? WHERE id=?`, inCSV, outCSV, ModalitiesAuto, id)
	} else {
		res, err = tx.Exec(`UPDATE models SET input_modalities=?, output_modalities=?,
			modalities_source=?, raw_entry=? WHERE id=?`, inCSV, outCSV, ModalitiesAuto, stored, id)
	}
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

func DeleteModel(db *sql.DB, id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Membership rows first: model_group_members references models(id) and
	// the FK has no cascade — without this the delete aborts with an opaque
	// constraint error for grouped models.
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE model_id=?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM models WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- settings

// GetSetting returns the stored value for key, or ErrNotFound.
// Context-free shim: it delegates to GetSettingContext with
// context.Background(), so a caller that has a ctx to give should call
// that one instead (#274).
func GetSetting(db *sql.DB, key string) (string, error) {
	return GetSettingContext(context.Background(), db, key)
}

// GetSettingContext is GetSetting with a caller context (#274) — the same
// acquisition-queue argument UserByIDContext carries: a cancelled or
// deadline-bound ctx stops the wait instead of parking under a pool wedge.
// The error classes stay distinguishable (ErrNotFound is "unset", anything
// else is a store failure) so fail-closed callers never fold a wedge into
// a default.
func GetSettingContext(ctx context.Context, db *sql.DB, key string) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v, err
}

func SetSetting(db *sql.DB, key, value string) error {
	_, err := db.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// ---------------------------------------------------------------- helpers

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
