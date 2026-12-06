// The fairness panel's Total column (ticket #146): each account's ACTUAL
// spend in the window — the same quantity the Usage page reports for that
// account — so the fairness table is self-sufficient and nobody has to open a
// second page to check whether Net is the money or only a score about it.
//
// The hard rule here is the one #95 and #106 already taught: the number must
// come from the Usage page's OWN aggregation, not from a hand-copied
// SUM(cost_total) with its own filter. So this file writes no SQL against
// usage_log at all — it calls SummarizeUsage with the per-account id bucket
// (groupExprs["user_id"]) and the same window the ledger used, and reshapes
// the buckets. If the Usage page's definition of "spend" ever changes, this
// column changes with it, which is the whole point.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
)

// FedSpendEntry is one account's actual spend in the window, shaped like the
// other fairness context columns (Own/Local) so the panel folds it the same
// way. UserID is the aggregation key: deleted users share the '(deleted user)'
// label and must stay distinct entries.
type FedSpendEntry struct {
	UserID int64     `json:"user_id"`
	User   string    `json:"user"`
	Counts FedCounts `json:"counts"`
}

// FedUserSpend is the fairness panel's Total column: what each account
// actually spent in [since, until) — served-side rows included, whichever
// transport the traffic took, whichever backend served it. That is exactly
// what makes it differ from Consumed: Consumed is the fairness fold (cross-
// account traffic only), this is the money.
//
// userID 0 = every account (the admin fairness table); otherwise only that
// account (the personal view). Rows with no local user (user_id 0/NULL —
// anonymous or a spoke's incoming served rows) belong to no account and are
// not listed.
//
// It fails rather than under-reports: the grouped aggregation bounds its
// bucket list (usageGroupCap), and a silently missing account would read as
// "spent nothing" — the exact class of wrong number #146 is about.
func FedUserSpend(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedSpendEntry, error) {
	f := &UsageFilter{Since: since, Until: until, UserID: userID, AllUsers: userID == 0}
	_, groups, truncated, err := SummarizeUsage(ctx, db, f, "user_id")
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("usage buckets exceed the per-query cap: spend totals would be incomplete")
	}
	if len(groups) == 0 {
		return []FedSpendEntry{}, nil
	}
	// Labels only — never a filter. The ledger's own convention is reused so
	// the same account reads the same in every column: a deleted user keeps
	// their id and prints '(deleted user)'.
	names, err := userLabels(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make([]FedSpendEntry, 0, len(groups))
	for _, g := range groups {
		id, perr := strconv.ParseInt(g.Key, 10, 64)
		if perr != nil || id == 0 {
			// 0 = the anonymous bucket: no account to charge it to.
			continue
		}
		name := names[id]
		if name == "" {
			name = "(deleted user)"
		}
		out = append(out, FedSpendEntry{UserID: id, User: name, Counts: FedCounts{
			Requests: g.Requests, Prompt: g.Prompt, Completion: g.Completion,
			Cached: g.Cached, CacheWrite: g.CacheWrite, CostMicro: g.CostMicro,
		}})
	}
	return out, nil
}

// userLabels maps user id → username for the Total column's label. One small
// scan of a bounded table; it carries no predicate, so it cannot drift from
// the spend figure the way a duplicated WHERE clause would.
func userLabels(ctx context.Context, db *sql.DB) (map[int64]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, username FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}
