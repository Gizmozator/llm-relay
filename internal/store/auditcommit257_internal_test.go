// #257 B.82: insertAuditTx's CONTRACT (#136) mandated bumpAuditGen "once
// after its Commit succeeds", and every call site did
// `if err := tx.Commit(); err != nil { return ..., err }` + bump after — so a
// COMMIT whose error is AMBIGUOUS slips the bump while the audit row is
// already visible. Mechanism verified against the live driver, not assumed:
// database/sql's Tx.Commit does NOT bad-conn-retry (one driver call, error
// straight back — Go 1.26 sql.go), but modernc.org/sqlite's tx.Commit
// promotes a post-apply error: the deferred statement-Close error overwrites
// a successful COMMIT's nil, and the autocommit re-check then sees the
// COMMITTED state, skips the rollback hedge and returns the error anyway.
// A too-low total memoized in #136's window (COUNT after the statement-time
// bump, before the commit is visible) is then served as "exact" on a quiet
// trail — nothing bumps the generation again.
//
// The pin drives the REAL production call site (UpsertFedModelGated's
// birth-gated arm: insert + insertAuditTx + Commit) through a wrapping
// driver whose one-shot armed COMMIT applies and then errors — the
// #250 busy-counting / #42 query-counting wrapper idiom, no sleeps, no
// goroutine timing. Verdict is a measured quantity: the generation delta
// across the call. Pre-fix it advances exactly once (the statement-time
// bump); the commit is the visibility event and must invalidate the memo
// even when it reports failure (bumpAuditGen is a bare monotonic increment
// — an extra bump costs one recount, the trade #42's finding-4 made for
// failed inserts). Old API only → RED on pristine main by assertion.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/testfixture"
)

var (
	ce257Once  sync.Once
	ce257Armed atomic.Bool
	errCe257   = errors.New("simulated post-apply commit error (#257)")
)

type ce257Driver struct{ base driver.Driver }

func (d ce257Driver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return ce257Conn{c}, nil
}

type ce257Conn struct{ driver.Conn }

func (c ce257Conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bc, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, driver.ErrSkip
	}
	t, err := bc.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return ce257Tx{t}, nil
}

type ce257Tx struct{ driver.Tx }

// Commit lets the real COMMIT land first, then surfaces the armed error —
// exactly modernc's promote-after-apply shape (its tx.exec turns a
// statement-Close error into a non-nil return even when the step succeeded).
func (t ce257Tx) Commit() error {
	err := t.Tx.Commit()
	if ce257Armed.Swap(false) {
		return errCe257
	}
	return err
}

func ce257Handle(t *testing.T, file string) *sql.DB {
	t.Helper()
	ce257Once.Do(func() {
		sql.Register("commiterr-sqlite-257", ce257Driver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("commiterr-sqlite-257", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	return h
}

func ce257Gen(t *testing.T) uint64 {
	t.Helper()
	auditCountMu.Lock()
	defer auditCountMu.Unlock()
	return auditGen
}

func TestAuditCommitErrorStillRebumpsGeneration(t *testing.T) {
	d := testfixture.Migrated(t, "commitamb257.db")
	ctx := context.Background()
	if err := InsertAudit(d, "admin", "test.x", "t", "baseline"); err != nil {
		t.Fatal(err)
	}
	// A second handle on the SAME file through the wrapping driver, the
	// intCountingHandle precedent: the production call runs on it, the truth
	// reads stay on the plain handle.
	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	h := ce257Handle(t, file)

	// The fedrestart155 fixture shape: a synthetic federation backend and a
	// frame no acceptance record knows → the BIRTH-GATED arm, the exact
	// insertAuditTx + Commit call-site shape under test.
	b, err := EnsureSyntheticBackend(d, "federation: hub 1", HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := FedModelInput{
		Name: "hub/alice/model", UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
	}

	before := ce257Gen(t)
	ce257Armed.Store(true)
	if _, err := UpsertFedModelGated(h, b.ID, in); !errors.Is(err, errCe257) {
		t.Fatalf("UpsertFedModelGated err = %v, want the simulated post-apply commit error — the armed wrapper was bypassed or the commit shape changed", err)
	}
	after := ce257Gen(t)

	// Mechanism proof: the audit row became visible DESPITE the error — the
	// COMMIT applied. (Without this the delta assertion could pass vacuously
	// on a rolled-back tx.)
	var rows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("audit rows = %d, want 2 (baseline + the applied-but-errored row) — the wrapper did not simulate an apply-then-error commit", rows)
	}
	// Verdict: the generation must carry BOTH bumps — the statement-time one
	// and the post-commit visibility one. A too-low memoized total served as
	// "exact" on a quiet trail is the harm (#257 B.82).
	if after-before < 2 {
		t.Errorf("generation advanced %d across an apply-then-error audit commit, want >= 2 (statement bump + post-commit bump): a count raced in the #136 window would be memoized at the live generation and served as exact (#257 B.82)", after-before)
	}
	// Control leg (green in both worlds): the truth is recoverable — a fresh
	// count sees both rows.
	if _, total, err := QueryAudit(ctx, d, AuditFilter{}); err != nil || total != 2 {
		t.Fatalf("QueryAudit total = %d (%v), want 2", total, err)
	}
}
