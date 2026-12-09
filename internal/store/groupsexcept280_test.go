// #280 — UpdateGroup's except-set issued a per-id visibility read for EVERY
// prior member, not just the departures. For a still-current member the read
// was pure overhead: the mrows loop right below writes except[mid]=true
// unconditionally, so the was-loop's visit was overwritten bit-for-bit (and
// its error path was dead too — the members block's JOIN had already proved
// the row exists in the same tx). The counting-driver pattern (busyscan_test.go
// / audit_count_test.go) is extended here to capture SQL TEXT, which turns
// the redundancy into an assertion instead of a comment:
//
//   - a replacement with NO departures must issue ZERO
//     `SELECT visibility FROM models WHERE id=?` reads;
//   - a replacement with ONE departure must issue EXACTLY ONE — the departed
//     id's FINAL visibility, read after all restoration writes (#233's
//     load-bearing read). The departed arm must survive any redundancy
//     cleanup; dropping it silently loosens #233.
//
// K=32 keeps the fixture fast and matches the ticket's measurement (32/32
// redundant reads pre-fix at K=32).
package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/store"
)

// exceptProbeSQL is the per-id visibility read, whitespace-normalized. On
// UpdateGroup's path groups.go:823 is its only issuer (fedmaterialize.go
// carries the same text on a different path this test never takes).
const exceptProbeSQL = "SELECT visibility FROM models WHERE id=?"

var (
	exceptVisReads atomic.Int64
	exceptTotalQ   atomic.Int64
	exceptRegOnce  sync.Once
)

type exceptCountingDriver struct{ base driver.Driver }

func (d exceptCountingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return exceptCountingConn{c}, nil
}

type exceptCountingConn struct{ driver.Conn }

func (c exceptCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	exceptTotalQ.Add(1)
	if strings.Join(strings.Fields(query), " ") == exceptProbeSQL {
		exceptVisReads.Add(1)
	}
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

// exceptCountingHandle opens a second handle on the same file (WAL lets it
// read the committed rows concurrently) with every query counted — the same
// shape as countingHandle in audit_count_test.go. UpdateGroup takes the db
// handle as its first argument, so the measured call rides THIS handle and
// only its queries are counted.
func exceptCountingHandle(t *testing.T, d *sql.DB) *sql.DB {
	t.Helper()
	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	exceptRegOnce.Do(func() {
		sql.Register("groupsexcept-counting-sqlite", exceptCountingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("groupsexcept-counting-sqlite", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if exceptTotalQ.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}
	return h
}

// TestUpdateGroupExceptSetReadsOnlyForDepartures pins both halves of #280's
// contract on a K=32 pool: the no-departure replacement re-reads nothing
// (RED pre-fix: one read per prior member — the mrows loop overwrites every
// current member's entry unconditionally), and the one-departure replacement
// still pays exactly the departed id's final-visibility read.
func TestUpdateGroupExceptSetReadsOnlyForDepartures(t *testing.T) {
	const k = 32
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	members := make([]store.GroupMemberInput, 0, k)
	for i := 0; i < k; i++ {
		m, err := store.CreateModel(d, b.ID, fmt.Sprintf("u%d", i), fmt.Sprintf("mod-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, store.GroupMemberInput{ModelID: m.ID, Weight: 1})
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, members); err != nil {
		t.Fatal(err)
	}

	h := exceptCountingHandle(t, d)

	// Phase 1 — wholesale replacement, nobody departs: the per-id visibility
	// read must not fire at all. Every prior member is still current, and
	// current members are exempted purely via the mrows loop.
	before := exceptVisReads.Load()
	if _, err := store.UpdateGroup(h, g.ID, nil, nil, members); err != nil {
		t.Fatal(err)
	}
	if n := exceptVisReads.Load() - before; n != 0 {
		t.Errorf("no-departure replacement issued %d per-id visibility reads, want 0 — "+
			"one per prior member means the except-set re-reads visibility the mrows loop "+
			"then overwrites unconditionally (#280)", n)
	}
	got, _, err := store.GetGroup(d, g.ID)
	if err != nil || got.MemberCount != k {
		t.Fatalf("after replacement: %+v %v, want %d members", got, err, k)
	}

	// Phase 2 — one departure: EXACTLY ONE read, the departed row's final
	// visibility (#233's law: exempt only while the restore left it
	// non-public). The departed arm's read must stay load-bearing.
	departed := members[k-1].ModelID
	before = exceptVisReads.Load()
	if _, err := store.UpdateGroup(h, g.ID, nil, nil, members[:k-1]); err != nil {
		t.Fatal(err)
	}
	if n := exceptVisReads.Load() - before; n != 1 {
		t.Errorf("one-departure replacement issued %d per-id visibility reads, want exactly 1 — "+
			"the departed id's final-visibility read is #233's load-bearing read and must stay", n)
	}
	if v := scan3ModelVis(t, d, departed); v != "public" {
		t.Errorf("departed model visibility = %q, want public (restore honours the pre-join record)", v)
	}
}
