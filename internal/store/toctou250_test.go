// #250 — writer guards belong INSIDE the write statement. Both anchors of
// the ticket verified a precondition on one pooled connection and then wrote
// on another (neither function opens a tx; the pool is 4 connections; FK
// enforcement is ON via the DSN): a user deleted mid-window made
// CreateBackendWithOwnerCapped raise a raw FK violation — a 500 at the door
// instead of the intended ErrInvalid/400 — and a remote backend converted to
// local mid-rotate received an inert rb- token hash on a row that no longer
// serves the remote protocol.
//
// These pins reproduce BOTH interleavings DETERMINISTICALLY: a wrapping
// driver fires the concurrent mutate on a SEPARATE handle immediately BEFORE
// delegating the target write statement (modernc's conn implements
// driver.ExecerContext, so every db.Exec routes through the hook — the
// busy-counting driver precedent in busyscan_test.go). No sleeps, no
// goroutine races, no timing budget (#268 lesson): the mutation always lands
// inside the verify→write window, and the "hook fired" assertion makes a
// bypassed wrapper fail LOUD instead of passing vacuously.
//
// Pre-fix the race arms die on the uncontrolled outcome (raw FK error /
// token minted onto the converted row); the contract arms pass pre-fix BY
// DESIGN — they pin the semantics the folded guard must preserve.
package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"

	"modernc.org/sqlite"

	"llm-relay/internal/store"
)

// ---------------------------------------------------------------- intercept

// toctouDSNPragmas is the production pragma DSN (internal/db/db.go) — foreign
// keys ON is load-bearing here: the B.105 race arm only reproduces because
// the driver raises the FK violation the old code let surface.
const toctouDSNPragmas = "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
	"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"

// toctouPlan is one armed interleaving: match identifies the target write
// statement by its SQL text; fire lands the concurrent mutation on the
// injection handle. It fires at most once (fired), so an unrelated statement
// earlier in the call can never consume the arm.
type toctouPlan struct {
	match func(query string) bool
	fire  func() error
	fired bool
}

var toctou struct {
	sync.Mutex
	plan *toctouPlan
}

func armToctou(p *toctouPlan) {
	toctou.Lock()
	toctou.plan = p
	toctou.Unlock()
}

func disarmToctou() {
	toctou.Lock()
	toctou.plan = nil
	toctou.Unlock()
}

type toctouDriver struct{ base driver.Driver }

func (d toctouDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return toctouConn{c}, nil
}

type toctouConn struct{ driver.Conn }

// ExecContext is the intercept point: on a matching, not-yet-fired statement
// the plan's mutate runs FIRST (on the injection handle — a different pooled
// connection, exactly the cross-connection window the ticket describes),
// then the write proceeds against the shifted state.
func (c toctouConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	toctou.Lock()
	p := toctou.plan
	if p != nil && !p.fired && p.match(query) {
		p.fired = true
		toctou.Unlock()
		if err := p.fire(); err != nil {
			return nil, err
		}
	} else {
		toctou.Unlock()
	}
	q, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.ExecContext(ctx, query, args)
}

var toctouRegOnce sync.Once

// toctouHarness returns two handles on ONE migrated file with the production
// pragmas: main rides the wrapping driver (the store functions under test run
// against it), inj is the plain handle the armed plans mutate through.
func toctouHarness(t *testing.T) (main, inj *sql.DB) {
	t.Helper()
	d := migratedDB(t)
	var pid int
	var fname, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&pid, &fname, &file); err != nil {
		t.Fatal(err)
	}
	toctouRegOnce.Do(func() {
		sql.Register("toctou250-sqlite", toctouDriver{base: &sqlite.Driver{}})
	})
	main, err := sql.Open("toctou250-sqlite", file+toctouDSNPragmas)
	if err != nil {
		t.Fatal(err)
	}
	main.SetMaxOpenConns(4)
	if err := main.Ping(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { main.Close() })
	inj, err = sql.Open("sqlite", file+toctouDSNPragmas)
	if err != nil {
		t.Fatal(err)
	}
	inj.SetMaxOpenConns(4)
	if err := inj.Ping(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inj.Close() })
	return main, inj
}

// ------------------------------------------------------------- B.105 (store)

// TestCappedCreateOwnerGuardLivesInsideTheInsert pins the #250 B.105 door:
// the owner-existence guard must be part of the capped INSERT itself, so a
// user deleted between the pre-check and the write can only ever produce the
// documented ErrInvalid (400) — never a raw FK violation (500), never a
// mislabelled ErrCapFull.
func TestCappedCreateOwnerGuardLivesInsideTheInsert(t *testing.T) {
	main, inj := toctouHarness(t)

	// Contract arm (green pre-fix BY DESIGN): an owner that never existed is
	// ErrInvalid — the message the folded guard must keep answering.
	const ghostID = 424242
	_, err := store.CreateBackendWithOwnerCapped(main, "ghost", "http://ghost.invalid", "", ghostID, 5)
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("unknown owner = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "owner user does not exist") {
		t.Fatal("unknown-owner refusal lost its documented message")
	}

	// Classification arm (green pre-fix BY DESIGN): with the owner present,
	// a rejected write is ErrCapFull — the n==0 branch must tell the cap and
	// the owner guard apart, not fold every miss into one error.
	alice, err := store.CreateUser(main, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBackendWithOwnerCapped(main, "b1", "http://b1.invalid", "", alice.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBackendWithOwnerCapped(main, "b2", "http://b2.invalid", "", alice.ID, 1); !errors.Is(err, store.ErrCapFull) {
		t.Fatalf("over-cap create = %v, want ErrCapFull", err)
	}

	// THE RACE: victim owns nothing; the deletion lands on the injection
	// handle the instant BEFORE the capped INSERT executes — the pre-check
	// above it has already passed. Pre-fix this surfaces the raw driver FK
	// violation (a 500 at the door); the guard must live in the statement.
	victim, err := store.CreateUser(main, "victim", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan := &toctouPlan{
		match: func(q string) bool {
			return strings.Contains(q, "INSERT INTO backends") && strings.Contains(q, "owner_user_id")
		},
		fire: func() error {
			_, err := inj.Exec(`DELETE FROM users WHERE id=?`, victim.ID)
			return err
		},
	}
	armToctou(plan)
	_, err = store.CreateBackendWithOwnerCapped(main, "latecomer", "http://late.invalid", "", victim.ID, 5)
	disarmToctou()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the capped INSERT — this pin is vacuous")
	}
	if err == nil {
		t.Fatal("create with a concurrently deleted owner succeeded — the guard left the write statement")
	}
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("concurrently deleted owner = %v, want ErrInvalid (the documented 400)", err)
	}
	if !strings.Contains(err.Error(), "owner user does not exist") {
		t.Fatalf("race refusal lost the documented message: %v", err)
	}
	var n int
	if err := main.QueryRow(`SELECT COUNT(*) FROM backends WHERE name='latecomer'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("guarded create landed %d rows, want 0", n)
	}
	if ok, err := store.UserExists(main, victim.ID); err != nil || ok {
		t.Fatalf("injected deletion did not land (exists=%v err=%v) — the race arm proved nothing", ok, err)
	}
}

// ------------------------------------------------------------- B.119 (store)

// TestRotateRemoteTokenSchemeGuardLivesInsideTheUpdate pins the #250 B.119
// door: the rotate UPDATE must carry the remote-scheme guard itself, so a
// backend converted to local between the verify and the write can never
// receive an rb- token hash — and the miss keeps the documented
// ErrNotFound-vs-ErrInvalid split.
func TestRotateRemoteTokenSchemeGuardLivesInsideTheUpdate(t *testing.T) {
	main, inj := toctouHarness(t)

	hashOf := func(t *testing.T, id int64) string {
		t.Helper()
		var h string
		if err := main.QueryRow(`SELECT COALESCE(remote_token_hash,'') FROM backends WHERE id=?`, id).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}

	// Control arm (green pre-fix BY DESIGN): a healthy remote backend rotates
	// and the hash actually moves — the folded guard must not over-block.
	healthy, _, err := store.CreateRemoteBackend(main, "healthy")
	if err != nil {
		t.Fatal(err)
	}
	h0 := hashOf(t, healthy.ID)
	if _, err := store.RotateRemoteToken(main, healthy.ID); err != nil {
		t.Fatalf("rotate of a healthy remote backend = %v, want success", err)
	}
	if h1 := hashOf(t, healthy.ID); h1 == h0 || h1 == "" {
		t.Fatal("rotate did not move the stored hash — the guard broke the happy path")
	}

	// Contract arm (green pre-fix BY DESIGN): an unknown id is ErrNotFound.
	if _, err := store.RotateRemoteToken(main, 424242); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id = %v, want ErrNotFound", err)
	}

	// THE RACE: the conversion lands on the injection handle the instant
	// BEFORE the rotate UPDATE executes — the BackendByID verify above it has
	// already passed. Pre-fix the UPDATE mints a fresh rb- hash onto the
	// converted-local row (inert token, 200 at the door); the guard must live
	// in the statement.
	converted, _, err := store.CreateRemoteBackend(main, "converted")
	if err != nil {
		t.Fatal(err)
	}
	hOld := hashOf(t, converted.ID)
	plan := &toctouPlan{
		match: func(q string) bool {
			return strings.Contains(q, "UPDATE backends SET remote_token_hash")
		},
		fire: func() error {
			_, err := inj.Exec(`UPDATE backends SET base_url=? WHERE id=?`, "http://converted.invalid", converted.ID)
			return err
		},
	}
	armToctou(plan)
	_, err = store.RotateRemoteToken(main, converted.ID)
	disarmToctou()
	if !plan.fired {
		t.Fatal("the wrapping driver never saw the rotate UPDATE — this pin is vacuous")
	}
	if err == nil {
		t.Fatal("rotate of a mid-flight converted backend minted a token — the guard left the write statement")
	}
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("mid-flight converted backend = %v, want ErrInvalid (the documented 400)", err)
	}
	if hNew := hashOf(t, converted.ID); hNew != hOld {
		t.Fatal("an inert rb- hash landed on the converted-local row")
	}
}
