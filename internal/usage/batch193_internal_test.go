// Ticket #193: the drain lands a batch of events in ONE transaction, and the
// laws that change with it are pinned here.
//
//   - a batch is one commit, not two-per-event;
//   - a batch that fails before its commit is replayed one event at a time, so
//     a poisoned row costs one row and not the batch;
//   - a batch whose COMMIT fails is NOT replayed (a replay could double-bill),
//     and its loss is logged and counted — never silent;
//   - a #167 pair cannot be split by the batch;
//   - key touches coalesce to one per key per batch, keeping the newest stamp;
//   - Close still returns inside the derived grace with a batch in flight, and
//     an abandon stops the salvage pass before it replays anything.
//
// Every test here talks to the recorder through its public API plus the log
// (and the batch cap), so each one can be run against the pre-#193 writer as
// fail-first evidence.
package usage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// ---------------------------------------------------------------- fake driver

// b193State records the transaction-shaped operations the recorder issues, so
// "one transaction per batch" is asserted on the driver's ledger rather than
// inferred from row counts. It can also fail the first statement, stall the
// first statement, stall every statement, and fail the commit — the failures
// the batch path gives distinct answers to.
type b193State struct {
	mu      sync.Mutex
	ops     []string
	started chan struct{} // closed when the first Exec begins
	once    sync.Once

	delayFirstExec time.Duration // stall only the first Exec (mid-write shutdown tests)
	execDelay      time.Duration // stall every Exec (salvage-deadline tests)
	failFirstExec  bool          // the first Exec returns an error
	commitErr      error         // every COMMIT fails
	rollbackErr    error         // every ROLLBACK fails (#213)
	touchErr       error         // every UPDATE api_keys fails (#213)

	// connSeq counts connections the pool opened, and connOps is the same
	// ledger as ops with the connection that ran each one (#213: the proof
	// that a failed rollback hands the transaction's connection straight back
	// to the pool). Kept separate from ops so the prefix counts above stay
	// exactly what they were.
	connSeq int
	connOps []string
}

func (s *b193State) record(op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, op)
}

// recordConn is record with the connection that ran the op, for the #213
// "did the pool hand the same connection back out" probes.
func (s *b193State) recordConn(connID int, op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connOps = append(s.connOps, fmt.Sprintf("conn %d %s", connID, op))
}

// conns is how many driver connections the pool ever opened.
func (s *b193State) conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connSeq
}

// nextConn mints a connection id for a freshly opened driver connection.
func (s *b193State) nextConn() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connSeq++
	return s.connSeq
}

// connSnapshot returns the connection-tagged ledger, for failure messages.
func (s *b193State) connSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.connOps...)
}

// connOfOp returns the id of the connection that ran the first op containing
// prefix, or -1 when no op matches.
func (s *b193State) connOfOp(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, op := range s.connOps {
		if strings.Contains(op, prefix) {
			var id int
			if _, err := fmt.Sscanf(op, "conn %d ", &id); err == nil {
				return id
			}
		}
	}
	return -1
}

func (s *b193State) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

func (s *b193State) count(prefix string) int {
	n := 0
	for _, op := range s.snapshot() {
		if strings.HasPrefix(op, prefix) {
			n++
		}
	}
	return n
}

func (s *b193State) exec(connID int, query string) (driver.Result, error) {
	s.once.Do(func() {
		if s.started != nil {
			close(s.started)
		}
	})
	s.record("EXEC " + shortQuery(query))
	s.recordConn(connID, "EXEC "+shortQuery(query))
	s.mu.Lock()
	failFirst, first, every, touchErr := s.failFirstExec, s.delayFirstExec, s.execDelay, s.touchErr
	s.failFirstExec = false
	s.delayFirstExec = 0
	s.mu.Unlock()
	// The stall lands before the failure: a test that wants Close to abandon
	// while the batch write is still running needs the failing statement to
	// take real time.
	if first > 0 {
		time.Sleep(first)
	}
	if failFirst {
		return nil, errors.New("b193: injected first-statement failure")
	}
	if every > 0 {
		time.Sleep(every)
	}
	if touchErr != nil && strings.HasPrefix(strings.TrimSpace(query), "UPDATE api_keys") {
		return nil, touchErr
	}
	return driver.RowsAffected(1), nil
}

func shortQuery(q string) string {
	q = strings.TrimSpace(q)
	if len(q) > 24 {
		q = q[:24]
	}
	return strings.Join(strings.Fields(q), " ")
}

type b193Conn struct {
	st *b193State
	id int
}

func (c *b193Conn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	return c.st.exec(c.id, query)
}
func (c *b193Conn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("b193: Prepare unused")
}
func (c *b193Conn) Close() error { return nil }
func (c *b193Conn) Begin() (driver.Tx, error) {
	c.st.record("BEGIN")
	c.st.recordConn(c.id, "BEGIN")
	return &b193Tx{st: c.st, conn: c.id}, nil
}

type b193Tx struct {
	st   *b193State
	conn int
}

func (t *b193Tx) Commit() error {
	t.st.record("COMMIT")
	t.st.recordConn(t.conn, "COMMIT")
	t.st.mu.Lock()
	err := t.st.commitErr
	t.st.mu.Unlock()
	return err
}
func (t *b193Tx) Rollback() error {
	t.st.record("ROLLBACK")
	t.st.recordConn(t.conn, "ROLLBACK")
	t.st.mu.Lock()
	err := t.st.rollbackErr
	t.st.mu.Unlock()
	return err
}

type b193Driver struct{ st *b193State }

func (d b193Driver) Open(string) (driver.Conn, error) {
	return &b193Conn{st: d.st, id: d.st.nextConn()}, nil
}

type b193Connector struct{ st *b193State }

func (c b193Connector) Connect(context.Context) (driver.Conn, error) {
	return &b193Conn{st: c.st, id: c.st.nextConn()}, nil
}
func (c b193Connector) Driver() driver.Driver { return b193Driver{st: c.st} }

// ------------------------------------------------------------------- fixtures

func b193RealDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/b193.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// b193Event is one usage event with a deterministic, strictly increasing ts.
func b193Event(i int, keyID int64) *store.UsageEvent {
	return &store.UsageEvent{
		TS:       bench193Now.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
		UserID:   1,
		KeyID:    keyID,
		Endpoint: "chat",
		Status:   200,
	}
}

func b193Count(t *testing.T, d *sql.DB, where string, args ...any) int {
	t.Helper()
	var n int
	q := `SELECT COUNT(*) FROM usage_log`
	if where != "" {
		q += ` WHERE ` + where
	}
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// captureLog redirects the global logger around fn. The recorder logs from its
// writer goroutine, so callers must have Closed it before reading.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	fn()
	return buf.String()
}

// ------------------------------------------------------- one transaction/batch

// The ticket's headline pin: drainBatch events are ONE transaction. The old
// writer issued no transaction at all (two autocommit writes per event), so
// this fails before #193 by counting zero BEGINs and zero COMMITs.
func TestBatchOfDrainBatchLandsInOneTransaction(t *testing.T) {
	st := &b193State{started: make(chan struct{})}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	// Filled before Start: the writer's first pass sees the whole queue, so
	// the batch size is deterministic instead of timing-dependent.
	for i := 0; i < drainBatch; i++ {
		r.Submit(b193Event(i, 1))
	}
	r.Start()
	r.Close(10 * time.Second)

	if got := st.count("BEGIN"); got != 1 {
		t.Errorf("BEGINs = %d, want 1 — %d events did not land in one transaction (ops: %v)",
			got, drainBatch, st.snapshot())
	}
	if got := st.count("COMMIT"); got != 1 {
		t.Errorf("COMMITs = %d, want 1 — the batch was committed more than once", got)
	}
	if got := st.count("EXEC INSERT INTO usage_log"); got != drainBatch {
		t.Errorf("usage inserts = %d, want %d", got, drainBatch)
	}
	if got := st.count("EXEC UPDATE api_keys"); got != 1 {
		t.Errorf("key touches = %d, want 1 — the batch's touches must coalesce per key", got)
	}
}

// A queue deeper than the cap drains in ceil(n/drainBatch) commits, not n.
func TestDeeperQueueUsesOneCommitPerBatch(t *testing.T) {
	st := &b193State{started: make(chan struct{})}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	const events = 200
	r := NewRecorder(d)
	for i := 0; i < events; i++ {
		r.Submit(b193Event(i, 1))
	}
	r.Start()
	r.Close(10 * time.Second)

	want := (events + drainBatch - 1) / drainBatch
	if got := st.count("COMMIT"); got != want {
		t.Errorf("COMMITs = %d, want %d (%d events at a %d-event batch)", got, want, events, drainBatch)
	}
}

// -------------------------------------------------------- mid-batch failure

// A poisoned row inside a batch rolls the whole transaction back, and the
// per-event replay lands everything else: the batch loses ONE row, not the
// batch. This is the pin that a failed batch is never silently a lost batch —
// delete the replay and this drops from drainBatch-1 rows to 0.
func TestMidBatchFailureLosesOnlyThePoisonedRow(t *testing.T) {
	d := b193RealDB(t)
	if _, err := d.Exec(`CREATE TRIGGER poison BEFORE INSERT ON usage_log
		WHEN NEW.session_id = 'POISON'
		BEGIN SELECT RAISE(ABORT, 'injected row failure (#193 test)'); END`); err != nil {
		t.Fatal(err)
	}

	r := NewRecorder(d)
	for i := 0; i < drainBatch; i++ {
		e := b193Event(i, 0) // KeyID 0: no touch, so only the rows are at stake
		if i == 7 {
			e.SessionID = "POISON"
		}
		r.Submit(e)
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := b193Count(t, d, ""); got != drainBatch-1 {
		t.Errorf("rows = %d, want %d — a poisoned row took the whole batch down with it",
			got, drainBatch-1)
	}
	if got := b193Count(t, d, "session_id = 'POISON'"); got != 0 {
		t.Errorf("poisoned rows = %d, want 0", got)
	}
	if !strings.Contains(logged, "usage batch write failed") {
		t.Errorf("the batch failure was not logged:\n%s", logged)
	}
}

// The same failure with the pair path: the pair's credit leg is the poisoned
// row, so the replay must drop BOTH legs (#167) while the rest of the batch
// still lands. Splitting a pair across commits is what this dies on.
func TestPairStaysAtomicInsideABatch(t *testing.T) {
	d := b193RealDB(t)
	if _, err := d.Exec(`CREATE TRIGGER poison_credit BEFORE INSERT ON usage_log
		WHEN NEW.fed_credit = 1
		BEGIN SELECT RAISE(ABORT, 'injected credit-leg failure (#193 test)'); END`); err != nil {
		t.Fatal(err)
	}

	ts := bench193Now.Format(time.RFC3339)
	r := NewRecorder(d)
	for i := 0; i < 3; i++ {
		r.Submit(b193Event(i, 0))
	}
	r.SubmitPair(
		&store.UsageEvent{TS: ts, UserID: 1, KeyID: 0, Endpoint: "chat", Status: 200, FedDirection: "consumed"},
		&store.UsageEvent{TS: ts, UserID: 2, KeyID: 0, Endpoint: "chat", Status: 200, FedDirection: "served", FedCredit: true})
	captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	consumed := b193Count(t, d, "fed_direction = 'consumed'")
	served := b193Count(t, d, "fed_credit = 1")
	if consumed != served {
		t.Errorf("consumed legs = %d, credit legs = %d — a pair was split (#167)", consumed, served)
	}
	if served != 0 {
		t.Errorf("credit legs = %d, want 0 — the poisoned leg landed", served)
	}
	if got := b193Count(t, d, "fed_direction = ''"); got != 3 {
		t.Errorf("plain rows = %d, want 3 — the rest of the batch must survive the pair's failure", got)
	}
}

// A failed COMMIT is the one failure the writer must NOT replay: it cannot
// tell "the commit was refused" from "the commit landed and the error came
// after", and replaying that double-bills. The rows are counted and logged.
func TestFailedCommitIsNotReplayed(t *testing.T) {
	st := &b193State{started: make(chan struct{}), commitErr: errors.New("disk I/O error")}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	const events = 10
	r := NewRecorder(d)
	for i := 0; i < events; i++ {
		r.Submit(b193Event(i, 0))
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(10 * time.Second)
	})

	if got := st.count("EXEC INSERT INTO usage_log"); got != events {
		t.Errorf("usage inserts = %d, want %d — a failed commit was replayed, which risks "+
			"double-billing rows that may already be durable", got, events)
	}
	if got := st.count("BEGIN"); got != 1 {
		t.Errorf("BEGINs = %d, want 1", got)
	}
	if !strings.Contains(logged, "usage batch commit failed") || !strings.Contains(logged, "10 rows lost") {
		t.Errorf("the lost batch was not reported with its row count:\n%s", logged)
	}
}

// ------------------------------------------------------------- touch coalesce

// One batch touches each key exactly once, however many of its events named
// that key.
func TestTouchesCoalesceToOnePerKeyPerBatch(t *testing.T) {
	st := &b193State{started: make(chan struct{})}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	for i := 0; i < 12; i++ {
		r.Submit(b193Event(i, int64(i%3)+1)) // three keys, four events each
	}
	r.Start()
	r.Close(10 * time.Second)

	if got := st.count("EXEC UPDATE api_keys"); got != 3 {
		t.Errorf("key touches = %d, want 3 (one per distinct key per batch)", got)
	}
}

// The coalesced stamp is the NEWEST ts for that key, not the last one the
// queue happened to deliver: two requests can finish out of order and
// last_used_at must not step backwards. The old writer wrote in queue order,
// so the stale last event won — this fails before #193.
func TestTouchCoalesceKeepsTheNewestStamp(t *testing.T) {
	d := b193RealDB(t)
	hash, err := auth.HashPassword("b193")
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(d, "b193", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateKey(d, u.ID, "laptop", "h1", "sk-1")
	if err != nil {
		t.Fatal(err)
	}

	newest := bench193Now.Add(time.Hour).Format(time.RFC3339)
	r := NewRecorder(d)
	// Newest first, stale ones after it: queue order would leave the stale one.
	for _, ts := range []string{newest, bench193Now.Format(time.RFC3339),
		bench193Now.Add(time.Minute).Format(time.RFC3339)} {
		e := b193Event(0, k.ID)
		e.TS = ts
		r.Submit(e)
	}
	r.Start()
	r.Close(10 * time.Second)

	var got string
	if err := d.QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, k.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != newest {
		t.Errorf("last_used_at = %q, want the newest stamp %q", got, newest)
	}
	if n := b193Count(t, d, ""); n != 3 {
		t.Errorf("rows = %d, want 3", n)
	}
}

// -------------------------------------------------------------- shutdown paths

// Close abandons while the batch write is in flight: the batch is the unit
// now, so all of it lands, and Close still returns inside the derived grace
// without logging "stuck". This is the #64 guarantee restated for batches.
func TestAbandonedInFlightBatchStillLandsWithinGrace(t *testing.T) {
	oldIT, oldGrace := insertTimeout, abandonGrace
	insertTimeout = 150 * time.Millisecond
	abandonGrace = 2 * insertTimeout
	defer func() { insertTimeout, abandonGrace = oldIT, oldGrace }()

	st := &b193State{started: make(chan struct{}), delayFirstExec: 140 * time.Millisecond}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	for i := 0; i < drainBatch; i++ {
		r.Submit(b193Event(i, 0))
	}
	r.Start()
	<-st.started // the writer is mid-write on the batch's first statement

	logged := captureLog(t, func() {
		start := time.Now()
		r.Close(10 * time.Millisecond) // times out while the batch is in flight
		if elapsed := time.Since(start); elapsed > abandonGrace {
			t.Errorf("Close returned after %v > abandonGrace %v", elapsed, abandonGrace)
		}
	})
	<-r.done

	if n := strings.Count(logged, "writer goroutine stuck"); n != 0 {
		t.Errorf("Close gave up on a healthy writer: %d stuck logs:\n%s", n, logged)
	}
	if got := st.count("EXEC INSERT INTO usage_log"); got != drainBatch {
		t.Errorf("batch inserts = %d, want %d — the in-flight batch was cut off", got, drainBatch)
	}
	if got := st.count("COMMIT"); got != 1 {
		t.Errorf("COMMITs = %d, want 1 — the abandoned batch did not land", got)
	}
}

// The abandon signal must stop the SALVAGE pass too: it is the second bounded
// pass of one iteration, and replaying a whole batch after Close gave up is
// how shutdown overruns its grace. Remove the stop check in salvage and the
// replayed rows show up here.
func TestAbandonStopsTheSalvagePass(t *testing.T) {
	oldIT, oldGrace := insertTimeout, abandonGrace
	insertTimeout = 300 * time.Millisecond
	abandonGrace = 2 * insertTimeout
	defer func() { insertTimeout, abandonGrace = oldIT, oldGrace }()

	st := &b193State{
		started:        make(chan struct{}),
		failFirstExec:  true,                   // the batch transaction fails
		delayFirstExec: 200 * time.Millisecond, // ... slowly, so Close can abandon first
	}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	for i := 0; i < 5; i++ {
		r.Submit(b193Event(i, 0))
	}
	logged := captureLog(t, func() {
		r.Start()
		time.Sleep(20 * time.Millisecond) // let the batch reach its slow statement
		r.Close(30 * time.Millisecond)    // timeout → abandon, while the batch is still running
	})
	<-r.done

	if got := st.count("EXEC INSERT INTO usage_log"); got != 1 {
		t.Errorf("usage inserts = %d, want 1 — the salvage replayed events after the abandon "+
			"signal: %v", got, st.snapshot())
	}
	if !strings.Contains(logged, "salvage abandoned at shutdown") {
		t.Errorf("the abandoned salvage did not report its lost rows:\n%s", logged)
	}
}

// A salvage pass that runs out of its shared deadline says so and counts the
// rows it gave up on — the loss is loud, never silent.
func TestSalvageDeadlineLossIsReported(t *testing.T) {
	oldIT, oldGrace := insertTimeout, abandonGrace
	insertTimeout = 150 * time.Millisecond
	abandonGrace = 2 * insertTimeout
	defer func() { insertTimeout, abandonGrace = oldIT, oldGrace }()

	// The batch's first statement fails at once; every replayed statement then
	// costs most of the salvage budget, so the shared deadline cuts the pass
	// short before the last events.
	st := &b193State{started: make(chan struct{}), failFirstExec: true, execDelay: 60 * time.Millisecond}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	for i := 0; i < 5; i++ {
		r.Submit(b193Event(i, 0))
	}
	logged := captureLog(t, func() {
		r.Start()
		r.Close(5 * time.Second)
	})

	if !strings.Contains(logged, "salvage deadline spent") {
		t.Errorf("the salvage deadline expiry was not reported:\n%s", logged)
	}
	if !strings.Contains(logged, "rows lost") {
		t.Errorf("the salvage loss did not name a row count:\n%s", logged)
	}
}

// Submit after Close still drops rather than panicking, with a writer that
// actually ran (the pre-existing test covers the never-started recorder).
func TestSubmitAfterCloseWithRunningWriter(t *testing.T) {
	st := &b193State{started: make(chan struct{})}
	d := sql.OpenDB(b193Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	r.Start()
	r.Close(5 * time.Second)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			r.Submit(b193Event(i, 1))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Submit after Close did not return")
	}
}
