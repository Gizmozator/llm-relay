// Internal tests (package api) for the #229 export write deadline: the
// handler holds one of two process-wide slots across its final w.Write and
// the server runs with NO blanket WriteTimeout (deliberate — SSE must
// survive), so a client that reads zero bytes once pinned a slot forever;
// two of those 429'd the CSV export for everyone.
//
// These pins run against a REAL listener on purpose. httptest.ResponseRecorder
// cannot carry a write deadline at all — http.NewResponseController answers
// ErrNotSupported for it (pinned by the first test below) — so a
// recorder-based "proof" would pass vacuously no matter what the handler
// does. The second test proves EMPIRICALLY that SetWriteDeadline fires on a
// real connection before the stall pin trusts it; the third test then builds
// the actual DoS: two clients that read the header block and never read
// again, each holding a slot, with a third export demanding its way back in.
package api

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

// Trap-2 control: a recorder is exactly the writer a naive pin would reach
// for, and it silently cannot express a write deadline. If this ever stops
// being true, the stall pin's real-listener requirement needs re-auditing.
func TestResponseControllerDeadlineUnsupportedOnRecorder(t *testing.T) {
	rec := httptest.NewRecorder()
	err := http.NewResponseController(rec).SetWriteDeadline(time.Now().Add(time.Second))
	if err == nil {
		t.Fatal("recorder accepted SetWriteDeadline — recorder-based stall pins would be vacuous; re-audit")
	}
	if !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("recorder SetWriteDeadline err = %v, want one matching http.ErrNotSupported", err)
	}
}

// The real-listener half of the audit: prove the deadline actually fires —
// a stalled reader plus a short deadline must kill the handler's write with
// a timeout-class error near the deadline. Without this, the stall pin
// could "pass" merely because the environment absorbed the body.
func TestResponseControllerDeadlineFiresOnRealListener(t *testing.T) {
	type outcome struct {
		n       int
		err     error
		elapsed time.Duration
	}
	ch := make(chan outcome, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if e := http.NewResponseController(w).SetWriteDeadline(start.Add(300 * time.Millisecond)); e != nil {
			ch <- outcome{err: e}
			return
		}
		n, werr := w.Write(make([]byte, 8<<20)) // 8 MiB; the client reads none of it
		ch <- outcome{n: n, err: werr, elapsed: time.Since(start)}
	}))
	// Force the stuck connection closed FIRST so srv.Close can never wait on
	// a handler this test already gave up on.
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET /export HTTP/1.1\r\nHost: stalled\r\n\r\n")); err != nil {
		t.Fatalf("request: %v", err)
	}
	// Read the header block, then STOP READING: the receive window closes
	// and the 8 MiB write below has nowhere to go.
	if err := conn.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatalf("read deadline: %v", err)
	}
	buf := make([]byte, 512)
	acc := ""
	for !strings.Contains(acc, "\r\n\r\n") {
		n, rerr := conn.Read(buf)
		if n > 0 {
			acc += string(buf[:n])
		}
		if rerr != nil {
			t.Fatalf("reading response headers: %v (got %q)", rerr, acc)
		}
	}

	select {
	case o := <-ch:
		if o.err == nil {
			t.Fatalf("an 8 MiB write to a 0-byte reader completed outright (n=%d in %v): the environment absorbed the body and the stall pin would be vacuous — enlarge the payload", o.n, o.elapsed)
		}
		var ne net.Error
		if !errors.Is(o.err, os.ErrDeadlineExceeded) && !(errors.As(o.err, &ne) && ne.Timeout()) {
			t.Errorf("stalled write died with %v, want a deadline/timeout-class error", o.err)
		}
		if o.elapsed < 200*time.Millisecond {
			t.Errorf("write died after %v, far under the 300ms deadline — failing for the wrong reason", o.elapsed.Round(time.Millisecond))
		}
		if o.elapsed > 5*time.Second {
			t.Errorf("write died after %v, way past the 300ms deadline", o.elapsed.Round(time.Millisecond))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("handler never returned: SetWriteDeadline did not fire on a real listener")
	}
}

// headerOutcome is what a stalled client's reader goroutine reports: the
// header block once it saw one, or why one never arrived. Goroutines never
// call t.Fatalf (vet forbids it off the test goroutine) — they report.
type headerOutcome struct {
	hdr string
	err error
}

// startStalledClient dials addr, sends one GET for path, reads the header
// block and then STOPS READING — the slowloris shape #229 is about. The
// receive buffer is shrunk to the kernel minimum so the stall forms after a
// few hundred KB of body instead of megabytes. The returned channel delivers
// the header outcome; the caller owns closing the conn.
func startStalledClient(t *testing.T, addr, path string) (net.Conn, <-chan headerOutcome) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		if err := tc.SetReadBuffer(4096); err != nil {
			t.Logf("SetReadBuffer(4096) failed (%v) — relying on payload size alone", err)
		}
	}
	req := "GET " + path + " HTTP/1.1\r\nHost: stalled\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		t.Fatalf("request: %v", err)
	}
	ch := make(chan headerOutcome, 1)
	go func() {
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		var acc strings.Builder
		buf := make([]byte, 512)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				acc.Write(buf[:n])
			}
			if strings.Contains(acc.String(), "\r\n\r\n") {
				ch <- headerOutcome{hdr: acc.String()}
				return
			}
			if rerr != nil {
				ch <- headerOutcome{err: fmt.Errorf("reading response headers: %w", rerr)}
				return
			}
		}
	}()
	return conn, ch
}

// exportStatusTap notes the status the handler committed, so the mux wrapper
// can signal completion ONLY for exports that actually ran — the 429
// refusals the occupancy probes collect also pass through the wrapper and
// must not pollute the completion channel.
type exportStatusTap struct {
	http.ResponseWriter
	code int
}

func (s *exportStatusTap) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap is load-bearing: http.NewResponseController walks the Unwrap chain
// to find the deadline-capable writer underneath. Without it the handler's
// SetWriteDeadline would answer ErrNotSupported against the wrapper and the
// pin would test nothing.
func (s *exportStatusTap) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// seedFatRows bulk-inserts n usage rows whose model_requested is a 500-char
// string: each CSV row lands around ~600 B, so n rows are a payload far past
// any socket buffer and the export write genuinely blocks on a 0-byte reader.
// Same recursive-CTE shape as the cap test (one statement, instant).
func seedFatRows(t *testing.T, d *sql.DB, userID int64, n int) {
	t.Helper()
	fat := strings.Repeat("m", 500)
	res, err := d.Exec(`INSERT INTO usage_log (ts, user_id, api_key_id, endpoint, model_requested, status_code)
		WITH RECURSIVE cnt(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM cnt WHERE x < ?)
		SELECT '2026-11-19T10:00:00Z', ?, 11, 'chat', ?, 200 FROM cnt`, n, userID, fat)
	if err != nil {
		t.Fatalf("bulk seed: %v", err)
	}
	if got, _ := res.RowsAffected(); got != int64(n) {
		t.Fatalf("bulk seed affected %d rows, want %d", got, n)
	}
}

// The #229 pin: two clients read the export's headers and never read again.
// Each must lose its write at the (injected, shortened) deadline and hand
// its export slot back — proven by a third export succeeding while the
// stalled connections are still open. Pre-fix this is RED twice over: the
// stalled handlers never return, and the third export is a 429 forever.
func TestUsageRequestsExportStalledClientReleasesSlot(t *testing.T) {
	d := testfixture.Migrated(t, "export-deadline.db")
	defer d.Close()
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	const rows = 20_000 // ~600 B/row ⇒ ~12 MB body, far past any receive window
	seedFatRows(t, d, u.ID, rows)

	// Shorten the production 60s bound so the pin stays quick; the value is
	// read by the handler goroutines, so it is set before the server exists
	// and restored only after every handler has joined (below) — the race
	// detector never sees a writer overlapping a reader.
	savedDeadline := exportWriteDeadline
	exportWriteDeadline = 2 * time.Second

	s := &Server{DB: d}
	claims := &auth.Claims{UserID: u.ID, Role: "user"}
	dones := make(chan time.Time, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/usage/requests/export", func(w http.ResponseWriter, r *http.Request) {
		sw := &exportStatusTap{ResponseWriter: w, code: http.StatusOK}
		s.UsageRequestsExport(sw, r, claims)
		if sw.code == http.StatusTooManyRequests {
			return // probe refusals are not export completions
		}
		select {
		case dones <- time.Now():
		default: // the census only needs the first handlers; never block one
		}
	})
	ts := httptest.NewServer(mux)
	// Cleanups run LIFO, in exactly the safe order: stalled conns close
	// FIRST (their RST unblocks any zombie writer), then the drain joins
	// whatever is left, then the deadline var is restored with no readers
	// in flight, and the server closes last.
	t.Cleanup(func() { exportWriteDeadline = savedDeadline })
	t.Cleanup(func() {
		for {
			select {
			case <-dones:
			case <-time.After(250 * time.Millisecond):
				return
			}
		}
	})
	var conns []net.Conn
	t.Cleanup(func() {
		for _, c := range conns {
			c.Close()
		}
	})

	const path = "/api/usage/requests/export?from=2026-11-01&to=2026-12-31"
	addr := ts.Listener.Addr().String()
	c1, s1 := startStalledClient(t, addr, path)
	conns = append(conns, c1)
	c2, s2 := startStalledClient(t, addr, path)
	conns = append(conns, c2)

	// Both handlers must reach the wire (headers out = the final write has
	// started and is blocking on a reader that will never read).
	for i, seen := range []<-chan headerOutcome{s1, s2} {
		select {
		case o := <-seen:
			if o.err != nil {
				t.Fatalf("stalled client %d: %v", i+1, o.err)
			}
			if first := strings.SplitN(o.hdr, "\n", 2)[0]; !strings.HasPrefix(first, "HTTP/1.1 200") {
				t.Fatalf("stalled client %d: first header line %q, want a 200", i+1, first)
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("stalled client %d: no response headers within 60s — build stalled or the route broke", i+1)
		}
	}

	// Occupancy: while both writes are stalled, every new export must be
	// refused — and MUST stay refused for the whole probe window. A handler
	// that released its slot before the write fails here (the probes turn
	// into 200s), which is the memory-hole semantics #229 must not trade away.
	probe := &http.Client{Timeout: 15 * time.Second}
	stop := time.Now().Add(750 * time.Millisecond) // well inside the 2s deadline
	probes := 0
	for time.Now().Before(stop) {
		resp, err := probe.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("occupancy probe %d: %v", probes, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("occupancy probe %d: status %d, want 429 — a stalled export stopped holding its slot (release moved before the write?) or the stall never formed; body: %.200s",
				probes, resp.StatusCode, body)
		}
		if resp.Header.Get("Retry-After") == "" {
			t.Errorf("429 without Retry-After")
		}
		probes++
		time.Sleep(100 * time.Millisecond)
	}
	if probes < 3 {
		t.Errorf("only %d occupancy probes ran in the window", probes)
	}

	// Expiry: both stalled writes must die at the deadline and their
	// handlers must return (the deferred release is what hands the slots
	// back). Pre-fix these time out — the write is unbounded. The floor
	// assertion catches the inverse mutation: a write that dies near-
	// instantly is failing for the wrong reason, not at the deadline.
	waitedFrom := time.Now()
	for i := 1; i <= 2; i++ {
		select {
		case <-dones:
		case <-time.After(8 * time.Second):
			t.Errorf("stalled export %d: handler still running 8s into a %v write deadline — w.Write is unbounded (the #229 defect)", i, exportWriteDeadline)
		}
	}
	if elapsed := time.Since(waitedFrom); elapsed < 500*time.Millisecond {
		t.Errorf("stalled handlers returned %v after the probe window — died far faster than the %v deadline allows", elapsed.Round(time.Millisecond), exportWriteDeadline)
	}

	// Recovery, WHILE the stalled connections are still open: the third
	// export must get through — that is the slot actually being released.
	// Pre-fix this is the DoS made visible: a 429 forever.
	resp, err := probe.Get(ts.URL + path)
	if err != nil {
		t.Fatalf("third export: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("third export body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("third export = %d, want 200 — the stalled exports never gave their slots back (#229 DoS)", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("third export Content-Type = %q, want text/csv", ct)
	}
	if got := resp.Header.Get("X-Total-Count"); got != strconv.Itoa(rows) {
		t.Errorf("third export X-Total-Count = %q, want %d", got, rows)
	}
	// encoding/csv terminates rows with "\n" unless UseCRLF is set — match
	// the column list only, not a line ending this handler does not emit.
	wantHeader := strings.Join(csvHeader, ",")
	if !strings.HasPrefix(string(body), wantHeader) {
		t.Errorf("third export body does not start with the CSV header: %.120q", body)
	}

	// Census: nothing left holding a slot.
	if n := len(exportSlots); n != 0 {
		t.Errorf("exportSlots holds %d entries after everything settled, want 0", n)
	}
}
