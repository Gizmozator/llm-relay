// Scan-3 batch (#137): a fast-failing database must not flood the log at
// event rate — insert and key-touch failures are throttled with the same
// first + every-100th idiom as the Submit drop counters.
package usage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// failConnector: every Exec fails instantly (disk full, closed handle,
// missing schema — the fast-fail cases the throttle exists for).
type failConnector struct{}

type failConn struct{}

func (failConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, errors.New("disk full")
}
func (failConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (failConn) Close() error                        { return nil }
func (failConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

type failDriver struct{}

func (failDriver) Open(string) (driver.Conn, error) { return failConn{}, nil }

func (failConnector) Connect(context.Context) (driver.Conn, error) { return failConn{}, nil }
func (failConnector) Driver() driver.Driver                        { return failDriver{} }

func TestInsertFailureLogThrottled(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	r := NewRecorder(sql.OpenDB(failConnector{}))
	r.Start()
	for i := 0; i < 250; i++ {
		r.Submit(&store.UsageEvent{UserID: 1, KeyID: 0}) // KeyID 0: no touch
	}
	deadline := time.Now().Add(10 * time.Second)
	for r.insertFailures.Load() < 250 {
		if time.Now().After(deadline) {
			t.Fatalf("writer processed only %d/250 failing events", r.insertFailures.Load())
		}
		time.Sleep(time.Millisecond)
	}
	r.Close(5 * time.Second)
	if n := strings.Count(buf.String(), "usage insert failed"); n != 3 {
		t.Errorf("insert-failure log: %d lines, want 3 (1st, 100th, 200th):\n%s", n, buf.String())
	}
}
