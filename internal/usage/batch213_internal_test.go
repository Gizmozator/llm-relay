// Ticket #213: the laws the batch path (#193) got wrong, pinned at the seams
// they were broken at.
//
//   - a batch whose ROLLBACK could not be confirmed is NOT replayed, exactly
//     like a batch whose COMMIT was ambiguous: an unconfirmed rollback may have
//     left the transaction open on its pooled connection, and replaying that
//     could land every row twice;
//   - a failed key touch is best-effort: the batch's rows still land, in ONE
//     transaction, and the per-event replay is not paid for a stamp;
//   - the salvage replay does not touch a key whose usage row failed to insert.
//
// The first test is paired with TestPoolReusesConnectionAfterFailedRollback,
// which pins the database/sql behaviour the fix exists for: a driver rollback
// that fails without saying the connection is dead does NOT get the connection
// discarded.
package usage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// mkKey creates a key owned by a fresh user and returns its id.
func mkKey(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	hash, err := auth.HashPassword("b213")
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(d, "u"+name, "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateKey(d, u.ID, name, "h-"+name, "sk-"+name)
	if err != nil {
		t.Fatal(err)
	}
	return k.ID
}

// lastUsedAt reads api_keys.last_used_at ("" when NULL).
func lastUsedAt(t *testing.T, d *sql.DB, keyID int64) string {
	t.Helper()
	var got sql.NullString
	if err := d.QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, keyID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got.String
}

// ------------------------------------------------- 1: an unconfirmed rollback

// The pool does NOT discard a connection whose driver rollback failed:
// database/sql's putConn discards only on driver.ErrBadConn (or a driver that
// fails IsValid), and Tx.close hands the error's connection straight back.
// This is the premise the fix exists for — if the pool ever did discard it, the
// double-bill below would be impossible and the policy would be over-cautious
// rather than wrong.
func TestPoolReusesConnectionAfterFailedRollback(t *testing.T) {
	st := &b193State{rollbackErr: errors.New("disk I/O error (#213)")}
	d := sql.OpenDB(b193Connector{st: st})
	d.SetMaxOpenConns(1) // if the rollback error discarded the conn, the next write must open a second
	defer d.Close()

	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO usage_log(ts, endpoint) VALUES('2026-12-08T12:00:00Z','chat')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err == nil {
		t.Fatal("the injected rollback failure did not reach the caller")
	}
	if _, err := d.Exec(`INSERT INTO usage_log(ts, endpoint) VALUES('2026-12-08T12:00:01Z','chat')`); err != nil {
		t.Fatal(err)
	}

	if got := st.conns(); got != 1 {
		t.Fatalf("driver connections opened = %d, want 1 — the pool discarded the connection whose "+
			"ROLLBACK failed, so an unconfirmed rollback would be safe to replay after all: %v", got, st.connSnapshot())
	}
	if id := st.connOfOp("EXEC INSERT INTO usage_log"); id != 1 {
		t.Fatalf("the write after the failed rollback ran on connection %d, want the same connection "+
			"the open transaction is on: %v", id, st.connSnapshot())
	}
}

// A batch whose ROLLBACK failed is not replayed. The rollback is the only thing
// that makes "none of these rows are durable" true, and a failed Rollback
// cannot be trusted to mean it: the transaction may still be open on its pooled
// connection (see the test above), so replaying through the pool could land
// every row twice. The rows are counted and logged instead — the same policy a
// failed COMMIT already follows.
func TestFailedRollbackIsNotReplayed(t *testing.T) {
	st := &b193State{
		started:       make(chan struct{}),
		failFirstExec: true,                                // the batch dies before its commit
		rollbackErr:   errors.New("disk I/O error (#213)"), // and the rollback cannot confirm the undo
	}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	const events = 5
	r := NewRecorder(d)
	for i := 0; i < events; i++ {
		r.Submit(b193Event(i, 0))
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := st.count("EXEC INSERT INTO usage_log"); got != 1 {
		t.Errorf("usage inserts = %d, want 1 — a batch whose rollback was not confirmed was replayed, "+
			"which can double-bill rows still sitting in the un-rolled-back transaction: %v",
			got, st.snapshot())
	}
	if got := st.count("BEGIN"); got != 1 {
		t.Errorf("BEGINs = %d, want 1 — the replay opened a second transaction", got)
	}
	if got := st.count("COMMIT"); got != 0 {
		t.Errorf("COMMITs = %d, want 0", got)
	}
	if !strings.Contains(logged, "usage batch rollback failed") || !strings.Contains(logged, "5 rows lost") {
		t.Errorf("the unconfirmed rollback was not reported with its row count:\n%s", logged)
	}
	if got := r.rollbackFailures.Load(); got != 1 {
		t.Errorf("rollbackFailures = %d, want 1", got)
	}
	if got := r.batchFailures.Load(); got != 0 {
		t.Errorf("batchFailures = %d, want 0 — an unconfirmed rollback must not be counted as a replayed batch", got)
	}
}

// The same failure on the pair leg: a pair is never split, and an unconfirmed
// rollback of a pair transaction loses both legs rather than replaying them.
func TestFailedRollbackOfAPairIsNotReplayed(t *testing.T) {
	st := &b193State{
		started:       make(chan struct{}),
		failFirstExec: true,
		rollbackErr:   errors.New("disk I/O error (#213)"),
	}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	ts := bench193Now.Format(time.RFC3339)
	r := NewRecorder(d)
	r.SubmitPair(
		&store.UsageEvent{TS: ts, UserID: 1, KeyID: 0, Endpoint: "chat", Status: 200, FedDirection: "consumed"},
		&store.UsageEvent{TS: ts, UserID: 2, KeyID: 0, Endpoint: "chat", Status: 200, FedDirection: "served", FedCredit: true})
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := st.count("EXEC INSERT INTO usage_log"); got != 1 {
		t.Errorf("usage inserts = %d, want 1 — the pair was replayed after an unconfirmed rollback: %v",
			got, st.snapshot())
	}
	if !strings.Contains(logged, "2 rows lost") {
		t.Errorf("a pair is two rows, and the loss must say so:\n%s", logged)
	}
}

// -------------------------------------------------- 2: a touch costs nothing

// A key touch that cannot land must not cost the batch its rows, and it must
// not send up to drainBatch events through the per-event replay either: the
// rows are re-landed in ONE transaction without the stamps. Pre-#193 the row
// was already durable when its touch failed, so a touch failure was only ever
// a log line.
func TestTouchFailureLandsTheRowsInOneTransaction(t *testing.T) {
	st := &b193State{started: make(chan struct{}), touchErr: errors.New("disk full (#213)")}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	const events = 5
	r := NewRecorder(d)
	for i := 0; i < events; i++ {
		r.Submit(b193Event(i, 1)) // one real key: one coalesced touch
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := st.count("COMMIT"); got != 1 {
		t.Errorf("COMMITs = %d, want 1 — the batch's rows did not land after the touch failed: %v",
			got, st.snapshot())
	}
	if got := st.count("BEGIN"); got != 2 {
		t.Errorf("BEGINs = %d, want 2 (the batch, then the rows-only replay in one transaction) — "+
			"a touch failure that falls back to the per-event replay costs this batch %d transactions: %v",
			got, events+1, st.snapshot())
	}
	if got := st.count("EXEC INSERT INTO usage_log"); got != 2*events {
		t.Errorf("usage inserts = %d, want %d (the batch, then the rows-only replay)", got, 2*events)
	}
	if got := st.count("EXEC UPDATE api_keys"); got != 1 {
		t.Errorf("key touches = %d, want 1 — the failed touch must not be retried by the replay", got)
	}
	if !strings.Contains(logged, "key touch failed") {
		t.Errorf("the touch failure was not logged:\n%s", logged)
	}
	if got := r.batchFailures.Load(); got != 0 {
		t.Errorf("batchFailures = %d, want 0 — a best-effort touch failure is not a batch failure", got)
	}
}

// The same on a real database: every usage row is durable, the key keeps its
// old (here: absent) stamp, and the ledger is not rebuilt one event at a time.
func TestTouchFailureStillLandsTheRowsWithoutTheStamps(t *testing.T) {
	d := b193RealDB(t)
	if _, err := d.Exec(`CREATE TRIGGER poison_touch BEFORE UPDATE ON api_keys
		BEGIN SELECT RAISE(ABORT, 'injected touch failure (#213 test)'); END`); err != nil {
		t.Fatal(err)
	}
	keyID := mkKey(t, d, "laptop")

	const events = 6
	r := NewRecorder(d)
	for i := 0; i < events; i++ {
		r.Submit(b193Event(i, keyID))
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := b193Count(t, d, ""); got != events {
		t.Errorf("rows = %d, want %d — a failed key touch cost the batch its usage rows", got, events)
	}
	if got := lastUsedAt(t, d, keyID); got != "" {
		t.Errorf("last_used_at = %q, want NULL — the refused touch must not be stamped", got)
	}
	if !strings.Contains(logged, "key touch failed") {
		t.Errorf("the touch failure was not logged:\n%s", logged)
	}
	if got := r.batchFailures.Load(); got != 0 {
		t.Errorf("batchFailures = %d, want 0 — the rows must not be replayed one event per transaction "+
			"because a stamp failed: %s", got, logged)
	}
}

// A ROW failure still owes the key touch: the replay lands the surviving
// events and stamps their keys, exactly as the pre-#193 writer did. This is
// the guard against "fixing" the touch failure by dropping touches everywhere.
func TestRowFailureReplayStillOwesTheKeyTouch(t *testing.T) {
	st := &b193State{started: make(chan struct{}), failFirstExec: true}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	for i := 0; i < 3; i++ {
		r.Submit(b193Event(i, 1))
	}
	captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := st.count("EXEC UPDATE api_keys"); got != 1 {
		t.Errorf("key touches = %d, want 1 — the per-event replay must still stamp the keys whose rows "+
			"it landed: %v", got, st.snapshot())
	}
}

// ------------------------------------------- 3: salvage touches only what landed

// After a partial salvage, last_used_at may not name a key the ledger has no
// row for: the pre-#193 writer touched a key only after that event's row
// committed. Here key "bad" only ever produces poisoned rows, so it must stay
// untouched while key "good" is stamped.
func TestSalvageDoesNotTouchKeysWhoseRowFailed(t *testing.T) {
	d := b193RealDB(t)
	if _, err := d.Exec(`CREATE TRIGGER poison BEFORE INSERT ON usage_log
		WHEN NEW.session_id = 'POISON'
		BEGIN SELECT RAISE(ABORT, 'injected row failure (#213 test)'); END`); err != nil {
		t.Fatal(err)
	}
	good := mkKey(t, d, "good")
	bad := mkKey(t, d, "bad")

	r := NewRecorder(d)
	for i := 0; i < 2; i++ {
		r.Submit(b193Event(i, good))
	}
	for i := 2; i < 4; i++ {
		e := b193Event(i, bad)
		e.SessionID = "POISON"
		r.Submit(e)
	}
	captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := b193Count(t, d, ""); got != 2 {
		t.Fatalf("rows = %d, want 2 — the poisoned rows landed", got)
	}
	if got := lastUsedAt(t, d, good); got == "" {
		t.Error("last_used_at of the key whose rows landed is NULL, want a stamp")
	}
	if got := lastUsedAt(t, d, bad); got != "" {
		t.Errorf("last_used_at of the key whose rows failed = %q, want NULL — the ledger has no row for "+
			"this key, so stamping it dates a key that never served", got)
	}
}
