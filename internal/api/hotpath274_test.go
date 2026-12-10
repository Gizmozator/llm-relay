// #274: the dashboard hot-path reads that still park under a pool wedge.
//
// Three context-free reads remained upstream of the #243-bounded TLS read:
// the Auth middleware's store.UserByID re-check (plus the same bare pattern
// in Me, UpdateMe and AdminListUserKeys), currencySetting → store.GetSetting,
// and userBackendsEnabled → settingBool → store.GetSetting. Each pin below
// drives ONE converted site against a deterministic stall and must fail on
// the pre-fix tree (RED first, per house discipline) and pass after the
// plumbing lands. Framing, per the ticket: this is defense-in-depth
// liveness under a wedge from ANY cause — no reachable production saturation
// is claimed (the nested-reader source was refuted by the #230 AST audit;
// #243's probes held connections artificially).
//
// Two harness shapes, each the proven house template:
//
//   - the CANCEL arms use #292's real-pool wedge: SetMaxOpenConns(1) with
//     the sole connection held by an open tx, and a request context
//     cancelled BEFORE the handler begins (zero sleeps — #268 discipline).
//     A read that honours the request ctx dies at conn acquisition with
//     context.Canceled at once; a context-free read queues forever. The
//     2 s ceiling is a deadlock breaker, not a timing bet: an
//     acquisition-queue wake on an already-cancelled ctx is the microsecond
//     class, while the production bound is 5 s — so a mutant that swaps the
//     r.Context() parent for context.Background() would answer at ~5 s and
//     die on the ceiling too (the #243 margin-disclosure class), and the
//     bare read never answers at all. The wedge is restored deterministically
//     in t.Cleanup (rollback + pool width back), so nothing bleeds into
//     sibling tests on this shared box.
//   - the BOUND arm uses #243's driver-keyed stall: a wrapping sqlite driver
//     blocks the keyed query until its context is done — exactly how
//     database/sql's conn-acquisition queue wakes, and nothing else. The
//     request context is Background (the connected-but-stuck client: no
//     hangup exists to free the handler), so ONLY a minted deadline can
//     wake the read. Zero real connections are held — there is no pool to
//     restore — the stall disarms at cleanup even on failure paths, and a
//     same-run recovery step proves the handle still answers the healthy
//     shape once it does.
//
// The census arm is shape-by-necessity, disclosed as such (#292's needle
// precedent): the r.Context() PARENT of each mint is a lexical property —
// swapping it for context.Background() keeps every cancelled-ctx arm green
// (the deadline still fires) while re-parking departed-client reads for the
// full bound. The exact-spelling count per file fails closed on either
// drift: a mint dropped, a parent swapped, a bound renamed.
package api_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

// cancelSettle bounds every CANCEL arm. See the header: an
// acquisition-queue wake on a pre-cancelled ctx is microseconds; the
// production bound is 5 s; 2 s sits far above the honest answer and far
// below the bound a Background-parented mint would burn.
const cancelSettle = 2 * time.Second

// ---------------------------------------------------------------- stall harness (#243 shape, generalized key)

var (
	stallHPOnce   sync.Once
	stallHPActive atomic.Bool
	stallHPKey    atomic.Value // string
	stallHPhits   atomic.Int64
)

// stallHPDriver wraps the sqlite driver; while armed, every query whose
// text contains the armed key blocks until its context is done (the
// wedged-pool shape) and then surfaces ctx.Err() — the same error class
// database/sql returns when an acquisition wait ends on a cancelled or
// expired context. Queries that do not match pass through untouched.
type stallHPDriver struct{ base driver.Driver }

func (d stallHPDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return stallHPConn{c}, nil
}

type stallHPConn struct{ driver.Conn }

func (c stallHPConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	key, _ := stallHPKey.Load().(string)
	if key != "" && strings.Contains(q, key) && stallHPActive.Load() {
		stallHPhits.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	qc, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return qc.QueryContext(ctx, q, args)
}

// newHotPathStallEnv returns a Server whose DB handle runs through the
// stall-capable driver against a fresh copy of the migrated template (a
// second handle on the same file — WAL lets both read, the #243 shape),
// plus the underlying handle for seeding.
func newHotPathStallEnv(t *testing.T) (*api.Server, *sql.DB) {
	t.Helper()
	d := testfixture.Migrated(t, "hotpath274.db")
	var seq int
	var name, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	stallHPOnce.Do(func() {
		sql.Register("stall-hp-sqlite", stallHPDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("stall-hp-sqlite", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return &api.Server{DB: h}, d
}

// armHotStall engages the stall on the given query-key fragment and
// guarantees it disarms at cleanup, even on a failure path — a global that
// stays armed would wedge every sibling test.
func armHotStall(t *testing.T, key string) {
	t.Helper()
	stallHPKey.Store(key)
	stallHPActive.Store(true)
	stallHPhits.Store(0)
	t.Cleanup(func() {
		stallHPActive.Store(false)
		stallHPKey.Store("")
	})
}

// wedgeSoleConn takes the pool's ONE connection and holds it with an open
// tx: any read that cannot be cancelled queues for it forever (the #292
// wedge). Restored deterministically at cleanup — rollback first, then the
// pool width — so no sibling run on this shared box sees a wedged pool.
func wedgeSoleConn(t *testing.T, d *sql.DB) *sql.Tx {
	t.Helper()
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tx.Rollback()
		d.SetMaxOpenConns(4)
	})
	return tx
}

// ---------------------------------------------------------------- site 1: the Auth re-check

// The Auth middleware gates EVERY authed endpoint: its live-row re-check is
// the first store read of the whole dashboard surface. Pre-fix it took a
// bare *sql.DB, so with the pool wedged a cancelled (departed) request
// parked the handler — and its place in the conn-acquisition queue — for as
// long as the wedge lasts. Post-fix the read rides the request ctx under
// hotReadTimeout and answers its 500 at once.
func TestAuthUserRecheckHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e) // mint the JWT BEFORE the wedge: login reads the users table

	wedgeSoleConn(t, e.db)

	called := false
	next := func(w http.ResponseWriter, r *http.Request, c *auth.Claims) { called = true }
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // departed before the middleware began (#292's zero-sleep shape)

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.Auth(next)(w, req)
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled auth re-check = %d, want 500 — the read failed on the cancelled ctx and the middleware said so", resp.StatusCode)
		}
		if called {
			t.Error("the wrapped handler ran despite the failed re-check — the gate let a departed request through")
		}
	case <-time.After(cancelSettle):
		t.Fatal("Auth's user re-check parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

// ---------------------------------------------------------------- sites 2-4: Me, UpdateMe, AdminListUserKeys

// The same bare re-check pattern in the three plain handlers the ticket
// named. Each arm drives its handler directly (no mux, no token) so the
// stall attributes to THE read under test and nothing else.
func TestMeHandlerHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	wedgeSoleConn(t, e.db)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.Me(w, req, &auth.Claims{UserID: 1})
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled Me = %d, want 500", resp.StatusCode)
		}
	case <-time.After(cancelSettle):
		t.Fatal("Me's user read parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

func TestUpdateMeHandlerHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	wedgeSoleConn(t, e.db)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPatch, "/api/me", strings.NewReader(`{"display_name":"Ada"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.UpdateMe(w, req, &auth.Claims{UserID: 1})
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled UpdateMe = %d, want 500", resp.StatusCode)
		}
	case <-time.After(cancelSettle):
		t.Fatal("UpdateMe's user read parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

func TestAdminListUserKeysHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	wedgeSoleConn(t, e.db)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/keys?user_id=1", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.AdminListUserKeys(w, req, &auth.Claims{Role: "admin"})
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled AdminListUserKeys = %d, want 500", resp.StatusCode)
		}
	case <-time.After(cancelSettle):
		t.Fatal("AdminListUserKeys' existence check parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

// ---------------------------------------------------------------- site 2b: currencySetting (via Info)

// /api/info reads the currency FIRST (before the #243-bounded TLS leg), so
// with the pool wedged and the request cancelled, the pre-fix handler parked
// on the bare settings read and never even reached the TLS branch. Post-fix
// the currency read rides the request ctx and the handler answers its 500.
func TestInfoCurrencyReadHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	wedgeSoleConn(t, e.db)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/info", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.Info(w, req, &auth.Claims{Role: "admin"})
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled Info = %d, want 500 — the currency read failed on the cancelled ctx and the handler said so", resp.StatusCode)
		}
	case <-time.After(cancelSettle):
		t.Fatal("Info's currency read parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

// ---------------------------------------------------------------- site 3: userBackendsEnabled (the gate)

// The self-service gate runs its settings read BEFORE auth, on every
// request to the backends surface. Pre-fix it parked under the wedge;
// post-fix the cancelled ctx fails the read and settingBool's documented
// fail-closed polarity (unreadable = off) answers the request as if the
// feature were off — http.NotFound, byte-identical to a disabled toggle.
func TestUserBackendsGateHonoursCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	wedgeSoleConn(t, e.db)

	called := false
	next := func(w http.ResponseWriter, r *http.Request, c *auth.Claims) { called = true }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/backends", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.UserBackends(next)(w, req)
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusNotFound {
			t.Errorf("cancelled gate = %d, want 404 — the fail-closed polarity (unreadable = off) is the documented shape (#274)", resp.StatusCode)
		}
		if called {
			t.Error("the gated surface ran despite the failed settings read")
		}
	case <-time.After(cancelSettle):
		t.Fatal("the user_backends gate parked on a cancelled request with the pool wedged — it ignores the request ctx (#274)")
	}
}

// ---------------------------------------------------------------- the BOUND leg (driver-keyed stall, #243 shape)

// The cancel arms prove the request ctx REACHES the read; this arm proves
// the minted deadline FIRES when no hangup exists to free the handler — the
// connected-but-stuck client the server's deliberate lack of a blanket
// WriteTimeout (SSE must survive, main.go) cannot bound. The request
// context is Background and the users read is stalled at the driver, so
// only a context.WithTimeout(r.Context(), hotReadTimeout) mint can wake it:
// at the production bound, with the #243 settle rule (≥2× the bound, so an
// inflated bound dies here too). Pre-fix (context-free read) this parks
// forever: RED. The stall holds ZERO real connections and disarms at
// cleanup; the recovery step proves the handle still answers healthy.
func TestMeUserReadBoundedUnderStall(t *testing.T) {
	s, d := newHotPathStallEnv(t)
	u, err := store.CreateUser(d, "hotpath274", "", "not-a-real-hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	armHotStall(t, "FROM users WHERE id=")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil) // Background ctx: the client never hangs up
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Me(rec, req, &auth.Claims{UserID: u.ID})
	}()
	const settle = 10 * time.Second // ≥2× the 5 s production bound: the deadline must fire first
	select {
	case <-done:
	case <-time.After(settle):
		t.Fatalf("/api/me parked past %v with the user read stalled at the driver — the bound does not bite (stall hits: %d)",
			settle, stallHPhits.Load())
	}
	if n := stallHPhits.Load(); n == 0 {
		t.Fatal("the users read was never reached — the pin did not exercise the #274 call site")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 — the deadline-class failure surfaces as the handler's error path", rec.Code)
	}

	// Same-run recovery: disarm, and the very next read answers the seeded
	// row (the handle was never damaged; nothing real was ever held). The
	// bare form keeps this pin compiling on the pre-fix tree — post-fix it
	// rides the delegation, so it proves the shim too.
	stallHPActive.Store(false)
	stallHPKey.Store("")
	got, err := store.UserByID(s.DB, u.ID)
	if err != nil || got == nil || got.ID != u.ID {
		t.Fatalf("post-disarm recovery read = %+v/%v, want the seeded user", got, err)
	}
}

// ---------------------------------------------------------------- the census (shape-by-necessity, #292 precedent)

// Every #274 mint must read EXACTLY as context.WithTimeout(r.Context(),
// hotReadTimeout): the count per file fails closed on a dropped mint, a
// swapped Background parent, or a renamed bound. Behavioural coverage of
// the parent property lives in the cancel arms (their ceiling sits below
// the production bound, so a Background parent dies there too); this arm
// is the lexical net under all six sites, including the two whose mint the
// cancel arms cannot discriminate on their own.
func TestHotPathMintCensus(t *testing.T) {
	for _, m := range []struct {
		file string
		want int
		why  string
	}{
		{"api.go", 5, "Auth re-check, Me, UpdateMe, AdminListUserKeys and currencySetting (#274)"},
		{"userbackends.go", 2, "userBackendsEnabled and userBackendsAllowPrivate (#274)"},
	} {
		b, err := os.ReadFile(m.file)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), "context.WithTimeout(r.Context(), hotReadTimeout)"); n != m.want {
			t.Errorf("%s: request-ctx-bounded hot-path mints = %d, want %d (%s) — a mint dropped, re-parented to Background or renamed parks a departed client's read for the full bound or worse (#274)",
				m.file, n, m.want, m.why)
		}
	}
}
