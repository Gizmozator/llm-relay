// Append-only audit log (plan 2026-11-25-audit-log-v1): who changed what,
// when. The actor is a username SNAPSHOT taken at write time — renaming or
// deleting an account can never rewrite history. This file is the table's
// whole surface: insert and query. There is deliberately no update or
// delete function anywhere in the codebase.
package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AuditSystem is the actor for machine-channel events (no human behind
// them: a spoke connected, a remote backend dropped).
const AuditSystem = "system"

// AuditEntry is one audit row.
type AuditEntry struct {
	ID     int64  `json:"id"`
	TS     string `json:"ts"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// InsertAudit appends one entry, stamped now (UTC). Callers must treat a
// failure as non-fatal to the mutation it records — but should log it.
func InsertAudit(db *sql.DB, actor, action, target, detail string) error {
	_, err := db.Exec(`INSERT INTO audit_log(ts, actor, action, target, detail)
		VALUES(?,?,?,?,?)`, time.Now().UTC().Format(time.RFC3339), actor, action, target, detail)
	if err == nil {
		// The trail grew: every memoized page-count may now be low. Bump
		// the generation so the next page load re-counts (#42).
		auditCountMu.Lock()
		auditGen++
		auditCountMu.Unlock()
	}
	return err
}

// #42: the filtered COUNT(*) that sizes every page is the expensive half of
// a page load — a full scan on a trail that is never pruned — and it only
// changes when a row is inserted. The trail is append-only (InsertAudit is
// the only write path; no update or delete of audit rows exists anywhere
// in the codebase), so the memo below invalidates EXACTLY rather than on a
// timer: every successful insert bumps auditGen, and a cached count is
// only served while the generation it was computed at is still current.
// Page loads between inserts — an admin clicking through the trail — cost
// zero COUNTs, and the total stays exact (the API contract is unchanged;
// a TTL would have made it stale instead). The generation is process-wide,
// which is the writer set that matters: SQLite here is single-process (one
// relay per database file) and every audit write goes through InsertAudit.
var (
	auditCountMu sync.Mutex
	auditGen     uint64
	auditCounts  = map[auditCountKey]int{}
)

// auditCountCacheCap bounds the memo: filter values are user-supplied (an
// arbitrary q per search), so the map is capped rather than trusted to
// stay small. On overflow, entries from dead generations are dropped (they
// can never be served again); if that is not enough the memo is cleared —
// losing cache entries is cheap, unbounded memory is not.
const auditCountCacheCap = 256

// auditCountKey identifies one memoized COUNT: the database handle, the
// fully-built WHERE clause and its bound args, and the insert generation
// it was computed at. The handle is part of the key so two databases in
// one process (tests open several) can never serve each other's counts.
type auditCountKey struct {
	db   *sql.DB
	cond string
	args string
	gen  uint64
}

// auditArgsKey encodes the bound filter args into the key space with
// length prefixes, so no two distinct arg lists can encode to the same
// string (a bare join would let ["ab","c"] and ["a","bc"] collide).
func auditArgsKey(args []any) string {
	var b strings.Builder
	for _, a := range args {
		s, _ := a.(string)
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
	}
	return b.String()
}

// AuditFilter narrows a query. Category matches the "<category>." prefix
// of the action; Actor is an exact actor name; Q is a case-insensitive
// substring of actor, action, target or detail. Zero values = no filter.
type AuditFilter struct {
	Category string
	Actor    string
	Q        string
	Limit    int
	Offset   int
}

// likeEscaper escapes the LIKE wildcards (and the escape char itself) in a
// user-supplied substring so it matches literally: a category filter of "%"
// must match the action prefix "%." — not every action — and a q of "%"
// must search for a percent sign, not select everything. The ESCAPE '\'
// clause on each LIKE makes the backslash-introduced characters literal.
// (The value is already a bound parameter — this is pattern semantics, not
// SQL injection.) The Replacer is immutable and built once (#40 ocr round:
// it was rebuilt on every filtered query for nothing).
var likeReplacer = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func likeEscaper(s string) string {
	return likeReplacer.Replace(s)
}

// QueryAudit returns the newest-first page plus the total row count behind
// the filter (for paging). Limit defaults to 50, capped at 500. A negative
// Offset is clamped to 0, and an offset at or past the filtered total
// short-circuits to an empty page: SQLite's OFFSET walks the skipped rows,
// so without the short-circuit an absurd page would turn into a full
// second scan for nothing (the COUNT already bounds the work). The total
// is exact; since #42 it is memoized across page loads (one COUNT per
// insert burst instead of one per page).
func QueryAudit(ctx context.Context, db *sql.DB, f AuditFilter) ([]AuditEntry, int, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Category != "" {
		where = append(where, `action LIKE ? ESCAPE '\'`)
		args = append(args, likeEscaper(f.Category)+".%")
	}
	if f.Actor != "" {
		where = append(where, "actor = ?")
		args = append(args, f.Actor)
	}
	if f.Q != "" {
		where = append(where, `(actor LIKE ? ESCAPE '\' OR action LIKE ? ESCAPE '\' OR target LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\')`)
		q := "%" + likeEscaper(f.Q) + "%"
		args = append(args, q, q, q, q)
	}
	cond := strings.Join(where, " AND ")

	// The COUNT is memoized across page loads and invalidated exactly on
	// insert (see auditCountMu above). The generation is captured BEFORE
	// the count runs, so an insert racing the count marks the stored entry
	// dead instead of blessing a count that missed the new row.
	auditCountMu.Lock()
	ckey := auditCountKey{db: db, cond: cond, args: auditArgsKey(args), gen: auditGen}
	total, cached := auditCounts[ckey]
	auditCountMu.Unlock()
	if !cached {
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE `+cond, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		auditCountMu.Lock()
		if len(auditCounts) >= auditCountCacheCap {
			for k := range auditCounts {
				if k.gen != ckey.gen {
					delete(auditCounts, k)
				}
			}
			if len(auditCounts) >= auditCountCacheCap {
				clear(auditCounts)
			}
		}
		auditCounts[ckey] = total
		auditCountMu.Unlock()
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if f.Offset <= 0 {
		f.Offset = 0
	}
	if f.Offset >= total {
		// Nothing left to page: skip the OFFSET walk entirely.
		return []AuditEntry{}, total, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, ts, actor, action, target, detail FROM audit_log
		WHERE `+cond+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.Actor, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}
