// #42: the page-sizing COUNT is memoized across page loads and invalidated
// exactly on insert (append-only trail ⇒ an insert is the only thing that
// can change a count). These tests pin both halves of that contract: a
// second page costs no COUNT, and a fresh insert is never hidden behind a
// cached total.
package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/store"
)

// countingDriver wraps the sqlite driver and counts the queries issued
// through handles it opens (same shape as the api package's pin for the
// public catalog listing).
var (
	auditCountedQueries atomic.Int64
	auditCountRegOnce   sync.Once
)

type auditCountingDriver struct{ base driver.Driver }

func (d auditCountingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return auditCountingConn{c}, nil
}

type auditCountingConn struct{ driver.Conn }

func (c auditCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	auditCountedQueries.Add(1)
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

// countingHandle opens a second handle on the same file (WAL lets it read
// the committed rows concurrently) with every query counted.
func countingHandle(t *testing.T, d *sql.DB) *sql.DB {
	t.Helper()
	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	auditCountRegOnce.Do(func() {
		sql.Register("counting-sqlite-audit", auditCountingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("counting-sqlite-audit", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if auditCountedQueries.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}
	return h
}

// Paging through a quiet trail must COUNT once, not once per page: page 1
// pays COUNT + page SELECT, every later page (same filter, no inserts)
// pays ONLY the page SELECT. This test dies the moment the memo is removed
// (the second page would issue 2 queries again).
func TestAuditCountMemoizedAcrossPages(t *testing.T) {
	d := migratedDB(t)
	for i := 0; i < 60; i++ {
		if err := store.InsertAudit(d, "a", "user.create", "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	h := countingHandle(t, d)
	ctx := context.Background()

	auditCountedQueries.Store(0)
	page, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Limit: 50, Offset: 0})
	if err != nil || total != 60 || len(page) != 50 {
		t.Fatalf("page 1: %d/%d %v, want 50 entries of 60", len(page), total, err)
	}
	if n := auditCountedQueries.Load(); n != 2 {
		t.Fatalf("page 1 issued %d queries, want 2 (COUNT + page SELECT)", n)
	}

	auditCountedQueries.Store(0)
	page, total, err = store.QueryAudit(ctx, h, store.AuditFilter{Limit: 50, Offset: 50})
	if err != nil || total != 60 || len(page) != 10 {
		t.Fatalf("page 2: %d/%d %v, want 10 entries of 60", len(page), total, err)
	}
	if n := auditCountedQueries.Load(); n != 1 {
		t.Errorf("page 2 issued %d queries, want 1 (page SELECT only — the COUNT must come "+
			"from the insert-generation memo, #42)", n)
	}

	// A different filter is a different memo entry: it pays its own COUNT
	// once, then repeats free.
	auditCountedQueries.Store(0)
	if _, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Actor: "a"}); err != nil || total != 60 {
		t.Fatalf("actor filter: %d %v, want 60", total, err)
	}
	if n := auditCountedQueries.Load(); n != 2 {
		t.Fatalf("first actor-filter query issued %d, want 2 (COUNT + page)", n)
	}
	auditCountedQueries.Store(0)
	if _, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Actor: "a"}); err != nil || total != 60 {
		t.Fatalf("actor repeat: %d %v, want 60", total, err)
	}
	if n := auditCountedQueries.Load(); n != 1 {
		t.Errorf("repeated actor filter issued %d queries, want 1 (memoized COUNT)", n)
	}
}

// The memo must never hide a fresh row: every InsertAudit bumps the
// generation, so the next query re-counts. This test dies if the
// generation is dropped from the memo key or InsertAudit stops bumping.
func TestAuditCountExactAfterInsert(t *testing.T) {
	d := migratedDB(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := store.InsertAudit(d, "a", "user.create", "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, total, err := store.QueryAudit(ctx, d, store.AuditFilter{}); err != nil || total != 2 {
		t.Fatalf("total=%d %v, want 2", total, err)
	}
	// Same filter again (memo hit), then an insert: the count must move.
	if _, total, err := store.QueryAudit(ctx, d, store.AuditFilter{}); err != nil || total != 2 {
		t.Fatalf("memoized total=%d %v, want 2", total, err)
	}
	for i := 0; i < 3; i++ {
		if err := store.InsertAudit(d, "a", "user.create", "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, total, err := store.QueryAudit(ctx, d, store.AuditFilter{}); err != nil || total != 5 {
		t.Fatalf("total after 3 inserts = %d %v, want 5 — the memo served a stale count", total, err)
	}
	// Filtered counts invalidate the same way.
	if _, total, err := store.QueryAudit(ctx, d, store.AuditFilter{Category: "backend"}); err != nil || total != 0 {
		t.Fatalf("backend total=%d %v, want 0", total, err)
	}
	if err := store.InsertAudit(d, "a", "backend.create", "halogen", ""); err != nil {
		t.Fatal(err)
	}
	if _, total, err := store.QueryAudit(ctx, d, store.AuditFilter{Category: "backend"}); err != nil || total != 1 {
		t.Fatalf("backend total after insert = %d %v, want 1", total, err)
	}
}

// #42 review (finding 3): an oversized user filter (q is passed through
// unbounded by the API) skips the memo instead of parking megabytes per
// entry — and two huge filters sharing a long prefix must NOT collide
// into one entry (a truncating key would serve q1's total for q2).
func TestAuditCountOversizedFilterSkipsMemo(t *testing.T) {
	d := migratedDB(t)
	ctx := context.Background()
	big := strings.Repeat("z", 2000)
	q1, q2 := big+"-one", big+"-two"
	if err := store.InsertAudit(d, "a", "x.y", "t", q1); err != nil {
		t.Fatal(err)
	}
	h := countingHandle(t, d)

	auditCountedQueries.Store(0)
	if _, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Q: q1}); err != nil || total != 1 {
		t.Fatalf("q1 total=%d %v, want 1", total, err)
	}
	if n := auditCountedQueries.Load(); n != 2 {
		t.Errorf("oversized q1 issued %d queries, want 2 (COUNT+page — the memo must be skipped, not keyed on the giant value)", n)
	}
	// Repeating q1 does NOT memoize (budget skip, honest and correct).
	auditCountedQueries.Store(0)
	if _, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Q: q1}); err != nil || total != 1 {
		t.Fatalf("q1 repeat total=%d %v, want 1", total, err)
	}
	if n := auditCountedQueries.Load(); n != 2 {
		t.Errorf("oversized q1 repeat issued %d queries, want 2 (memo skipped both times)", n)
	}
	// q2 shares q1's 2000-char prefix but matches nothing: a colliding
	// (truncated) key would serve q1's total of 1.
	if _, total, err := store.QueryAudit(ctx, h, store.AuditFilter{Q: q2}); err != nil || total != 0 {
		t.Fatalf("q2 total=%d %v, want 0 — shared-prefix keys must not collide", total, err)
	}
}
