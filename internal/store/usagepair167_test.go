// Ticket #167: the two legs of a federation double entry are written in ONE
// transaction (store.InsertUsagePair), so a partial pair is impossible. The
// pin that matters: a fixture where the PRIMARY (consumed) insert fails must
// not leave the stamped credit leg behind — the busy math counts only
// fed_credit = 0 legs, so an orphan credit leg reads the request as ZERO
// windows. These tests inject the failure with a trigger that aborts one leg
// and assert the PAIR is all-or-nothing, not just the busy count.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// pairFixture is one primary (consumed) + credit (served, stamped) pair, the
// shape every #165 writer produces.
func pairFixture(t *testing.T, d *sql.DB) (*store.UsageEvent, *store.UsageEvent) {
	t.Helper()
	mdl := fedModel(t, d, "pair-model")
	peer := int64(7)
	ts := time.Now().UTC().Format(time.RFC3339)
	primary := &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "pair-model",
		LatencyMS: 30_000, FedDirection: "consumed", FedPeerID: &peer}
	credit := &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "pair-model",
		LatencyMS: 30_000, FedDirection: "served", FedPeerID: &peer,
		FedUser: "alice", FedCredit: true}
	return primary, credit
}

// abortLeg installs a trigger that fails every insert whose fed_direction is
// the given value — the injected leg failure.
func abortLeg(t *testing.T, d *sql.DB, direction string) {
	t.Helper()
	_, err := d.Exec(`CREATE TRIGGER fail_leg BEFORE INSERT ON usage_log
		WHEN NEW.fed_direction = '` + direction + `'
		BEGIN SELECT RAISE(ABORT, 'injected leg failure (#167 test)'); END`)
	if err != nil {
		t.Fatal(err)
	}
}

func usageRowCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The pin: the primary leg fails → the pair rolls back entirely. The old
// two-insert shape left the stamped credit leg alone here (one row, zero busy
// windows for a real occupation); the pair must leave NOTHING.
func TestInsertUsagePairAllOrNothing(t *testing.T) {
	d := migratedDB(t)
	primary, credit := pairFixture(t, d)
	abortLeg(t, d, "consumed")

	err := store.InsertUsagePair(context.Background(), d, primary, credit)
	if err == nil {
		t.Fatal("InsertUsagePair succeeded over an aborted primary leg, want the pair to fail")
	}
	if n := usageRowCount(t, d); n != 0 {
		t.Errorf("usage_log holds %d rows after a failed pair, want 0 — a stamped credit leg "+
			"survived without its primary (#167)", n)
	}
	if inUse := d.Stats().InUse; inUse != 0 {
		t.Errorf("pool InUse = %d after the failed pair, want 0 — the tx connection leaked", inUse)
	}
}

// The other direction: the credit leg fails → the primary rolls back too. A
// spend without its credit is the honest degraded state (both legs are one
// fact); a primary surviving while its credit vanished would desync the pair.
func TestInsertUsagePairRollsBackPrimaryWhenCreditFails(t *testing.T) {
	d := migratedDB(t)
	primary, credit := pairFixture(t, d)
	abortLeg(t, d, "served")

	err := store.InsertUsagePair(context.Background(), d, primary, credit)
	if err == nil {
		t.Fatal("InsertUsagePair succeeded over an aborted credit leg, want the pair to fail")
	}
	if n := usageRowCount(t, d); n != 0 {
		t.Errorf("usage_log holds %d rows after a failed pair, want 0 — the primary leg "+
			"survived without its credit (#167)", n)
	}
	if inUse := d.Stats().InUse; inUse != 0 {
		t.Errorf("pool InUse = %d after the failed pair, want 0 — the tx connection leaked", inUse)
	}
}

// The normal case: both legs land, and the busy math still counts ONE window
// (#165 must not regress).
func TestInsertUsagePairBothLegsLand(t *testing.T) {
	d := migratedDB(t)
	primary, credit := pairFixture(t, d)

	if err := store.InsertUsagePair(context.Background(), d, primary, credit); err != nil {
		t.Fatal(err)
	}
	if n := usageRowCount(t, d); n != 2 {
		t.Fatalf("usage_log holds %d rows, want the pair", n)
	}
	now := time.Now()
	if got := busyRowTotal(t, d, primary.ModelID, now); got != primary.LatencyMS {
		t.Errorf("busy = %d ms, want %d — one window per occupation (#165)", got, primary.LatencyMS)
	}
	if inUse := d.Stats().InUse; inUse != 0 {
		t.Errorf("pool InUse = %d after the successful pair, want 0 — the tx connection leaked", inUse)
	}
}

// The connection-budget proof: a wedged write lock (a second connection holds
// it) must fail the pair at the ctx deadline and RELEASE its pooled
// connection — never park the metering goroutine. busy_timeout is 5 s, so a
// wait that ignores the ctx would take ≥5 s; failing under 2 s proves the ctx
// ended the lock wait.
func TestInsertUsagePairWedgedLockReleasesConn(t *testing.T) {
	path := t.TempDir() + "/wedge.db"
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Fixture FIRST: pairFixture writes (backend + model), which needs the
	// write lock the wedge is about to take.
	primary, credit := pairFixture(t, d)

	// Wedge: a second connection takes the write lock (BEGIN IMMEDIATE, per
	// the DSN's _txlock=immediate) and holds it.
	wedge, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer wedge.Close()
	wtx, err := wedge.Begin()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = store.InsertUsagePair(ctx, d, primary, credit)
	elapsed := time.Since(start)
	cancel()

	if err == nil {
		t.Fatal("InsertUsagePair succeeded over a wedged write lock, want the deadline to fail it")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the ctx deadline (the busy wait must end on ctx, not busy_timeout)", err)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("pair took %v over a wedged lock — the ctx did not end the busy wait (busy_timeout is 5 s)", elapsed)
	}
	if n := usageRowCount(t, d); n != 0 {
		t.Errorf("usage_log holds %d rows after the wedged pair, want 0", n)
	}
	if inUse := d.Stats().InUse; inUse != 0 {
		t.Errorf("pool InUse = %d after the wedged pair, want 0 — the tx connection was not released", inUse)
	}

	// The wedge clears; the next pair lands normally.
	if err := wtx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsagePair(context.Background(), d, primary, credit); err != nil {
		t.Fatal(err)
	}
	if n := usageRowCount(t, d); n != 2 {
		t.Errorf("usage_log holds %d rows after the wedge cleared, want the pair", n)
	}
}
