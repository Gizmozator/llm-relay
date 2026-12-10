// /api/info pool-wedge pin (#243): the fingerprint lookup must answer within
// a bound instead of parking when its store read cannot complete. The ticket's
// harness sketch exhausts the REAL pool; that shape cannot attribute the hang
// to the call site under test — Info's earlier reads were context-free when
// this pin was written (Auth's UserByID re-check on the mux path,
// currencySetting, userBackendsEnabled); #274 has since bounded all three,
// but a whole-pool wedge would still starve whatever bare read remains
// FIRST, muddying attribution. Instead the stall is injected AT THE DRIVER, keyed on the
// remote_tls query, and it wakes exactly the way database/sql's conn-
// acquisition queue does — on ctx.Done() and nothing else. That isolates the
// converted leg deterministically: the pre-fix context.Background() read
// parks forever, any caller-bound read wakes. The harness holds ZERO real
// connections, so there is no pool to restore and no bleed into sibling
// tests; a same-run recovery step proves the handle still answers the healthy
// shape after the stall disarms.
package api_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/testfixture"
)

var (
	stallTLSOnce   sync.Once
	stallTLSActive atomic.Bool
	stallTLSHits   atomic.Int64
)

// stallTLSDriver wraps the sqlite driver; while armed, every remote_tls
// query blocks until its context is done (the wedged-pool shape) and then
// surfaces ctx.Err() — the same error class database/sql returns when an
// acquisition wait ends on a cancelled or expired context.
type stallTLSDriver struct{ base driver.Driver }

func (d stallTLSDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return stallTLSConn{c}, nil
}

type stallTLSConn struct{ driver.Conn }

func (c stallTLSConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "remote_tls") && stallTLSActive.Load() {
		stallTLSHits.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	qc, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return qc.QueryContext(ctx, q, args)
}

// newInfoStallEnv returns a Server whose DB handle runs through the
// stall-capable driver against a fresh copy of the migrated template (a
// second handle on the same file, WAL lets both read — the pools_test shape).
func newInfoStallEnv(t *testing.T) *api.Server {
	t.Helper()
	d := testfixture.Migrated(t, "info243.db")
	var seq int
	var name, file string
	if err := d.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	stallTLSOnce.Do(func() {
		sql.Register("stall-tls-sqlite", stallTLSDriver{base: &sqlite.Driver{}})
	})
	h, err := sql.Open("stall-tls-sqlite", file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return &api.Server{DB: h, RelayURL: "https://relay.example.test", DashboardURL: "https://dash.example.test"}
}

// armTLSStall engages the stall and guarantees it disarms at cleanup, even on
// a failure path — a global that stays armed would wedge every sibling test.
func armTLSStall(t *testing.T) {
	t.Helper()
	stallTLSActive.Store(true)
	stallTLSHits.Store(0)
	t.Cleanup(func() { stallTLSActive.Store(false) })
}

type infoView struct {
	RelayURL    string `json:"relay_url"`
	Fingerprint string `json:"tls_fingerprint"`
	TLSError    bool   `json:"tls_fingerprint_error"`
}

func decodeInfo(t *testing.T, rec *httptest.ResponseRecorder) infoView {
	t.Helper()
	var out infoView
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode info body: %v (body=%q)", err, rec.Body.String())
	}
	return out
}

// TestInfoFingerprintLookupBoundedUnderWedge pins the BOUND leg: with the
// TLS read stalled and a client that never hangs up (request context =
// Background — the script/monitoring shape, no client abort exists), the
// handler must still answer within the production bound plus slack. It runs
// at the PRODUCTION infoTLSTimeout on purpose, so an inflated bound dies
// here too. Pre-fix (context-free RemoteTLSGet) this parks forever: RED.
func TestInfoFingerprintLookupBoundedUnderWedge(t *testing.T) {
	s := newInfoStallEnv(t)
	armTLSStall(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/info", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Info(rec, req, &auth.Claims{Role: "admin"})
	}()
	const settle = 10 * time.Second // ≥2× the production bound: the deadline must fire first
	select {
	case <-done:
	case <-time.After(settle):
		t.Fatalf("/api/info parked past %v with the TLS read stalled — the wedge survives (remote_tls reads entered: %d)",
			settle, stallTLSHits.Load())
	}
	if n := stallTLSHits.Load(); n == 0 {
		t.Fatal("the remote_tls read was never reached — the pin did not exercise the #243 call site")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 — a stalled fingerprint degrades the row to the documented tls_fingerprint_error flag (#135 wire shape), never a non-200", rec.Code)
	}
	out := decodeInfo(t, rec)
	if !out.TLSError || out.Fingerprint != "" {
		t.Errorf("stalled lookup = %+v, want tls_fingerprint_error=true and no fingerprint", out)
	}
	if out.RelayURL == "" {
		t.Errorf("relay_url missing from the degraded row: %+v", out)
	}

	// Same-run recovery: disarm, and the very next call answers the healthy
	// shape (the template ships no cert row → the key is omitted, no flag).
	stallTLSActive.Store(false)
	rec2 := httptest.NewRecorder()
	s.Info(rec2, httptest.NewRequest("GET", "/api/info", nil), &auth.Claims{Role: "admin"})
	if rec2.Code != http.StatusOK {
		t.Fatalf("post-disarm status = %d, want 200", rec2.Code)
	}
	out2 := decodeInfo(t, rec2)
	if out2.TLSError || out2.Fingerprint != "" || out2.RelayURL == "" {
		t.Errorf("post-disarm info = %+v, want the healthy payload (no flag, no fingerprint, relay_url present)", out2)
	}
}

// TestInfoFingerprintLookupHonorsClientCancel pins the CANCEL leg: a client
// that hangs up mid-read (the browser tab closing) must free the handler at
// once, not at the deadline. The cancel lands 50 ms in — far inside the
// production bound — and the answer must arrive far inside it, so only a
// cancel-aware read can pass: a bound-only read answers at the full bound,
// which dies on the 3 s ceiling (still ≪ the 5 s bound, so the discrimination
// margin holds on both sides). Pre-fix (context-free) this parks: RED.
func TestInfoFingerprintLookupHonorsClientCancel(t *testing.T) {
	s := newInfoStallEnv(t)
	armTLSStall(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/info", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Info(rec, req, &auth.Claims{Role: "admin"})
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("/api/info ignored the client cancel — parked past 3 s while the bound alone answers at 5 s (remote_tls reads entered: %d)",
			stallTLSHits.Load())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (degraded-row shape)", rec.Code)
	}
	out := decodeInfo(t, rec)
	if !out.TLSError || out.Fingerprint != "" {
		t.Errorf("cancelled lookup = %+v, want tls_fingerprint_error=true and no fingerprint", out)
	}
}
