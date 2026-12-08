// The fairness panel's Total column (ticket #146): each account's ACTUAL
// spend in the window — the same quantity the Usage page reports for that
// account — so the fairness table is self-sufficient and nobody has to open a
// second page to check whether Net is the money or only a score about it.
//
// The hard rule here is the one #95 and #106 already taught: the number must
// come from the Usage page's OWN aggregation, not from a hand-copied
// SUM(cost_total) with its own filter. So this file writes no SQL against
// usage_log at all — it calls the Usage page's bucketed aggregate
// (usageGroups with the per-account id bucket, groupDims["user_id"]) and
// reshapes the buckets. If the Usage page's definition of "spend" ever
// changes, this column changes with it, which is the whole point.
//
// The second rule is #150's: naming an id is not this file's job. Labels come
// from store.UserLabeler, the one vocabulary the Usage pages and the fairness
// ledger share.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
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
// actually spent in [since, until) — every row carrying that account's
// `usage_log.user_id`, whichever transport the traffic took and whichever
// backend served it. That is exactly what makes it differ from Consumed:
// Consumed is the fairness fold (cross-account traffic only), this is the
// money.
//
// The filter is exactly `user_id` + window, and that is the whole contract —
// which is also why the figure equals the Usage page's for that account in
// EVERY case, the promise #146 exists to keep. Two consequences people keep
// getting backwards, both worth stating because the panel has to say them:
//
//   - A row stamped `served` IS in the host's Total when the row carries the
//     host's own id. That is the shape `proxy.fedMirrorRow` writes on a hub
//     (`UserID = host.ID`, `FedDirection = served`): the credit side of the
//     double entry for traffic the account's own spoke hardware served. The
//     reconciliation identity `spend == consumed + own + local + stampedServed`
//     only balances because of this (TestReconcile146LedgerAccountsForSpend).
//   - The ledger's DERIVED served credit is NOT in Total. Passes 2 and 3 book
//     `backends.owner_user_id` from a row whose `user_id` is somebody else
//     (the spender), so that credit is a column derived from another account's
//     row — it moves Served and Net and is not money this account spent.
//
// So Total is "every row with this id", never "what this account spent on
// others" and never "what this account's hardware served".
//
// The scope is STATED, not inferred from a zero: allUsers=true is the admin
// fairness table (userID must then be 0), a personal call passes allUsers=false
// with the caller's own id. Any other combination is a call-site bug and errors
// — reading `userID == 0` as "everyone" is the silent widening
// adminUserIDFilter refuses at the API boundary, and users.id is AUTOINCREMENT
// ≥ 1, so a zero can never be a real personal scope (#146 OCR).
//
// The box's own federation identity (user_id 0 — a spoke's incoming served
// rows, SpokeFedUserID) is not an account and is not listed; the negative
// ledger bands (Federation, one per hub connection, one per peering partner
// org) are, and carry the same label the ledger gives them.
//
// The bool says the bucket cap bit (usageGroupCap): the list is then EMPTY,
// never a partial list, because a silently missing account would read as
// "spent nothing" — the exact class of wrong number #146 is about. The column
// is display-only, so callers degrade it (the panel marks Total unavailable)
// instead of failing the whole stats payload: a hub with more spending
// accounts than the cap must keep its ledger, exactly like the Usage page,
// which reports the same truncation as a flag with exact totals.
//
// Entries come back sorted by account id, ascending: the buckets arrive in the
// SQL TEXT order of the cast id ("1", "10", "2", negatives first), and a caller
// that renders them in that order shows accounts out of numeric order. Sorting
// here keeps the contract self-contained — every caller gets the same order.
func FedUserSpend(ctx context.Context, db *sql.DB, since, until string, userID int64, allUsers bool) ([]FedSpendEntry, bool, error) {
	if allUsers != (userID == 0) {
		return nil, false, fmt.Errorf("fedspend: scope must be stated: allUsers=%v with userID=%d", allUsers, userID)
	}
	f := &UsageFilter{Since: since, Until: until, UserID: userID, AllUsers: allUsers}
	// The buckets only, never the ungrouped totals: the stats endpoints poll
	// this on a timer and the aggregate would be thrown away — same query,
	// one pass instead of two (no duplicated SQL, #95/#106).
	groups, truncated, err := usageGroups(ctx, db, f, "user_id")
	if err != nil {
		return nil, false, err
	}
	if truncated {
		return []FedSpendEntry{}, true, nil
	}
	if len(groups) == 0 {
		return []FedSpendEntry{}, false, nil
	}
	// Labels only — never a filter, and never a second vocabulary. The id-space
	// rules (this box's federation identity, one account per hub connection,
	// one per peering partner org, "(deleted user)" reserved for a real id
	// whose row is gone) belong to UserLabeler (#150): the ONE resolver the
	// Usage pages and the fairness ledger both use, so one row cannot read
	// "Peer: <org>" in one column and "(deleted user)" in the next. All this
	// file supplies is the username the labeler asks for on a real account id.
	usernames, err := userNames(ctx, db)
	if err != nil {
		return nil, false, err
	}
	labels := NewUserLabeler(ctx, db)
	out := make([]FedSpendEntry, 0, len(groups))
	for _, g := range groups {
		id, perr := strconv.ParseInt(g.Key, 10, 64)
		if perr != nil || id == 0 {
			// 0 = the box's own federation identity (SpokeFedUserID): traffic
			// this box served, not an account's spend. The labeler can name
			// it, this column must not list it.
			continue
		}
		out = append(out, FedSpendEntry{UserID: id, User: labels.Label(id, usernames[id]), Counts: FedCounts{
			Requests: g.Requests, Prompt: g.Prompt, Completion: g.Completion,
			Cached: g.Cached, CacheWrite: g.CacheWrite, CostMicro: g.CostMicro,
		}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, false, nil
}

// userNames maps user id → username: the ONE piece of naming a per-account
// bucket needs that UserLabeler cannot know on its own (it resolves the
// non-user identities; a real id's name comes from the caller's join). One
// small scan of a bounded table; it carries no predicate, so it cannot drift
// from the spend figure the way a duplicated WHERE clause would.
func userNames(ctx context.Context, db *sql.DB) (map[int64]string, error) {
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
