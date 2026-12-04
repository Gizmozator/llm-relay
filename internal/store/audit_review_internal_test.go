// #42 review round: internal tests for the memo's hardening — the
// type-tagged arg key (finding 1), the insert-during-count eviction path
// (finding 2) and the unconditional generation bump on failed inserts
// (finding 4). Internal (package store) because they poke the memo's
// internals: the encoder, the shrinkable cap and the load probe.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/db"
)

var (
	intQueries atomic.Int64
	intRegOnce sync.Once
)

type intCountingDriver struct{ base driver.Driver }

func (d intCountingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return intCountingConn{c}, nil
}

type intCountingConn struct{ driver.Conn }

func (c intCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	intQueries.Add(1)
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

func intMigratedDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/int.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func intCountingHandle(t *testing.T, d *sql.DB) *sql.DB {
	t.Helper()
	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	intRegOnce.Do(func() {
		sql.Register("counting-sqlite-audit-int", intCountingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("counting-sqlite-audit-int", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if intQueries.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}
	return h
}

// Finding 1: distinct non-string arg shapes must encode to distinct keys.
// The old encoder discarded the type assertion, so int64(5), nil, "" and
// time.Time all collapsed to "0:" and two such filters would serve each
// other's cached total.
func TestAuditArgsKeyDistinctShapes(t *testing.T) {
	seen := map[string]string{}
	cases := map[string][]any{
		"int64":   {int64(5)},
		"int":     {5},
		"nil":     {nil},
		"empty":   {""},
		"time":    {time.Time{}},
		"mixed":   {int64(5), ""},
		"swapped": {"", int64(5)},
	}
	for name, args := range cases {
		k := auditArgsKey(args)
		if prev, dup := seen[k]; dup {
			t.Errorf("arg key collision: %q and %q both encode to %q", prev, name, k)
		}
		seen[k] = name
	}
	// Length prefixes still split ["ab","c"] from ["a","bc"].
	if auditArgsKey([]any{"ab", "c"}) == auditArgsKey([]any{"a", "bc"}) {
		t.Error("length-prefix encoding regressed: [ab,c] and [a,bc] collide")
	}
}

// Finding 2: an insert committing while a COUNT is in flight must NOT
// evict the live memo entries (and the raced total must not be stored
// dead-on-arrival). The probe commits an insert and stores a fresh entry
// in the gap between this query's COUNT and its store; the old code
// compared against the stale pre-COUNT generation and deleted the live
// entry. This test dies if the eviction reverts to ckey.gen.
func TestAuditCountEvictionSurvivesInsertDuringCount(t *testing.T) {
	oldCap := auditCountCacheCap
	auditCountCacheCap = 3
	t.Cleanup(func() { auditCountCacheCap = oldCap })

	d := intMigratedDB(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := InsertAudit(d, "a", "user.create", "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	h := intCountingHandle(t, d)

	// Two memo entries at the current generation (map: 2 of cap 3).
	if _, _, err := QueryAudit(ctx, h, AuditFilter{Actor: "fa"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := QueryAudit(ctx, h, AuditFilter{Actor: "fb"}); err != nil {
		t.Fatal(err)
	}

	// During the next missing COUNT: commit an insert (generation moves)
	// and store a fresh entry C at the NEW generation — a live entry.
	probeArmed := true
	auditCountProbe = func() {
		if !probeArmed {
			return
		}
		probeArmed = false
		if err := InsertAudit(d, "fc", "user.create", "t", "racer"); err != nil {
			t.Error(err)
		}
		if _, _, err := QueryAudit(ctx, h, AuditFilter{Actor: "fc"}); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { auditCountProbe = nil })

	// D misses at the OLD generation; by store time the generation moved,
	// so D's total is dead on arrival: it must be skipped, and A/B/C must
	// be left alone (the old code evicted C — the live entry — and stored
	// D dead).
	if _, totalD, err := QueryAudit(ctx, h, AuditFilter{Actor: "fd"}); err != nil || totalD != 0 {
		t.Fatalf("D: total=%d %v, want 0", totalD, err)
	}

	// C was stored at the live generation and must still be memoized:
	// one query (page SELECT only). If the stale-gen eviction killed it,
	// this pays COUNT + page = 2.
	intQueries.Store(0)
	if _, totalC, err := QueryAudit(ctx, h, AuditFilter{Actor: "fc"}); err != nil || totalC != 1 {
		t.Fatalf("C: total=%d %v, want 1 (the racer row)", totalC, err)
	}
	if n := intQueries.Load(); n != 1 {
		t.Errorf("live entry C was evicted by the stale-generation overflow path: "+
			"re-query issued %d queries, want 1 (memo hit) (#42 review finding 2)", n)
	}

	// D was correctly NOT stored at the live generation (its count raced
	// the insert): re-querying re-counts (COUNT only — total 0 short-
	// circuits the page). A memo hit would cost 0 queries.
	intQueries.Store(0)
	if _, _, err := QueryAudit(ctx, h, AuditFilter{Actor: "fd"}); err != nil {
		t.Fatal(err)
	}
	if n := intQueries.Load(); n != 1 {
		t.Errorf("raced total D was served from the memo: re-query issued %d queries, "+
			"want 1 (re-count at the live generation)", n)
	}
}

// Finding 4: a failed InsertAudit must still bump the generation — Exec
// can return an error after the row committed (bad-conn retry), and a
// missed bump hides that row from every memoized total indefinitely.
func TestAuditGenBumpedOnFailedInsert(t *testing.T) {
	d := intMigratedDB(t)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	auditCountMu.Lock()
	before := auditGen
	auditCountMu.Unlock()
	if err := InsertAudit(d, "a", "user.create", "t", ""); err == nil {
		t.Fatal("insert on a closed handle should fail")
	}
	auditCountMu.Lock()
	after := auditGen
	auditCountMu.Unlock()
	if after == before {
		t.Error("generation not bumped on a failed insert — a committed-but-errored " +
			"row would stay hidden behind the memo (#42 review finding 4)")
	}
}

// #136 finding 1 follow-up: the string branch must be tagged too, or a
// string whose text equals another type's tag encoding (the literal
// "int64:5") collides with that non-string arg and two different filters
// serve each other's cached total again.
func TestAuditArgsKeyStringTagged(t *testing.T) {
	if auditArgsKey([]any{"int64:5"}) == auditArgsKey([]any{int64(5)}) {
		t.Fatal(`string "int64:5" and int64(5) encode to the same memo key`)
	}
	if auditArgsKey([]any{"s:ab"}) == auditArgsKey([]any{"ab"}) {
		t.Fatal("the tag must not make two distinct strings collide")
	}
}

// #136: a degenerate cap (auditCountCacheCap <= 0) must not spin the FIFO
// eviction loop with auditCountMu held — with nothing left to evict the old
// `for len >= cap` loop never terminated on the empty map. The memo simply
// stops holding anything; every page re-counts, which is always correct.
func TestAuditCacheCapZeroTerminates(t *testing.T) {
	oldCap := auditCountCacheCap
	auditCountCacheCap = 0
	t.Cleanup(func() { auditCountCacheCap = oldCap })
	d := intMigratedDB(t)
	ctx := context.Background()
	if err := InsertAudit(d, "admin", "test.x", "t", "d"); err != nil {
		t.Fatal(err)
	}
	_, total, err := QueryAudit(ctx, d, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("total = %d, want 1", total)
	}
	// A second, differently filtered query takes the eviction path again.
	if _, _, err := QueryAudit(ctx, d, AuditFilter{Q: "zzz"}); err != nil {
		t.Fatal(err)
	}
}

// #136: the tx-path generation bump runs at STATEMENT time, before the row
// is visible. A QueryAudit that captures the generation after the bump but
// counts before the commit memoizes a too-low total at the live generation
// — the commit must re-bump (bumpAuditGen) so that entry is dead on arrival
// and the next page re-counts at the truth. The probe commits the tx in the
// gap between the COUNT and the store, exactly the racing page load.
func TestAuditTxCommitRebumpsGeneration(t *testing.T) {
	d := intMigratedDB(t)
	ctx := context.Background()
	if err := InsertAudit(d, "admin", "test.x", "t", "one"); err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := insertAuditTx(tx, "admin", "test.y", "t", "two"); err != nil {
		t.Fatal(err)
	}
	probeFired := false
	auditCountProbe = func() {
		if probeFired {
			return // one-shot: only the racing COUNT gets the commit injected
		}
		probeFired = true
		if err := tx.Commit(); err != nil {
			t.Errorf("probe commit: %v", err)
		}
		bumpAuditGen()
	}
	t.Cleanup(func() { auditCountProbe = nil })
	_, total, err := QueryAudit(ctx, d, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("raced count = %d, want 1 (the uncommitted row is invisible)", total)
	}
	// The too-low total must NOT have been stored at the live generation:
	// the next page load re-counts and sees both rows.
	_, total, err = QueryAudit(ctx, d, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("post-commit total = %d, want 2 (the memo must not serve the raced count)", total)
	}
}
