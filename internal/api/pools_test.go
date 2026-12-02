// Pool API surface (ticket #31): GET /api/models group rows carry per-column
// price/speed ranges over the HEALTHY members (expose_members keeps the
// member rows listed beside the pool), the admin group view carries the flag
// and the same ranges, and the spoke guard surfaces as a 409.
package api_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func pi(v int64) *int64 { return &v }
func pb(v bool) *bool   { return &v }

// poolRow is one /api/models entry: flat prices for model rows, `ranges`
// for the group row.
type poolRow struct {
	Kind    string             `json:"kind"`
	Name    string             `json:"name"`
	Ranges  *store.GroupRanges `json:"ranges"`
	PriceIn int64              `json:"price_in"`
}

func publicRows(t *testing.T, e *testEnv, tok string) map[string]poolRow {
	t.Helper()
	resp := e.do(t, "GET", "/api/models", "", tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/models = %d", resp.StatusCode)
	}
	var out struct {
		Models []poolRow `json:"models"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	rows := map[string]poolRow{}
	for _, r := range out.Models {
		rows[r.Name] = r
	}
	return rows
}

func TestPublicModelsPoolRanges(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	// Live /health endpoint so the members count as healthy: the range must
	// follow what routing can actually bill right now.
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(health.Close)
	b1, err := store.CreateBackend(e.db, "node-a", health.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(e.db, "node-b", health.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(e.db, b1.ID, "up-a", "qwen-a")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(e.db, b2.ID, "up-b", "qwen-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModel(e.db, m1.ID, nil, nil, [4]*int64{pi(100), pi(200), pi(10), pi(40)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModel(e.db, m2.ID, nil, nil, [4]*int64{pi(300), pi(200), pi(10), pi(40)}); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(e.db, "qwen-pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, g.ID, nil, pb(true), []store.GroupMemberInput{
		{ModelID: m1.ID, Weight: 1, Position: 0},
		{ModelID: m2.ID, Weight: 1, Position: 1},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}

	rows := publicRows(t, e, tok)
	pool, ok := rows["qwen-pool"]
	if !ok || pool.Kind != "group" {
		t.Fatalf("no group row qwen-pool: %+v", rows)
	}
	if pool.Ranges == nil {
		t.Fatal("group row carries no ranges")
	}
	if pool.Ranges.PriceIn.Min != 100 || pool.Ranges.PriceIn.Max != 300 {
		t.Errorf("pool price_in = %+v, want 100–300", pool.Ranges.PriceIn)
	}
	if pool.Ranges.PriceOut.Min != 200 || pool.Ranges.PriceOut.Max != 200 {
		t.Errorf("pool price_out = %+v, want 200–200 (all agree)", pool.Ranges.PriceOut)
	}
	// expose_members: both member rows are listed beside the pool, each
	// with its own flat price.
	if r, ok := rows["qwen-a"]; !ok || r.Kind != "model" || r.PriceIn != 100 {
		t.Errorf("member row qwen-a = %+v (ok=%v), want model at 100", r, ok)
	}
	if r, ok := rows["qwen-b"]; !ok || r.Kind != "model" || r.PriceIn != 300 {
		t.Errorf("member row qwen-b = %+v (ok=%v), want model at 300", r, ok)
	}

	// Drain node-b: the range drops the unhealthy member (only node-a is
	// billable right now), so the pool shows 100–100.
	if _, err := store.UpdateBackend(e.db, b2.ID, nil, nil, nil, nil, pb(true)); err != nil {
		t.Fatal(err)
	}
	rows = publicRows(t, e, tok)
	if r := rows["qwen-pool"].Ranges; r.PriceIn.Min != 100 || r.PriceIn.Max != 100 {
		t.Errorf("after drain price_in = %+v, want 100–100 (unhealthy excluded)", r.PriceIn)
	}
}

func TestAdminGroupExposeAndRanges(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m1 := newCatalogModel(t, e, "node-a", "qwen-a")
	m2 := newCatalogModel(t, e, "node-b", "qwen-b")
	resp := e.do(t, "POST", "/api/admin/groups", `{"name":"qwen-pool"}`, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", resp.StatusCode)
	}
	var g struct {
		ID            int64             `json:"id"`
		ExposeMembers bool              `json:"expose_members"`
		Ranges        store.GroupRanges `json:"ranges"`
	}
	json.NewDecoder(resp.Body).Decode(&g)
	resp.Body.Close()

	// Members + expose in one PATCH: the flag flips the members public and
	// the response carries the ranges.
	body := fmt.Sprintf(`{"expose_members":true,"members":[{"model_id":%d,"position":0},{"model_id":%d,"position":1}]}`,
		m1.ID, m2.ID)
	resp = e.do(t, "PATCH", pathf("/api/admin/groups/%d", g.ID), body, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch = %d", resp.StatusCode)
	}
	json.NewDecoder(resp.Body).Decode(&g)
	resp.Body.Close()
	if !g.ExposeMembers {
		t.Errorf("expose_members = false after PATCH true")
	}
	// Unreachable backends (newCatalogModel uses 127.0.0.1:1): every member
	// is unhealthy, so the range falls back to ALL members — both default
	// prices are zero, so seed one to prove the fold ran over the members.
	if _, err := store.UpdateModel(e.db, m2.ID, nil, nil, [4]*int64{pi(500), pi(1), nil, nil}); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, "GET", pathf("/api/admin/groups/%d", g.ID), "", tok)
	json.NewDecoder(resp.Body).Decode(&g)
	resp.Body.Close()
	if g.Ranges.PriceIn.Min != 0 || g.Ranges.PriceIn.Max != 500 {
		t.Errorf("admin ranges price_in = %+v, want 0–500", g.Ranges.PriceIn)
	}
}

// ---------------------------------------------------------------- queries

// countingDriver wraps the sqlite driver and counts queries issued through
// handles it opens (ticket #31 review 3: the /api/models listing must cost
// a bounded number of queries regardless of group count).
var (
	countedQueries atomic.Int64
	countRegOnce   sync.Once
)

type countingDriver struct{ base driver.Driver }

func (d countingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return countingConn{c}, nil
}

type countingConn struct{ driver.Conn }

func (c countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	countedQueries.Add(1)
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

func TestPublicModelsQueryCountBounded(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	b1, err := store.CreateBackend(e.db, "qa", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(e.db, "qb", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	const groups = 12
	for i := 0; i < groups; i++ {
		m1, err := store.CreateModel(e.db, b1.ID, fmt.Sprintf("up-a-%02d", i), fmt.Sprintf("mm-%02d-a", i))
		if err != nil {
			t.Fatal(err)
		}
		m2, err := store.CreateModel(e.db, b2.ID, fmt.Sprintf("up-b-%02d", i), fmt.Sprintf("mm-%02d-b", i))
		if err != nil {
			t.Fatal(err)
		}
		g, err := store.CreateGroup(e.db, fmt.Sprintf("gg-%02d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateGroup(e.db, g.ID, nil, pb(true), []store.GroupMemberInput{
			{ModelID: m1.ID, Weight: 1, Position: 0},
			{ModelID: m2.ID, Weight: 1, Position: 1},
		}, store.WithExposeMembers(true)); err != nil {
			t.Fatal(err)
		}
	}

	// A second handle on the same file, through the counting driver (WAL
	// lets it read the committed catalog concurrently).
	var pid int
	var dbname, file string
	if err := e.db.QueryRow(`PRAGMA database_list`).Scan(&pid, &dbname, &file); err != nil {
		t.Fatal(err)
	}
	countRegOnce.Do(func() {
		sql.Register("counting-sqlite", countingDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("counting-sqlite", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Ping(); err != nil {
		t.Fatal(err)
	}
	h.QueryRow(`SELECT 1`).Scan(new(int))
	if countedQueries.Load() == 0 {
		t.Fatal("counting driver saw no query — the wrapper is bypassed")
	}
	countedQueries.Store(0)

	s := &api.Server{DB: h}
	rec := httptest.NewRecorder()
	s.PublicModels(rec, httptest.NewRequest("GET", "/api/models", nil), &auth.Claims{Role: "user"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PublicModels = %d: %s", rec.Code, rec.Body.String())
	}
	var listing struct {
		Models []struct {
			Name   string `json:"name"`
			Ranges *struct {
				Count int `json:"count"`
			} `json:"ranges"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	pools := 0
	for _, m := range listing.Models {
		if m.Ranges != nil && m.Ranges.Count > 0 {
			pools++
		}
	}
	if pools != groups {
		t.Errorf("only %d/%d pools rendered ranges through the counting handle", pools, groups)
	}
	if n := countedQueries.Load(); n > 5 {
		t.Errorf("PublicModels ran %d queries for %d groups; want bounded (catalog + one batched members query + synthetic read + one backends read for the #112 status columns)", n, groups)
	}
}

func TestSpokeFederatedMember409(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if err := store.SetSetting(e.db, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	sb, err := store.EnsureSyntheticBackend(e.db, "peer-1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	sm, err := store.CreateModel(e.db, sb.ID, "up-p", "peer-m")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(e.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", g.ID),
		fmt.Sprintf(`{"members":[{"model_id":%d,"position":0}]}`, sm.ID), tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("spoke + federated member = %d, want 409", resp.StatusCode)
	}
}
