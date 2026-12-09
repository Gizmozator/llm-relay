// #267 — the hazard class the structural guard fences, pinned as executable
// documentation on the PRODUCTION pool shape.
//
// internal/db caps the pool at 4 connections (db.go SetMaxOpenConns(4)). A
// reader that takes a second connection while its first rows cursor is still
// open needs TWO connections mid-flight; with N >= cap such readers running
// concurrently every holder waits for a connection only another holder can
// release — the pool wedges until the readers' contexts die. #230 refuted the
// claim that the tree's peering helpers do this today (database/sql releases a
// DRAINED cursor's connection synchronously at io.EOF inside the final
// Next()), and internal/store's AST guard (nestedcursor267_test.go) keeps the
// shape out of the tree. These two tests prove both halves of that story on
// the real pool configuration, so the invariant is measured, not remembered:
//
//	TestNestedReadersWedgedPoolReleaseOnCtxDeadline
//	    cap-many concurrent nested readers all die on the context deadline —
//	    the wedge is structural, not a race-window flake: a gate holds every
//	    reader at the point where all connections are provably checked out, so
//	    the failure mode is deterministic (deadline exceeded, every time).
//
//	TestTwoPhaseReadersCompleteAtPoolCap
//	    the same load with two-phase readers (drain, Close, then query) all
//	    complete — the fix shape the guard's clean-canaries bless is the one
//	    that survives the pool cap.
//
// Isolation: each test runs on its own temp-dir database at the production
// shape via Open(); nothing here touches a shared handle, so the suite-wide
// pool and sibling tests are unaffected.

package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// openProbeDB opens a database at the production pool shape (Open sets
// SetMaxOpenConns(4)) and fills a probe table so cursors have rows to hold.
func openProbeDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "nested267.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`CREATE TABLE probe(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := d.Exec(`INSERT INTO probe(v) VALUES('row')`); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// probeReaders is the concurrency the pool cap admits: one reader per
// connection, the exact N that wedges a pool of nested readers.
func probeReaders(t *testing.T, d *sql.DB) int {
	t.Helper()
	n := d.Stats().MaxOpenConnections
	if n < 2 {
		t.Fatalf("pool cap = %d, want the production shape (>= 2) for the wedge to be meaningful", n)
	}
	return n
}

// TestNestedReadersWedgedPoolReleaseOnCtxDeadline pins the hazard: N == cap
// concurrent readers that take a second connection while their first cursor
// is still open ALL stall until the context deadline. The gate makes the
// deadlock structural — no goroutine may issue its second query until every
// reader's first cursor is pinned, so all cap connections are provably
// checked out first and the second acquires can only queue. Deterministic:
// the assertion is errors.Is(err, context.DeadlineExceeded) per reader, not
// "it was slow once".
func TestNestedReadersWedgedPoolReleaseOnCtxDeadline(t *testing.T) {
	d := openProbeDB(t)
	n := probeReaders(t, d)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	q1done := make(chan struct{}, n) // "my first cursor is pinned"
	gate := make(chan struct{})      // closed when ALL cursors are pinned
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rows, err := d.QueryContext(ctx, `SELECT v FROM probe ORDER BY id`)
			if err != nil {
				errs[i] = err
				q1done <- struct{}{}
				return
			}
			q1done <- struct{}{}
			<-gate // hold the cursor until every reader is pinned
			defer rows.Close()
			// The nested acquire: a second connection while the first
			// cursor still holds one. This is the shape the store AST
			// guard keeps out of the tree.
			_, errs[i] = d.QueryContext(ctx, `SELECT COUNT(*) FROM probe`)
		}(i)
	}
	for i := 0; i < n; i++ {
		<-q1done
	}
	close(gate)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("readers never unwound even at the deadline — the pool wedged past context expiry")
	}

	for i, err := range errs {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("reader %d: the nested query returned %v, want context.DeadlineExceeded — with %d connections all checked out by first cursors, the second acquire can only queue; an answer here means the pool shape under test is no longer the production one", i, err, n)
		}
	}

	// Recovery: once the cursors die at the deadline the connections return
	// and a fresh read completes — the wedge was exhaustion, not corruption.
	fresh, cancelFresh := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFresh()
	var count int
	if err := d.QueryRowContext(fresh, `SELECT COUNT(*) FROM probe`).Scan(&count); err != nil {
		t.Fatalf("recovery read after the wedge: %v", err)
	}
	if count != 200 {
		t.Fatalf("recovery read counted %d, want 200", count)
	}
}

// TestTwoPhaseReadersCompleteAtPoolCap is the control arm: the same
// cap-many concurrency, but each reader drains its cursor and closes it
// BEFORE taking the next connection. Every reader completes — two-phase
// reads need one connection at a time, so the cap admits all of them. This
// is the shape internal/store's explicit-Close fix and the AST guard's
// clean-canaries both bless.
func TestTwoPhaseReadersCompleteAtPoolCap(t *testing.T) {
	d := openProbeDB(t)
	n := probeReaders(t, d)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	type result struct {
		rows  int
		count int
		err   error
	}
	results := make([]result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var r result
			rows, err := d.QueryContext(ctx, `SELECT v FROM probe ORDER BY id`)
			if err != nil {
				r.err = err
				results[i] = r
				return
			}
			for rows.Next() {
				var v string
				if err := rows.Scan(&v); err != nil {
					r.err = err
					rows.Close()
					results[i] = r
					return
				}
				r.rows++
			}
			if err := rows.Err(); err != nil {
				r.err = err
				rows.Close()
				results[i] = r
				return
			}
			rows.Close() // phase one is OVER — the connection is back
			var count int
			r.err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM probe`).Scan(&count)
			r.count = count
			results[i] = r
		}(i)
	}
	wg.Wait()

	for i, r := range results {
		if r.err != nil {
			t.Fatalf("reader %d: %v", i, r.err)
		}
		if r.rows != 200 || r.count != 200 {
			t.Fatalf("reader %d: drained %d rows, counted %d — want 200/200", i, r.rows, r.count)
		}
	}
	t.Logf("%d two-phase readers completed against the %d-connection pool", n, n)
}
