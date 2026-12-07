// The fairness OWN column (ticket #29 as the "Local" column; renamed OWN in
// ticket #56 so the name says what the data is): what an account consumed on
// hardware it OWNS over the window, shown beside the served/consumed ledger
// so "I served 50M to others but ran 200M myself" reads at a glance. The
// real Local column — server-owned capacity, the relay's own engines free
// inside the family — is the sibling read in fedserverowned.go.
//
// HARD RULE: OWN is display-only — a separate read path that nothing folds
// into the ledger, so it never CHANGES served, consumed or net anywhere, and
// the red limit keeps gating on that net alone. (On a hub the OWN set is
// also disjoint from the ledger — self-use is excluded there by definition.
// On a spoke it deliberately overlaps the cross-user local traffic the
// ledger already books as served/consumed: same rows, shown as context,
// never double-entered by this column.)
//
// What counts as "own" differs by role, matching how each box's ledger
// already treats its hardware:
//
//   - Hub (FedOwnUsageHub): self-use rows — a plain (unstamped) row whose
//     backend has a fairness owner and the owner IS the consuming user.
//     Exactly the set FedUserTotals' local pass deliberately excludes from
//     the net ("serving yourself is neither contribution nor consumption").
//     Cross-user local traffic is NOT Own here — the ledger already shows
//     it as served/consumed, and double-listing it would read as extra
//     context it does not carry. Ownerless (server-owned) backends are out
//     (no owner whose hardware this was — that is the Local column's set),
//     and so are synthetic backends even when owned: their owner's hardware
//     never served the traffic, the remote side did.
//
//   - Spoke (FedOwnUsageSpoke): the account's usage on this box's own
//     (non-synthetic) backends, whoever owns them — self-use AND cross-user
//     local traffic AND ownerless backends. On a spoke "own" is box-scoped:
//     the spoke's own engines vs the federated (hub-hosted) ones, and the
//     spoke rollup already carries cross-user local traffic in its ledger,
//     so the column follows the same box-local boundary: the only exclusion
//     is synthetic (peer://… or hub://…) backends — and, since #136, rows
//     whose model or backend no longer exists: an INNER join, so a row that
//     cannot be PROVEN non-synthetic is not claimed (the deleted row was
//     most likely a pruned materialized one — hub-hosted traffic).
//
// Both variants take the same `since`/`until` window as FedUserTotals (UTC
// RFC3339 text, lexicographic >= / <, "" until = open) so the column always
// covers exactly the window the table shows. Rows with no local user
// (anonymous, or a spoke's incoming served rows) belong to no account and
// are never listed. Rows whose model or backend row was hard-deleted since:
// neither variant can call them own — the hub variant has no owner to match
// (the join drops them), and the spoke variant cannot prove the traffic ran
// on this box's engines (a deleted materialized row was hub-hosted traffic;
// #136 made the spoke join INNER for exactly that reason). userID 0 = every
// account; otherwise only that user's entry (the personal view).
package store

import "database/sql"

// FedOwnUsageEntry is one account's OWN rollup for the fairness column.
// UserID distinguishes entries whose label collapsed to '(deleted user)'.
type FedOwnUsageEntry struct {
	UserID int64     `json:"user_id"`
	User   string    `json:"user"`
	Counts FedCounts `json:"counts"`
}

// FedOwnUsageHub is the hub variant of the OWN column: per-account
// self-use (plain rows on a backend owned by the consuming user). See the
// package comment for the definition and the display-only hard rule.
func FedOwnUsageHub(db *sql.DB, since, until string, userID int64) ([]FedOwnUsageEntry, error) {
	return fedOwnUsage(db, since, until, userID, true)
}

// FedOwnUsageSpoke is the spoke variant of the OWN column: per-account
// usage on this box's own (non-synthetic) backends, including cross-user
// local traffic. See the package comment for the definition and the
// display-only hard rule.
func FedOwnUsageSpoke(db *sql.DB, since, until string, userID int64) ([]FedOwnUsageEntry, error) {
	return fedOwnUsage(db, since, until, userID, false)
}

// fedOwnUsage is the shared rollup behind both variants: one range scan +
// join + GROUP BY over the window (the same shape as the FedUserTotals
// passes — no per-row subquery), folding per consuming account.
// selfUseOnly narrows the hub variant to owner == consumer rows.
func fedOwnUsage(db *sql.DB, since, until string, userID int64, selfUseOnly bool) ([]FedOwnUsageEntry, error) {
	where := `u.fed_direction = '' AND u.ts >= ? AND u.user_id IS NOT NULL AND u.user_id > 0`
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	// #169: resolve the model through the identity table first — a row
	// whose models row died but whose identity survived re-attributes to
	// the re-materialized row (COALESCE falls back to u.model_id for every
	// NULL / unmatched uid, so pre-#169 rows behave exactly as today). The
	// join stays INNER: an unresolvable row is still not claimed.
	join := `LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id`
	if selfUseOnly {
		// Hub: the join is load-bearing (it carries the owner), so an INNER
		// join drops nothing that should count — a row whose model or backend
		// was hard-deleted has no owner to match, so it is not self-use.
		where += ` AND b.owner_user_id IS NOT NULL AND u.user_id = b.owner_user_id
			AND NOT (` + syntheticWhereB + `)`
	} else {
		// Spoke: the exclusion is load-bearing (#136), so the join is an
		// INNER one — a row whose model or backend was hard-deleted cannot
		// be PROVEN to have run on this box's own engines. Consuming a
		// hub-hosted model is an unstamped row on a synthetic backend (that
		// is why the exclusion exists at all), and materialized rows are
		// hard-deleted by the prune and teardown sweeps with no FK on
		// usage_log.model_id — with the old LEFT join + b.id IS NULL those
		// remote rows fell into OWN, inflating the column with traffic that
		// ran on the hub. Same honest stance as the Local column
		// (fedserverowned.go): an unprovable row is not claimed.
		where += ` AND NOT (` + syntheticWhereB + `)`
	}
	if userID != 0 {
		where += ` AND u.user_id = ?`
		args = append(args, userID)
	}
	rows, err := db.Query(`SELECT u.user_id, COALESCE(us.username,'(deleted user)'), `+fedCountAggs+`
		FROM usage_log u
		`+join+`
		LEFT JOIN users us ON us.id = u.user_id
		WHERE `+where+`
		GROUP BY u.user_id, us.username ORDER BY 2, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FedOwnUsageEntry{}
	for rows.Next() {
		var e FedOwnUsageEntry
		if err := rows.Scan(&e.UserID, &e.User, &e.Counts.Requests, &e.Counts.Prompt,
			&e.Counts.Completion, &e.Counts.Cached, &e.Counts.CacheWrite,
			&e.Counts.CostMicro); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
