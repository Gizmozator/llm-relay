// Append-only audit log (plan 2026-11-25-audit-log-v1): who changed what,
// when. The actor is a username SNAPSHOT taken at write time — renaming or
// deleting an account can never rewrite history. This file is the table's
// whole surface: insert and query. There is deliberately no update or
// delete function anywhere in the codebase.
package store

import (
	"context"
	"database/sql"
	"strings"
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
	return err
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
// second scan for nothing (the COUNT already bounds the work).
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

	var total int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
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
