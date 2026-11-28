// #42 regression pins for the agent utilization hot path: the non-admin
// poll must read every group's members in ONE batched query (the shape
// #40 shipped), not one GetGroup per enabled group. The query-count pin
// dies if the N+1 ever returns; the equivalence test pins that the batched
// read returns exactly what the old per-group path saw.
package proxy_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// utilCountingDriver wraps the sqlite driver and counts queries issued
// through handles it opens (same shape as the api package's catalog
// listing pin, ticket #31 review 3).
var (
	utilQueries atomic.Int64
	utilRegOnce sync.Once
)

type utilCountingDriver struct{ base driver.Driver }

func (d utilCountingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return utilCountingConn{c}, nil
}

type utilCountingConn struct{ driver.Conn }

func (c utilCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	utilQueries.Add(1)
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

// utilCountingHandle opens a second handle on the harness file (WAL lets
// it read the committed catalog concurrently) with every query counted.
func utilCountingHandle(t *testing.T, d *sql.DB) *sql.DB {
	t.Helper()
	var pid int
	var dbname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	utilRegOnce.Do(func() {
		sql.Register("counting-sqlite-proxy", utilCountingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("counting-sqlite-proxy", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if utilQueries.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}
	return h
}

// mkGroup creates a group with n single-backend members and returns its id.
func mkGroup(t *testing.T, h *harness, gname string, n int) int64 {
	t.Helper()
	var in []store.GroupMemberInput
	for i := 0; i < n; i++ {
		m, err := store.CreateModel(h.db, 1, fmt.Sprintf("up-%s-%d", gname, i), fmt.Sprintf("%s-m%d", gname, i))
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, store.GroupMemberInput{ModelID: m.ID, Weight: 1, Position: i})
	}
	g, err := store.CreateGroup(h.db, gname)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes, in); err != nil {
		t.Fatal(err)
	}
	return g.ID
}

// One non-admin Utilization poll with 12 groups must cost a small CONSTANT
// number of queries: ListBackends + ListModels + the busy window +
// ListGroups + ONE batched members read. The pre-#40 path ran a GetGroup
// (2 queries) per group on top — ~29 here — so this pin dies the moment
// the N+1 returns.
func TestUtilizationQueryCountBounded(t *testing.T) {
	h := newHarness(t, agentUpstream())
	for i := 0; i < 12; i++ {
		mkGroup(t, h, fmt.Sprintf("pc%02d", i), 2)
	}
	ph := proxy.New(utilCountingHandle(t, h.db), nil, false)

	utilQueries.Store(0)
	payload, err := ph.Utilization(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	n := utilQueries.Load()
	rows, ok := payload["models"].([]proxy.ModelStatus)
	if !ok || len(rows) != 13 { // 12 pool rows + the harness pub-model row
		t.Fatalf("utilization rows = %v, want 13", payload["models"])
	}
	if n == 0 {
		t.Fatal("counting driver saw no Utilization query")
	}
	if n > 8 {
		t.Errorf("non-admin Utilization issued %d queries with 12 groups, want <= 8 — "+
			"group members must be ONE batched read (GroupMembersByIDs), not one GetGroup "+
			"per group (#42)", n)
	}
}

// The batched members read must return exactly what the old per-group
// GetGroup path saw (same members, same order, same joined shape), and the
// emitted pool rows must be one per enabled group with the synthetic
// negative id — the disabled group absent, as before.
func TestUtilizationGroupMembersEquivalence(t *testing.T) {
	h := newHarness(t, agentUpstream())
	ga := mkGroup(t, h, "eq-a", 2)
	gb := mkGroup(t, h, "eq-b", 1)
	gc := mkGroup(t, h, "eq-c", 1)
	disabled := false
	if _, err := store.UpdateGroup(h.db, gc, nil, &disabled, nil); err != nil {
		t.Fatal(err)
	}

	ids := []int64{ga, gb, gc}
	batched, err := store.GroupMembersByIDs(h.db, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		_, perGroup, err := store.GetGroup(h.db, id)
		if err != nil {
			t.Fatal(err)
		}
		got := batched[id]
		if len(got) != len(perGroup) {
			t.Fatalf("group %d: batched %d members, per-group %d", id, len(got), len(perGroup))
		}
		for i := range got {
			if got[i].ModelID != perGroup[i].ModelID || got[i].Weight != perGroup[i].Weight ||
				got[i].Position != perGroup[i].Position {
				t.Errorf("group %d member %d: batched %+v != per-group %+v", id, i, got[i], perGroup[i])
			}
			if (got[i].Model == nil) != (perGroup[i].Model == nil) ||
				(got[i].Backend == nil) != (perGroup[i].Backend == nil) {
				t.Errorf("group %d member %d: joined shape differs from per-group read", id, i)
			}
		}
	}

	got := utilNames(t, h, h.key)
	for name, gid := range map[string]int64{"eq-a": ga, "eq-b": gb} {
		if rows := got[name]; len(rows) != 1 || rows[0].ID != -gid {
			t.Errorf("pool row %s = %+v, want one row with id %d", name, rows, -gid)
		}
	}
	if len(got["eq-c"]) != 0 {
		t.Errorf("disabled group eq-c emitted pool rows: %+v", got["eq-c"])
	}
}
