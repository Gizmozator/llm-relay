// Ticket #64: Close's final grace must cover a full worst-case loop
// iteration. When #64 was filed one iteration was TWO bounded writes (insert +
// key touch, each insertTimeout long) and the old fixed 10 s grace equalled
// ONE — Close could expire the grace, log "writer goroutine stuck" and return
// while a healthy writer was mid-touch, racing the caller's db.Close. The fix:
// the grace is derived as 2×insertTimeout, and run() re-checks the stop signal
// between the two writes.
//
// #193 kept the number and moved what it counts: an iteration is now the batch
// transaction plus the per-event replay pass that can follow it, each bounded
// by one insertTimeout, and the stop re-check sits between those two passes.
// Same 2× bound, new pair of passes — see docs/workflows/usage-and-retention.md
// → Shutdown bounds.
package usage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// The derivation must hold at rest: the old fixed grace was exactly ONE
// insertTimeout, which is the whole bug.
func TestT64AbandonGraceDerivedFromInsertTimeout(t *testing.T) {
	if abandonGrace != 2*insertTimeout {
		t.Errorf("abandonGrace = %v, want 2*insertTimeout (%v) — the grace must cover "+
			"one full iteration (insert + touch), not a single write", abandonGrace, 2*insertTimeout)
	}
}

// t64State backs the fake driver below: every Exec records its query and
// sleeps execDelay — a slow-but-healthy write (it lands, just slowly) — so
// a test can put the writer mid-write under a real bounded ctx and count
// how many writes one abandoned iteration lands.
type t64State struct {
	mu        sync.Mutex
	calls     []string
	execDelay time.Duration
	started   chan struct{} // closed when the first Exec begins
}

func (s *t64State) exec(query string) (driver.Result, error) {
	s.mu.Lock()
	s.calls = append(s.calls, query)
	if len(s.calls) == 1 {
		close(s.started)
	}
	d := s.execDelay
	s.mu.Unlock()
	time.Sleep(d)
	return driver.RowsAffected(1), nil
}

func (s *t64State) called() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

type t64Conn struct{ st *t64State }

func (c *t64Conn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	return c.st.exec(query)
}
func (c *t64Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("t64: Prepare unused") }
func (c *t64Conn) Close() error                        { return nil }

// Begin hands out a no-op transaction so this driver can carry the writer's
// batch (#193): without it every batch would fail at the transaction seam and
// the test below would silently measure the salvage path instead of the
// in-flight batch it means to exercise.
func (c *t64Conn) Begin() (driver.Tx, error) { return t64Tx{}, nil }

type t64Tx struct{}

func (t64Tx) Commit() error   { return nil }
func (t64Tx) Rollback() error { return nil }

type t64Driver struct{ st *t64State }

func (d t64Driver) Open(string) (driver.Conn, error) { return &t64Conn{st: d.st}, nil }

type t64Connector struct{ st *t64State }

func (c t64Connector) Connect(context.Context) (driver.Conn, error) { return &t64Conn{st: c.st}, nil }
func (c t64Connector) Driver() driver.Driver                        { return t64Driver{st: c.st} }

// A healthy writer caught mid-write when Close abandons the drain must be let
// to finish its iteration cleanly: the write lands, and Close returns inside
// the derived grace WITHOUT the "stuck" log.
//
// #193 re-derived what "the in-flight iteration" is. It used to be two
// autocommit writes with a stop check between them, and this test pinned that
// the abandoned iteration landed its insert and skipped the best-effort
// touch. A batch is now the unit: the insert and its coalesced touch are ONE
// transaction, so an abandoned batch lands both or neither — there is no seam
// left to skip a touch at. The stop check moved to the seam that still exists
// (between the batch write and the per-event replay), pinned by
// TestAbandonStopsTheSalvagePass. What this test still guards is the grace
// bound itself: a healthy writer finishing its iteration must not be declared
// stuck, which is what the 2×insertTimeout derivation is for.
func TestT64CloseWaitsForInFlightIteration(t *testing.T) {
	oldIT, oldGrace := insertTimeout, abandonGrace
	insertTimeout = 150 * time.Millisecond
	abandonGrace = 2 * insertTimeout // mirrors the production derivation
	defer func() { insertTimeout, abandonGrace = oldIT, oldGrace }()

	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	st := &t64State{started: make(chan struct{}), execDelay: 100 * time.Millisecond}
	d := sql.OpenDB(t64Connector{st: st})
	defer d.Close()

	r := NewRecorder(d)
	r.Start()
	r.Submit(&store.UsageEvent{UserID: 1, KeyID: 7})
	<-st.started // the insert Exec has begun: the writer is mid-write

	start := time.Now()
	r.Close(10 * time.Millisecond) // times out while the insert is still in flight
	<-r.done                       // the in-flight iteration finished cleanly

	if elapsed := time.Since(start); elapsed > abandonGrace {
		t.Errorf("Close returned only after %v > abandonGrace %v", elapsed, abandonGrace)
	}
	if n := strings.Count(buf.String(), "writer goroutine stuck"); n != 0 {
		t.Errorf("Close gave up on a healthy writer: %d %q logs:\n%s", n, "writer goroutine stuck", buf.String())
	}
	calls := st.called()
	var inserts, touches int
	for _, c := range calls {
		switch {
		case strings.Contains(c, "INSERT INTO usage_log"):
			inserts++
		case strings.Contains(c, "UPDATE api_keys"):
			touches++
		}
	}
	if inserts != 1 || touches != 1 {
		t.Errorf("abandoned iteration ran %d inserts and %d touches (%v), want the in-flight "+
			"batch landed whole: one insert and its coalesced touch in the same transaction",
			inserts, touches, calls)
	}
}
