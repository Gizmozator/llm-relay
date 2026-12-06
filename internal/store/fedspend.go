// The fairness panel's Total column (ticket #146): each account's ACTUAL
// spend in the window — the same quantity the Usage page reports for that
// account — so the fairness table is self-sufficient and nobody has to open a
// second page to check whether Net is the money or only a score about it.
//
// The hard rule here is the one #95 and #106 already taught: the number must
// come from the Usage page's OWN aggregation, not from a hand-copied
// SUM(cost_total) with its own filter. So this file writes no SQL against
// usage_log at all — it calls the Usage page's bucketed aggregate
// (usageGroups with the per-account id bucket, groupExprs["user_id"]) and
// reshapes the buckets. If the Usage page's definition of "spend" ever
// changes, this column changes with it, which is the whole point.
package store

import (
	"context"
	"database/sql"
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
// The bool says the bucket cap bit (usageGroupCap): the list is then EMPTY,
// never a partial list, because a silently missing account would read as
// "spent nothing" — the exact class of wrong number #146 is about. The column
// is display-only, so callers degrade it (the panel marks Total unavailable)
// instead of failing the whole stats payload: a hub with more spending
// accounts than the cap must keep its ledger, exactly like the Usage page,
// which reports the same truncation as a flag with exact totals.
func FedUserSpend(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedSpendEntry, bool, error) {
	f := &UsageFilter{Since: since, Until: until, UserID: userID, AllUsers: userID == 0}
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
	// Labels only — never a filter. The ledger's own convention is reused so
	// the same account reads the same name in every column of the same table.
	labels, err := spendLabels(ctx, db)
	if err != nil {
		return nil, false, err
	}
	out := make([]FedSpendEntry, 0, len(groups))
	for _, g := range groups {
		id, perr := strconv.ParseInt(g.Key, 10, 64)
		if perr != nil || id == 0 {
			// 0 = the anonymous bucket: no account to charge it to.
			continue
		}
		out = append(out, FedSpendEntry{UserID: id, User: spendLabel(id, labels), Counts: FedCounts{
			Requests: g.Requests, Prompt: g.Prompt, Completion: g.Completion,
			Cached: g.Cached, CacheWrite: g.CacheWrite, CostMicro: g.CostMicro,
		}})
	}
	return out, false, nil
}

// spendLabels resolves the display name for every account id this column can
// produce: real users by username, and the virtual accounts the ledger already
// lists (the Federation account, one per hub connection, one per peering
// partner org) by the ledger's own label helpers — a peering org must not
// print "(deleted user)" here while the ledger row beside it says "Peer:
// <org>". Kept local to this file on purpose: #150 is doing the same fix for
// the Usage page's labelling, and a fourth copy of the id-space rules is what
// this avoids, not adds.
func spendLabels(ctx context.Context, db *sql.DB) (map[int64]string, error) {
	out, err := userLabels(ctx, db)
	if err != nil {
		return nil, err
	}
	linkNames, err := PeerLinkNames(db)
	if err != nil {
		return nil, err
	}
	for linkID, name := range linkNames {
		out[PeerLinkVirtualID(linkID)] = PeerLinkVirtualUser(spendFallback(name, "link ", linkID))
	}
	connNames, err := HubConnectionNames(db)
	if err != nil {
		return nil, err
	}
	for connID, name := range connNames {
		out[FedConnVirtualID(connID)] = FedConnVirtualUser(spendFallback(name, "hub ", connID))
	}
	return out, nil
}

// spendLabel names one account. The fallbacks mirror the ledger's (fedIdent):
// a virtual account whose link/connection row is gone is named by its number,
// never by a username and never as a deleted user.
func spendLabel(id int64, labels map[int64]string) string {
	if l := labels[id]; l != "" {
		return l
	}
	switch {
	case InPeerLinkBand(id):
		return PeerLinkVirtualUser(spendFallback("", "link ", -1_000_000_000-id))
	case id == FedVirtualUserID:
		return FedVirtualUser
	case id < 0:
		return FedConnVirtualUser(spendFallback("", "hub ", -1-id))
	default:
		return "(deleted user)"
	}
}

// spendFallback is the ledger's "name it by its number when no name was ever
// reported" form: "link 7" / "hub 3".
func spendFallback(name, kind string, id int64) string {
	if name != "" {
		return name
	}
	return kind + strconv.FormatInt(id, 10)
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
