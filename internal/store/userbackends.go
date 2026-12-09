// Self-service user backends (ticket #35): the SQL side of the user-owned
// registration surface. Every mutation carries the owner INSIDE its WHERE
// clause — the same join-guard shape the federation share checks use — so a
// wrong id can only ever miss the row (ErrNotFound → a plain 404, no
// existence leak), never touch another user's hardware. Reads apply the
// same predicate, and materialized peer://hub:// rows are excluded even if
// one ever carried an owner: the materializer never writes owner_user_id
// (federated hardware is owned through the peers table), so the exclusion
// is defence-in-depth, not a behaviour change. Every query here aliases the
// table as b so it can share syntheticWhereB with the rest of the package.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ownBackendsWhere is the owner + non-synthetic predicate every self-service
// query shares (one definition, so list/count/guard can never drift apart).
// Placeholders bind in order: owner id first.
const ownBackendsWhere = `b.owner_user_id=? AND NOT (` + syntheticWhereB + `)`

// ListBackendsByOwner returns the caller's own backends (fairness owner =
// userID), model counts included, synthetic federation rows excluded.
func ListBackendsByOwner(db *sql.DB, userID int64) ([]Backend, error) {
	rows, err := db.Query(`SELECT `+backendCols+`,
		(SELECT COUNT(*) FROM models m WHERE m.backend_id = b.id)
		FROM backends b WHERE `+ownBackendsWhere+` ORDER BY b.name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Backend{}
	for rows.Next() {
		b := &Backend{}
		targets, finalize := backendScanTargets(b)
		if err := rows.Scan(append(targets, &b.ModelCount)...); err != nil {
			return nil, err
		}
		finalize()
		out = append(out, *b)
	}
	return out, rows.Err()
}

// BackendOwnedBy reads one backend the caller owns — the full row (the API
// key included, for the probe flow). Another user's row, a synthetic row,
// or a missing one is ErrNotFound: the handlers answer all three with the
// same 404, so probing cannot distinguish "exists" from "not yours".
func BackendOwnedBy(db *sql.DB, id, owner int64) (*Backend, error) {
	b, err := scanBackend(db.QueryRow(`SELECT `+backendCols+`
		FROM backends b WHERE b.id=? AND `+ownBackendsWhere, id, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		b.ModelCount, err = BackendModelCount(db, id)
	}
	return b, err
}

// CountBackendsByOwner counts the user's own backends — the USER_BACKENDS_MAX
// cap input. Synthetic rows never count (they are never user-owned).
func CountBackendsByOwner(db *sql.DB, userID int64) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM backends b WHERE `+ownBackendsWhere, userID).Scan(&n)
	return n, err
}

// CreateBackendWithOwnerCapped inserts a user-owned backend ONLY while the
// owner is still under limit AND still exists. BOTH preconditions ride the
// ONE INSERT statement. A separate CountBackendsByOwner + CreateBackendWithOwner
// is a TOCTOU — the create limiter is a token bucket that admits bursts, so N
// concurrent POSTs all read "one below the cap" and all insert, sailing past
// USER_BACKENDS_MAX — and SQLite serializes the single statement, so the cap
// holds under any concurrency. The owner-existence predicate (#250) closes
// the same window on the FK: the UserExists check above reads one pooled
// connection and the INSERT runs on another, so a user deleted in between
// used to raise a raw FK violation — a 500 where the contract answers
// ErrInvalid/400. Inside the statement the deletion can only make the INSERT
// match zero rows; the refusal is then classified back into the two
// documented errors. limit <= 0 = uncapped (delegates); errors mirror
// CreateBackendWithOwner plus ErrCapFull when the cap is reached.
func CreateBackendWithOwnerCapped(db *sql.DB, name, baseURL, apiKey string, owner int64, limit int) (*Backend, error) {
	if limit <= 0 {
		return CreateBackendWithOwner(db, name, baseURL, apiKey, &owner)
	}
	ok, err := UserExists(db, owner)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
	}
	res, err := db.Exec(`INSERT INTO backends(name, base_url, api_key, owner_user_id, created_at)
		SELECT ?,?,?,?,?
		WHERE EXISTS (SELECT 1 FROM users WHERE id=?)
		  AND (SELECT COUNT(*) FROM backends b WHERE `+ownBackendsWhere+`) < ?`,
		name, strings.TrimRight(baseURL, "/"), nullable(apiKey), owner, now(), owner, owner, limit)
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
		// A guard INSIDE the statement refused the write: classify which one
		// fired so the caller keeps the documented split — owner gone (deleted
		// after the pre-check, the #250 window) is ErrInvalid, otherwise the
		// cap is what held. The classification read cannot reintroduce the
		// race: the write already happened-or-not inside the statement.
		ok, err := UserExists(db, owner)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: owner user does not exist", ErrInvalid)
		}
		return nil, ErrCapFull
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return BackendByID(db, id)
}

// UpdateBackendOwned applies the user-writable field set (name, base_url,
// api_key, enabled — owner reassignment and draining stay admin-only and
// never reach this function) to a row the caller owns. The guard SELECT and
// every UPDATE carry the owner in WHERE (join-guard pattern): a row that is
// not the caller's affects 0 rows and the whole PATCH rolls back as
// ErrNotFound. The write tx serializes concurrent writers, so the guard and
// the writes cannot interleave with an owner change. The final re-read
// applies the same guard, so even a field-less PATCH answers 404 for a
// foreign row.
func UpdateBackendOwned(db *sql.DB, id, owner int64, name, baseURL *string, apiKey *string, enabled *bool) (*Backend, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRow(`SELECT 1 FROM backends b WHERE b.id=? AND `+ownBackendsWhere, id, owner).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	guard := ` WHERE id=? AND owner_user_id=?`
	if name != nil {
		if _, err := tx.Exec(`UPDATE backends SET name=?`+guard, *name, id, owner); err != nil {
			if isUniqueErr(err) {
				return nil, fmt.Errorf("%w: backend name taken", ErrConflict)
			}
			return nil, err
		}
	}
	if baseURL != nil {
		if _, err := tx.Exec(`UPDATE backends SET base_url=?`+guard, strings.TrimRight(*baseURL, "/"), id, owner); err != nil {
			return nil, err
		}
	}
	if apiKey != nil {
		if _, err := tx.Exec(`UPDATE backends SET api_key=?`+guard, nullable(*apiKey), id, owner); err != nil {
			return nil, err
		}
	}
	if enabled != nil {
		v := 0
		if *enabled {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE backends SET enabled=?`+guard, v, id, owner); err != nil {
			return nil, err
		}
	}
	// #136: the final guarded re-read runs INSIDE the tx, before Commit.
	// The post-commit BackendOwnedBy(db, …) was a separate snapshot: a
	// concurrent admin delete or ownership change between the Commit and
	// that read answered ErrNotFound (or returned a row that no longer
	// reflects this write) for a PATCH that actually succeeded. Same guard
	// (ownBackendsWhere), ModelCount counted on the same executor.
	b, err := scanBackend(tx.QueryRow(`SELECT `+backendCols+`
		FROM backends b WHERE b.id=? AND `+ownBackendsWhere, id, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, id).Scan(&b.ModelCount); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return b, nil
}

// DeleteBackendOwned removes the caller's own backend. The owner+synthetic
// guard SELECT runs FIRST — before the catalog check — because the 409 would
// otherwise be an oracle: a foreign backend that has catalog models would
// answer 409 instead of 404, leaking "this id exists and has models" to an
// id-enumerating caller. Guard first, so every not-owned id is a uniform
// ErrNotFound on every verb. Only then the same catalog guard as the admin
// delete: models must be removed first (409) — a user cannot silently take
// the shared catalog down with their machine. The DELETE itself still carries
// the owner guard, so nothing slips through even if state shifts in between.
//
// #136: guard, count and DELETE run in ONE tx. As three separate statements
// a model added between the count and the DELETE made the DELETE abort on
// the models.backend_id FK (enforced via the DSN) with a raw SQLite error —
// the backend survived but the caller got an opaque 500 instead of the
// documented 409. BEGIN IMMEDIATE serializes against the model-add, so the
// count is true for the delete that follows and the answer is ErrConflict.
func DeleteBackendOwned(db *sql.DB, id, owner int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRow(`SELECT 1 FROM backends b WHERE b.id=? AND `+ownBackendsWhere, id, owner).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: backend still has catalog models; remove them first", ErrConflict)
	}
	res, err := tx.Exec(`DELETE FROM backends WHERE id=? AND owner_user_id=?
		AND base_url NOT LIKE 'peer://%' AND base_url NOT LIKE 'hub://%'`, id, owner)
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
