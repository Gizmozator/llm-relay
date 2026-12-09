// #285 door-level pins: both admin backend doors must answer the DOCUMENTED
// code — 400 "owner user does not exist" (api-contract.md:142 POST, :145
// PATCH) — when the owner is deleted mid-window. Pre-fix the raw FK
// violation surfaced through the handlers' default arms as a 500 ("backend
// create failed" / "backend update failed").
//
// The intercept is the #250 mechanism re-declared in this package: the
// store pins live in another package's test binary (internal/store/
// toctou250_test.go), so the wrapping driver, the armed one-shot plan and
// the production pragma DSN (internal/db/db.go:60) are mirrored here —
// every package carries its own wrapper precedent (pools_test.go,
// info243_test.go). Deterministic, zero sleeps, zero timing budget (#268
// law); the "hook fired" assertion makes a bypassed wrapper fail LOUD.
package api_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

// ---------------------------------------------------------------- intercept

const toctou285DSNPragmas = "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
	"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"

type toctou285Plan struct {
	match func(query string) bool
	fire  func() error
	fired bool
}

var toctou285 struct {
	sync.Mutex
	plan *toctou285Plan
}

func armToctou285(p *toctou285Plan) {
	toctou285.Lock()
	toctou285.plan = p
	toctou285.Unlock()
}

func disarmToctou285() {
	toctou285.Lock()
	toctou285.plan = nil
	toctou285.Unlock()
}

type toctou285Driver struct{ base driver.Driver }

func (d toctou285Driver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return toctou285Conn{c}, nil
}

type toctou285Conn struct{ driver.Conn }

// ExecContext is the intercept point: on a matching, not-yet-fired statement
// the plan's mutate runs FIRST (on the injection handle — a different pooled
// connection, exactly the cross-connection window the ticket describes),
// then the write proceeds against the shifted state.
func (c toctou285Conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	toctou285.Lock()
	p := toctou285.plan
	if p != nil && !p.fired && p.match(query) {
		p.fired = true
		toctou285.Unlock()
		if err := p.fire(); err != nil {
			return nil, err
		}
	} else {
		toctou285.Unlock()
	}
	q, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.ExecContext(ctx, query, args)
}

var toctou285RegOnce sync.Once

// --------------------------------------------------------------------- env

type ownerRaceEnv struct {
	srv *httptest.Server
	db  *sql.DB // the wrapped main handle the Server runs on
	inj *sql.DB // the plain handle the armed plans mutate through
	tok string
}

// newOwnerRaceEnv stands up the two admin backend doors over a wrapped
// driver handle on a fresh copy of the migrated template (the info243
// shape), logged in as an admin. Only the doors under test are registered —
// wired exactly as main.go wires them.
func newOwnerRaceEnv(t *testing.T) *ownerRaceEnv {
	t.Helper()
	d := testfixture.Migrated(t, "toctou285.db")
	var pid int
	var fname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &fname, &file); err != nil {
		t.Fatal(err)
	}
	toctou285RegOnce.Do(func() {
		sql.Register("toctou285-sqlite", toctou285Driver{base: &sqlite.Driver{}})
	})
	main, err := sql.Open("toctou285-sqlite", file+toctou285DSNPragmas)
	if err != nil {
		t.Fatal(err)
	}
	main.SetMaxOpenConns(4)
	if err := main.Ping(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { main.Close() })
	inj, err := sql.Open("sqlite", file+toctou285DSNPragmas)
	if err != nil {
		t.Fatal(err)
	}
	inj.SetMaxOpenConns(4)
	if err := inj.Ping(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inj.Close() })

	hash, _ := auth.HashPassword("adminpass1")
	if _, err := store.CreateUser(d, "admin", "", hash, "admin"); err != nil {
		t.Fatal(err)
	}
	s := &api.Server{DB: main, JWTSecret: "test-secret-0123456789abcdefghij", JWTTTL: time.Hour,
		Version: "v9.9.9"}
	mux := http.NewServeMux()
	mux.Handle("POST /api/auth/login", s.RateLimitLogin(s.Login))
	mux.Handle("POST /api/admin/backends", s.Admin(s.AdminCreateBackend))
	mux.Handle("PATCH /api/admin/backends/{id}", s.Admin(s.AdminUpdateBackend))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	resp, err := http.Post(srv.URL+"/api/auth/login", "application/json",
		strings.NewReader(`{"username":"admin","password":"adminpass1"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("login did not yield a token (status %d)", resp.StatusCode)
	}
	return &ownerRaceEnv{srv: srv, db: main, inj: inj, tok: out.Token}
}

func (e *ownerRaceEnv) do(t *testing.T, method, path, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.tok)
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// errMessage (fedmodel_guard_test.go) reads the {"error":{"message":…}}
// envelope and closes the body — the pins below rely on both.

// ------------------------------------------------------------- the two doors

// TestAdminCreateBackendOwnerRaceAnswersDocumented400 pins window 1 at the
// door: POST /api/admin/backends racing AdminDeleteUser must answer the
// documented 400 — pre-fix the raw FK violation hit the default arm (500
// "backend create failed").
func TestAdminCreateBackendOwnerRaceAnswersDocumented400(t *testing.T) {
	e := newOwnerRaceEnv(t)
	victim, err := store.CreateUser(e.db, "victim", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan := &toctou285Plan{
		match: func(q string) bool {
			return strings.Contains(q, "INSERT INTO backends") && strings.Contains(q, "owner_user_id")
		},
		fire: func() error {
			_, err := e.inj.Exec(`DELETE FROM users WHERE id=?`, victim.ID)
			return err
		},
	}
	armToctou285(plan)
	resp := e.do(t, "POST", "/api/admin/backends",
		`{"name":"race-be","base_url":"http://race285.invalid:8080","owner_user_id":`+strconv.FormatInt(victim.ID, 10)+`}`)
	disarmToctou285()
	defer resp.Body.Close()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the create INSERT — this pin is vacuous")
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create with concurrently deleted owner = %d %q, want 400 (the documented refusal)",
			resp.StatusCode, errMessage(t, resp))
	}
	if msg := errMessage(t, resp); !strings.Contains(msg, "owner user does not exist") {
		t.Fatalf("400 lost the documented message: %q", msg)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM backends WHERE name='race-be'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("guarded create landed %d rows, want 0", n)
	}
	if ok, err := store.UserExists(e.db, victim.ID); err != nil || ok {
		t.Fatalf("injected deletion did not land (exists=%v err=%v) — the race arm proved nothing", ok, err)
	}
}

// TestAdminPatchBackendOwnerRaceAnswersDocumented400 pins window 2 at the
// door: PATCH /api/admin/backends/{id} racing AdminDeleteUser must answer
// the documented 400 — pre-fix the raw FK violation hit the ownerErr
// default arm (500 "backend update failed"), and the handler had no
// ErrInvalid arm at all for the owner step.
func TestAdminPatchBackendOwnerRaceAnswersDocumented400(t *testing.T) {
	e := newOwnerRaceEnv(t)
	be, err := store.CreateBackendWithOwner(e.db, "patch-target", "http://patch285.invalid:8080", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	victim, err := store.CreateUser(e.db, "victim", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan := &toctou285Plan{
		match: func(q string) bool {
			return strings.Contains(q, "UPDATE backends SET owner_user_id")
		},
		fire: func() error {
			_, err := e.inj.Exec(`DELETE FROM users WHERE id=?`, victim.ID)
			return err
		},
	}
	armToctou285(plan)
	resp := e.do(t, "PATCH", "/api/admin/backends/"+strconv.FormatInt(be.ID, 10),
		`{"owner_user_id":`+strconv.FormatInt(victim.ID, 10)+`}`)
	disarmToctou285()
	defer resp.Body.Close()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the owner UPDATE — this pin is vacuous")
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("patch with concurrently deleted owner = %d %q, want 400 (the documented refusal)",
			resp.StatusCode, errMessage(t, resp))
	}
	if msg := errMessage(t, resp); !strings.Contains(msg, "owner user does not exist") {
		t.Fatalf("400 lost the documented message: %q", msg)
	}
	var owner sql.NullInt64
	if err := e.db.QueryRow(`SELECT owner_user_id FROM backends WHERE id=?`, be.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner.Valid {
		t.Fatalf("refused re-point landed owner %d, want the row untouched (NULL)", owner.Int64)
	}
	if ok, err := store.UserExists(e.db, victim.ID); err != nil || ok {
		t.Fatalf("injected deletion did not land (exists=%v err=%v) — the race arm proved nothing", ok, err)
	}
}
