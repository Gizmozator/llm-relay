// Single-scan pin (#40 ocr round): BusyWindows must fold BOTH busy views
// from ONE window query. The utilization poll is the most expensive
// aggregate on the hot path (every few seconds); calling BusyByModel and
// BusyByModelRows back-to-back scanned the usage_log window twice per
// poll. The counting driver makes the query count an assertion, not a
// comment.
package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/store"
)

var (
	busyCountedQueries atomic.Int64
	busyCountRegOnce   sync.Once
)

type busyCountingDriver struct{ base driver.Driver }

func (d busyCountingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return busyCountingConn{c}, nil
}

type busyCountingConn struct{ driver.Conn }

func (c busyCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	busyCountedQueries.Add(1)
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

func TestBusyWindowsSingleScan(t *testing.T) {
	d := migratedDB(t)
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), Endpoint: "chat",
		ModelID: 1, ModelRequ: "m-a", LatencyMS: 90_000, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), Endpoint: "chat",
		ModelID: 2, ModelRequ: "m-a", LatencyMS: 30_000, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}

	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	busyCountRegOnce.Do(func() {
		sql.Register("busy-counting-sqlite", busyCountingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("busy-counting-sqlite", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if busyCountedQueries.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}

	now := time.Now()
	f := &store.UsageFilter{AllUsers: true}

	// The combined call: exactly ONE window query.
	before := busyCountedQueries.Load()
	wModel, wRow, err := store.BusyWindows(context.Background(), h, f, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n := busyCountedQueries.Load() - before; n != 1 {
		t.Errorf("BusyWindows issued %d queries, want exactly 1 (one scan, both views)", n)
	}

	// And the views are the same data the separate calls produce (the
	// single scan must not have changed either answer).
	sModel, err := store.BusyByModel(context.Background(), h, f, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	sRow, err := store.BusyByModelRows(context.Background(), h, f, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(wModel, sModel) {
		t.Errorf("BusyWindows name view != BusyByModel: %v vs %v", wModel, sModel)
	}
	if !reflect.DeepEqual(wRow, sRow) {
		t.Errorf("BusyWindows row view != BusyByModelRows: %v vs %v", wRow, sRow)
	}
	if len(wRow) != 2 {
		t.Errorf("row view = %v, want both serving rows attributed", wRow)
	}
}
