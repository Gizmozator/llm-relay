// The fairness Local column (ticket #56): what an account consumed on
// SERVER-OWNED capacity — the relay's own engines, free inside its
// federation family (#47). The fairness ledger deliberately never books
// this traffic (nobody is charged, nobody earns), which left it invisible
// everywhere but the Usage page; this column surfaces it as display-only
// context beside the ledger, mirroring the OWN column (fedown.go).
//
// HARD RULE (same as OWN): display-only — a separate read path that nothing
// folds into the ledger, so it never CHANGES served, consumed or net, and
// the red limit keeps gating on that net alone. The rows are disjoint from
// the ledger by construction: the ledger's local passes require an owned
// backend (hub) or skip the server-owned hub:// rows (spoke, pass 4's
// serverOwnedFreeWhereB exemption) — this column reads exactly the
// complement the ledger exempts. #177 closed the one shape where that failed:
// a row whose backend LOST its owner is still booked by the ledger through
// its #173 stamp, so a stamped row is excluded here rather than being read
// by a column and a pass at once.
//
// What counts as "server-owned" differs by role, matching #47:
//
//   - Hub (FedServerOwnedUsageHub): plain (unstamped) rows whose backend
//     has NO fairness owner (backends.owner_user_id IS NULL) and that carry
//     no #173 serving-owner stamp either (#177) — "a backend with no owner
//     is server-owned" (fairness.md): the relay itself owns that capacity,
//     and a stamp is proof that some account's hardware served the row.
//     Synthetic backends are excluded even when unowned:
//     they are someone else's capacity seen from here.
//
//   - Spoke (FedServerOwnedUsageSpoke): plain rows on hub:// materialized
//     models carrying the server-owned flag — exactly serverOwnedWhereB,
//     the positive form of the ledger's exemption (serverOwnedFreeWhereB),
//     so the column shows precisely the consumption the ledger stays
//     silent about. A flagged peer:// row is ANOTHER spoke's capacity
//     (billed normally, already in the ledger) and stays out — the
//     scheme-scope rides the shared const.
//
// Both variants take the same `since`/`until` window as FedUserTotals so
// the column covers exactly the window the table shows. Rows with no local
// user (anonymous, or a spoke's incoming served rows) belong to no account
// and are never listed. Rows whose model or backend row was hard-deleted
// since drop out on both roles: the predicate is load-bearing (it reads the
// owner / the flag), so an unprovable row is not claimed — the INNER join
// is honest here. userID 0 = every account; otherwise only that user's
// entry (the personal view).
package store

import (
	"context"
	"database/sql"
)

// FedServerOwnedEntry is one account's Local rollup for the fairness
// column. UserID distinguishes entries whose label collapsed to
// '(deleted user)'.
type FedServerOwnedEntry struct {
	UserID int64     `json:"user_id"`
	User   string    `json:"user"`
	Counts FedCounts `json:"counts"`
}

// FedServerOwnedUsageHub is the hub variant of the Local column:
// per-account consumption on the relay's own unowned backends. See the
// package comment for the definition and the display-only hard rule.
//
// ctx bounds the read (#187) — the same contract store.FedUserTotals
// carries: a reader who navigates away releases the pooled connection.
func FedServerOwnedUsageHub(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedServerOwnedEntry, error) {
	return fedServerOwnedUsage(ctx, db, since, until, userID, false)
}

// FedServerOwnedUsageSpoke is the spoke variant of the Local column:
// per-account consumption on the hub's server-owned (family-free) capacity.
// See the package comment for the definition and the display-only hard rule.
func FedServerOwnedUsageSpoke(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedServerOwnedEntry, error) {
	return fedServerOwnedUsage(ctx, db, since, until, userID, true)
}

// fedServerOwnedUsage is the shared rollup behind both variants: one range
// scan + join + GROUP BY over the window (the same shape as the OWN
// column's read — no per-row subquery), folding per consuming account.
// spoke selects the hub:// server-owned-flag predicate over the hub's
// unowned-backend predicate.
func fedServerOwnedUsage(ctx context.Context, db *sql.DB, since, until string, userID int64, spoke bool) ([]FedServerOwnedEntry, error) {
	where := `u.fed_direction = '' AND u.ts >= ? AND u.user_id IS NOT NULL AND u.user_id > 0`
	if spoke {
		// The positive form of the ledger's #47 exemption — interpolate the
		// ONE const (pinned by TestServerOwnedPredicateShared) so the
		// column can never drift from what the ledger exempts.
		where += ` AND (` + serverOwnedWhereB + `)`
	} else {
		// Hub: no owner ⇒ the relay itself owns the backend (#47). The
		// synthetic exclusion keeps a peer:// or hub:// row out even when
		// unowned: from here that is somebody else's capacity.
		//
		// #177: and a row carrying a #173 stamp is not server-owned capacity
		// either. `b.owner_user_id IS NULL` answers "does this backend have an
		// owner NOW", which is not the question the column asks — an operator
		// cleared the owner (`SetBackendOwner(…, nil)`) or deleted the owning
		// account (`DeleteUser` nulls every backend it held), and the rows
		// written while it still had one keep that owner in their own stamp:
		// `ServedOwnerOf` only ever writes one for a backend that HAD an owner.
		// Claiming such a row here double-counted it, twice over: the hub's OWN
		// read falls back to that same stamp (#175) and claims it for the
		// former owner, and when the stamp names a DIFFERENT account the
		// ledger's cross-user pass books it as consumed (#173) — so one row
		// landed in two columns of `consumed + Own + Local + stampedServed`.
		//
		// Dropping every stamped row is one-sided, not a trade: a stamped row
		// always has exactly one other claimer — OWN when the stamp names the
		// consumer (that is OWN's own predicate), pass 3 when it names anyone
		// else (that is `servedOwnerU IS NOT NULL AND u.user_id != servedOwnerU`,
		// and the two arms are mutually exclusive) — so no row loses its only
		// claimer. The unstamped half of a cleared backend stays: nothing else
		// can claim it, and it is what an over-broad "exclude the whole
		// backend" version of this rule would silently lose.
		//
		// The spoke variant below needs no such term: its predicate is
		// scheme-scoped to `hub://` rows and no writer ever stamps a synthetic
		// backend (#136, and migration 0046 repeats the refusal), so it can
		// never meet a stamped row.
		where += ` AND b.owner_user_id IS NULL AND u.served_owner_user_id IS NULL` +
			` AND NOT (` + syntheticWhereB + `)`
	}
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	if userID != 0 {
		where += ` AND u.user_id = ?`
		args = append(args, userID)
	}
	rows, err := db.QueryContext(ctx, `SELECT u.user_id, COALESCE(us.username,'(deleted user)'), `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = u.user_id
		WHERE `+where+`
		GROUP BY u.user_id, us.username ORDER BY 2, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FedServerOwnedEntry{}
	for rows.Next() {
		var e FedServerOwnedEntry
		if err := rows.Scan(&e.UserID, &e.User, &e.Counts.Requests, &e.Counts.Prompt,
			&e.Counts.Completion, &e.Counts.Cached, &e.Counts.CacheWrite,
			&e.Counts.CostMicro); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
