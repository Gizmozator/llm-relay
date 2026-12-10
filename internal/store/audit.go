// Append-only audit log (plan 2026-11-25-audit-log-v1): who changed what,
// when. The actor is a username SNAPSHOT taken at write time — renaming or
// deleting an account can never rewrite history. This file is the table's
// whole surface: insert and query. There is deliberately no update or
// delete function anywhere in the codebase.
package store

import (
	"context"
	"database/sql"
	"fmt"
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
	return writeAudit(db, actor, action, target, detail)
}

// auditExecer is the one Exec shape both audit writers need (*sql.DB and
// *sql.Tx both satisfy it), so the insert + generation-bump lives once.
type auditExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func writeAudit(e auditExecer, actor, action, target, detail string) error {
	_, err := e.Exec(`INSERT INTO audit_log(ts, actor, action, target, detail)
		VALUES(?,?,?,?,?)`, time.Now().UTC().Format(time.RFC3339), actor, action, target, detail)
	// Bump the generation UNCONDITIONALLY (#42 review, finding 4): "Exec
	// returned an error" and "the row did not land" are not the same
	// statement — database/sql's bad-conn retry can hand a non-idempotent
	// autocommit INSERT to a connection that commits it and then surfaces
	// an error, and audit insert failures are deliberately logged-and-
	// ignored, so nothing else would heal a memoized total left a row low.
	// A spurious bump on a genuinely-failed insert costs at most one extra
	// COUNT; a missed bump on a committed-but-errored insert is a
	// permanently low total. For the tx variant the bump is early (at
	// statement time, not commit): a bump that outruns a rolled-back tx
	// costs one extra COUNT, the safe direction of the same trade.
	auditCountMu.Lock()
	auditGen++
	auditCountMu.Unlock()
	return err
}

// insertAuditTx appends one entry INSIDE a caller's transaction — for the
// machine-channel events whose mutation and record must land atomically
// (#59: the price gate and its audit line are one unit; a gated row with no
// audit trail is exactly the silent change the gate exists to prevent).
// Same insert, same generation bump as InsertAudit; the table still has no
// update or delete path anywhere. CONTRACT (#136, tightened #257): the
// statement-time bump runs BEFORE the row is visible, so a page load that
// counts in the window between the bump and the commit memoizes a too-low
// total at the current generation — every caller MUST commit through
// commitAuditTx, which bumps after EVERY commit attempt, not only a
// successful one: a COMMIT that errors AFTER applying (modernc promotes the
// statement-Close error once the COMMIT landed; database/sql's Tx.Commit
// does not retry and hands the error straight back) leaves the row visible
// while an early-returning caller would skip the bump, and the too-low
// total would then be served as exact on a quiet trail. The statement-time
// bump stays as the rollback hedge: a bump that outruns a rollback costs one
// extra COUNT — the same trade finding #4 made for failed inserts.
func insertAuditTx(tx *sql.Tx, actor, action, target, detail string) error {
	return writeAudit(tx, actor, action, target, detail)
}

// commitAuditTx commits a transaction that wrote audit rows through
// insertAuditTx and bumps the count-memo generation whether or not the
// commit reports success (#257). The commit is the visibility event and
// must invalidate the memo even on an AMBIGUOUS failure: modernc.org/sqlite
// can surface a post-apply error (its tx.exec promotes a statement-Close
// error over a successful COMMIT, and its autocommit re-check then sees the
// committed state, skips the rollback hedge and returns the error anyway),
// while database/sql's Tx.Commit does not bad-conn-retry — the error goes
// straight back to the caller. A caller that returns early on that error
// leaves the audit row visible while the memo still holds the pre-commit
// total at the live generation — served as "exact" until some unrelated
// insert bumps, hours later on a quiet trail. bumpAuditGen is a bare
// monotonic increment: an extra bump costs one recount, never correctness.
// The caller keeps owning the error — this helper only guarantees the memo.
func commitAuditTx(tx *sql.Tx) error {
	err := tx.Commit()
	bumpAuditGen()
	return err
}

// bumpAuditGen re-bumps the memo generation after a tx that wrote an audit
// row has COMMITTED (#136). writeAudit's bump runs at statement time, so
// for the tx path it can outrun visibility: a QueryAudit that captured the
// generation after the bump but ran its COUNT before the commit does not
// see the row (readers see the pre-commit snapshot), yet its stored entry
// still matches the live generation — the too-low total would then be
// served as "exact" until some unrelated insert bumped the generation,
// hours later on a quiet trail. The commit is the visibility event; it must
// invalidate the memo just like the insert does. Since #257 the sanctioned
// caller shape is commitAuditTx: the bump runs after every commit ATTEMPT,
// because a commit that errors after applying made the row visible all the
// same.
func bumpAuditGen() {
	auditCountMu.Lock()
	auditGen++
	auditCountMu.Unlock()
}

// #42: the filtered COUNT(*) that sizes every page is the expensive half of
// a page load — a full scan on a trail that is never pruned — and it only
// changes when a row is inserted. The trail is append-only (InsertAudit is
// the only write path; no update or delete of audit rows exists anywhere
// in the codebase), so the memo below invalidates EXACTLY rather than on a
// timer: every insert attempt bumps auditGen, and a cached count is only
// served while the generation it was computed at is still current.
// Page loads between inserts — an admin clicking through the trail — cost
// zero COUNTs, and the total stays exact (the API contract is unchanged;
// a TTL would have made it stale instead). The generation is process-wide,
// which is the writer set that matters: SQLite here is single-process (one
// relay per database file) and every audit write goes through InsertAudit.
// If a delete/prune path is ever added, it MUST bump auditGen too — the
// memo would otherwise serve permanently too-high totals.
var (
	auditCountMu sync.Mutex
	auditGen     uint64
	auditSeq     uint64 // insertion order for FIFO eviction (#42 review)
	auditCounts  = map[auditCountKey]auditCountEntry{}
)

// auditCountEntry is one memoized total plus its FIFO stamp.
type auditCountEntry struct {
	total int
	seq   uint64
}

// auditCountCacheCap bounds the memo entry count; auditCountKeyMax bounds
// one key's bytes. Together they bound the memo's memory honestly: at most
// auditCountCacheCap entries of at most ~(auditCountKeyMax + cond literal
// + key struct overhead) each — a few hundred KB worst case. The entry
// COUNT alone would NOT be a size bound: filter values are user-supplied
// (an arbitrary q per search, embedded four times by the Q filter, and
// AdminGetAudit passes it through unbounded), so a huge q would park a
// megabyte per entry (#42 review, finding 3). Keys over the budget simply
// skip the memo — always correct, just un-cached. Both are vars so tests
// can shrink them (the certCacheTTL idiom).
var (
	auditCountCacheCap = 256
	auditCountKeyMax   = 512
)

// auditCountProbe, when set (tests only), runs after a memo-missing COUNT
// completes and before its result is stored — the insert-during-count
// injection point, same shape as the cert cache's load probe (#42 review).
var auditCountProbe func()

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
// Non-string args carry a type tag (#42 review, finding 1): a discarded
// type assertion would collapse int64(5), time.Time, nil and "" into one
// key, letting two different filters serve each other's cached total —
// today every bound arg is a string, but the memo's correctness must not
// depend on that staying true.
func auditArgsKey(args []any) string {
	var b strings.Builder
	for _, a := range args {
		s, ok := a.(string)
		if !ok {
			s = fmt.Sprintf("%T:%v", a, a)
		} else {
			// #136: tag the string branch too. Without it a string whose
			// text equals another type's tag encoding (the literal
			// "int64:5") collides with that non-string arg, re-opening the
			// exact cross-filter hit finding 1 closed.
			s = "s:" + s
		}
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
	}
	return b.String()
}

// AuditFilter narrows a query. Category matches an action EXACTLY or as its
// "<category>." family prefix (#262: exact-or-dot-boundary — the dot keeps
// overlapping families honest, "peer" can never match "peering.*"); Actor is
// an exact actor name; Q is a substring of actor, action, target or detail,
// matched case-insensitively for ASCII letters only — SQLite's LIKE folds
// A–Z/a-z under the case_sensitive_like default and its LOWER() goes no
// further, so non-ASCII actors/targets compare case-sensitively
// (docs/workflows/audit-log.md records the same default). Zero values = no
// filter.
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
		// #262: exact-or-dot-boundary. A category matches an action that IS
		// the category token, or one whose "<category>." family prefix the
		// action starts with. The dot is load-bearing: it keeps overlapping
		// families honest — "peer" matches peer.* but NEVER peering.* — so
		// the dashboard catalog must offer the full token of every family
		// (pinned in web/src/auditCatalog262.test.ts). The LIKE arm keeps
		// the wildcard escaper: a category of "%" matches the literal prefix
		// "%." (audit_test.go #40 pin), and the equality arm compares the
		// raw token, where wildcards carry no meaning.
		where = append(where, `(action = ? OR action LIKE ? ESCAPE '\')`)
		args = append(args, f.Category, likeEscaper(f.Category)+".%")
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
	// dead instead of blessing a count that missed the new row. Over-sized
	// keys (a huge user q) skip the memo entirely (#42 review, finding 3).
	argsKey := auditArgsKey(args)
	memoizable := len(cond)+len(argsKey) <= auditCountKeyMax
	var total int
	var cached bool
	var ckey auditCountKey
	if memoizable {
		auditCountMu.Lock()
		ckey = auditCountKey{db: db, cond: cond, args: argsKey, gen: auditGen}
		ent, hit := auditCounts[ckey]
		auditCountMu.Unlock()
		total, cached = ent.total, hit
	}
	if !cached {
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE `+cond, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		if auditCountProbe != nil {
			auditCountProbe()
		}
		if memoizable {
			auditCountMu.Lock()
			// Compare against the LIVE generation (#42 review, finding
			// 2): ckey.gen was captured before the COUNT, so an insert
			// that committed mid-count makes it stale — this total is
			// dead on arrival and storing it would also have evicted
			// every live entry under the stale comparison. Skip the
			// store; the next page load re-counts at the current gen.
			if ckey.gen == auditGen {
				if len(auditCounts) >= auditCountCacheCap {
					// Dead generations first (they can never be served
					// again), then FIFO by insertion order — a plain
					// clear() would throw away an entirely valid memo
					// just because an admin browsed cap+1 different
					// searches on a quiet trail.
					for k := range auditCounts {
						if k.gen != auditGen {
							delete(auditCounts, k)
						}
					}
					// #136: the FIFO loop must terminate even when the cap
					// is degenerate (auditCountCacheCap <= 0): the
					// len > 0 clause below is the spin guard — with
					// nothing left to evict the loop stops instead of
					// spinning on an empty map with auditCountMu held.
					for len(auditCounts) >= auditCountCacheCap && len(auditCounts) > 0 {
						oldest, oldestSeq, first := auditCountKey{}, uint64(0), true
						for k, v := range auditCounts {
							if first || v.seq < oldestSeq {
								oldest, oldestSeq, first = k, v.seq, false
							}
						}
						delete(auditCounts, oldest)
					}
				}
				auditSeq++
				auditCounts[ckey] = auditCountEntry{total: total, seq: auditSeq}
			}
			auditCountMu.Unlock()
		}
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
