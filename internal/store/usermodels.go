// User model settings (ticket #36): the SQL side of the user-scoped model
// surface — models that live on the caller's own backends. Same join-guard
// shape as userbackends.go (#35): the owner predicate rides the backends join
// (models.backend_id → backends.owner_user_id = caller), so a row that is not
// the caller's can only ever MISS the query — ErrNotFound, a plain 404. The
// guard SELECT of the PATCH runs INSIDE the write tx before any
// FIELD-DEPENDENT validation or write (_txlock=immediate serializes
// writers), so on these guard-SELECT/id-probe paths no FIELD-DEPENDENT
// validation error ever confirms that an id exists. Two
// ownership-independent refusals sit AHEAD of that guard — a malformed JSON
// body dies at the HTTP door (400) before the handler reads any row, and the
// store refuses the admin-only platform fields before its guard SELECT —
// and both fire without consulting the row at all, identically for foreign
// and owned ids alike, so neither leaks existence; a decodable patch naming
// no platform field still meets an ownership guard first (the handler's row
// read at the door, the guard SELECT in the store), and a foreign row
// answers a uniform 404 before any field rule can speak.
// Materialized peer://hub:// rows are excluded even if one ever carried an
// owner (the materializer never writes owner_user_id — defence-in-depth, the
// same rule as the backend guards): the user surface never sees them, so they
// answer 404 like any other not-owned row. A model an admin moves onto another
// backend simply leaves the caller's reach — the join re-decides on every call.
//
// SCOPE OF THE PROMISE ABOVE (#303, successor to the #299 triage): it covers
// ROW-IDENTITY probes — it does not cover namespace OCCUPANCY, and two sibling
// doors let a prober learn that a string is claimed by SOMEONE invisible to
// them. Both are documented residual risk of keeping a globally unique alias
// namespace (#299 exit (c)), disclosed here so no reader inherits a blanket
// "never an existence leak":
//   - assertAliasFree (groups.go) — in its ALIAS arm, the one the tenant
//     PATCH reaches — counts every OTHER model row whose name or alias is
//     the candidate string, plus any NON-EMPTY group carrying it, with no
//     owner, visibility or synthetic-row filter. (Its rename arm is
//     narrower: other rows' ALIASES only — no name, no group arm; a model
//     NAME landing on a group-owned name is the separate assertNoGroupName
//     guard.) models carries no owner column at all (ownership rides
//     backends.owner_user_id, migration 0017), and the DB's unique index is
//     (backend_id, alias)-scoped (migration 0022) — the DB would physically
//     allow the same alias on two different backends, so global alias
//     uniqueness is APP-enforced only.
//     A collision then answers ErrConflict, rendered one fixed
//     way per mentioned field ("alias already in use") and naming no owner,
//     no id and — in the alias arm — not even which category collided,
//     whether the claimant is the prober's own row, another tenant's
//     internal/private row absent from their catalog, or an ownerless
//     materialized peer:// row: subtracting one's own visible namespace
//     reveals that a FOREIGN claim exists. One occupancy bit per probe; a
//     per-owner count would split or hijack resolution (the harm the guard's
//     design note documents), so the bit is inherent, not a defect.
//   - AddModels (store.go) reads ALL aliases with no owner scope and puts
//     every discovered id equal to someone's alias into its skipped list —
//     the claimed name surfaces through that door with no attribution either.
//
// Neither channel carries ownership anywhere on the wire, and nothing a
// tenant can browse compensates: the public catalog projection (GET
// /api/models) carries no alias or owner fields, and /v1/models stamps
// owned_by with the constant "llm-relay" — so a tenant cannot look up WHO
// holds a claimed name; the signal stops at "claimed by someone".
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
