// User model settings (ticket #36): the SQL side of the user-scoped model
// surface — models that live on the caller's own backends. Same join-guard
// shape as userbackends.go (#35): the owner predicate rides the backends join
// (models.backend_id → backends.owner_user_id = caller), so a row that is not
// the caller's can only ever MISS the query — ErrNotFound, a plain 404, never
// an existence leak. The guard SELECT of the PATCH runs INSIDE the write tx
// before any field is validated or written (_txlock=immediate serializes
// writers), so a foreign row answers ErrNotFound to every patch, valid or
// not — no validation-error answer ever confirms that an id exists.
// Materialized peer://hub:// rows are excluded even if one ever carried an
// owner (the materializer never writes owner_user_id — defence-in-depth, the
// same rule as the backend guards): the user surface never sees them, so they
// answer 404 like any other not-owned row. A model an admin moves onto another
// backend simply leaves the caller's reach — the join re-decides on every call.
package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// ownModelsJoin is the owner-guarded FROM for the user surface: every query
// here shares the modelCols projection and this join, so list/read/guard can
// never drift apart (ownBackendsWhere carries the owner + non-synthetic
// predicate, one definition shared with #35). Placeholders bind in order:
// the OWNER id first (ownBackendsWhere's b.owner_user_id=?), then the model
// id where the query appends `AND m.id=?` — every call site below binds
// (owner) or (owner, id) in exactly that order.
const ownModelsJoin = `FROM models m JOIN backends b ON b.id=m.backend_id WHERE ` + ownBackendsWhere

// ListModelsByOwner returns every catalog model whose backend the caller
// owns — the user model surface's list. Admin-owned and other users' rows,
// and materialized rows, never appear.
func ListModelsByOwner(db *sql.DB, owner int64) ([]Model, error) {
	// #298: m.id secondary — two of the caller's own backends may each
	// carry a same-name row; the tie must not fall to scan order.
	rows, err := db.Query(`SELECT `+modelCols+` `+ownModelsJoin+` ORDER BY m.name, m.id`, owner)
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

// ModelOwnedBy reads one model the caller owns — the full row, the shape the
// PATCH handler needs for effective-value validation. Another user's row, an
// admin-owned row, a materialized row, or a missing id is ErrNotFound: the
// handlers answer all four with the same 404.
func ModelOwnedBy(db *sql.DB, id, owner int64) (*Model, error) {
	m, err := scanModel(db.QueryRow(`SELECT `+modelCols+` `+ownModelsJoin+` AND m.id=?`, owner, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// UpdateModelPatchOwned applies the user-writable field set to a model on the
// caller's own backend. The field set is the admin ModelPatch MINUS the
// platform fields (name, bench speeds): those are catalog/routing identity
// and stay admin-only — a patch that carries one is a caller bug and is
// refused here too (defense in depth), so no future caller can smuggle a
// rename through the user path. The alias (#52) moved INTO the owner set: a
// local second name for a model on the owner's own backend is the owner's
// business — the guard SELECT below already excludes foreign and materialized
// rows, so an owner alias can never reach a peer's row. The guard SELECT runs
// first, in the write tx, before any validation or write; every field rule of
// the admin PATCH (fast-pass invariants, fed allowlist pairing, visibility
// enum) then applies unchanged through updateModelPatchTx. The final re-read
// carries the same guard, so even a field-less PATCH answers ErrNotFound for
// a foreign row.
func UpdateModelPatchOwned(db *sql.DB, id, owner int64, p ModelPatch) (*Model, error) {
	if p.Name != nil || p.BenchTokPerS != nil || p.BenchPPTokPerS != nil {
		return nil, fmt.Errorf("%w: name and bench speeds are admin-only model fields", ErrInvalid)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRow(`SELECT 1 `+ownModelsJoin+` AND m.id=?`, owner, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := updateModelPatchTx(tx, id, p); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelOwnedBy(db, id, owner)
}
