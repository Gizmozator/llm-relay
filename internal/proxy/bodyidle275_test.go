// Fail-first regression pins for #275: the pre-routing request-body read
// (handle()'s io.ReadAll before routing, and MCP's twin) carried NO
// deadline of any kind — no server-level ReadTimeout (SSE doctrine), and
// maxBody caps SIZE not TIME — so a client that sent headers and then
// stalled mid-body pinned its handler goroutine and connection
// indefinitely.
//
// Harness fidelity (#229 lesson): a ResponseRecorder cannot carry conn
// deadlines, so every arm here drives a REAL listener (httptest.Server)
// over RAW TCP where the shape demands it.
//
// Timing discipline: every wall-clock number is either the injected bound
// itself or a FAILURE bound many multiples of it. The assertions are
// structural — a terminal event observed on the stalled conn, the
// CLASSIFICATION of that terminal, a follow-up request served — never
// performance margins. The one sleep outside a failure bound
// (TestRelayConnReusableAfterIdleBoundExpiry) is the pin's MECHANISM: a
// stale deadline must be given time to expire.
//
// Bleed discipline (#274 standard): every raw conn is registered for
// cleanup-close AT DIAL TIME, so closing the CLIENT side unblocks the
// server-side stalled read even PRE-FIX — a red run cannot pin a handler
// into the sibling tests, and harness teardown (server.Close) always
// returns. Conns are dialed after the harness, so LIFO cleanup runs the
// conn closes BEFORE server.Close. No shared mutable state, no
// t.Parallel: each test boots its own harness + upstream.
package proxy_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// Injected bounds under test — each arm sets h.ph.BodyIdle itself.
	bi275StallIdle = 200 * time.Millisecond
	// bi275ReleaseBound is the FAILURE bound for observing a release: the
	// server-side deadline fires at bi275StallIdle, the 400 write + close
	// follow immediately, and 20x that bound absorbs local scheduling with
	// room to spare. Exceeding it means the handler is still pinned (the
	// defect) — pre-fix that is exactly what happens, forever.
	bi275ReleaseBound = 20 * bi275StallIdle // 4 s

	bi275SlowIdle  = 300 * time.Millisecond
	bi275SlowGap   = 20 * time.Millisecond // pacing gap: 15x below the bound
	bi275SlowChunk = 512
	bi275SlowBound = 60 * time.Second // pure failure bound; completion is the assertion

	bi275KeepIdle = 100 * time.Millisecond
	bi275KeepWait = 5 * bi275KeepIdle // deliberate expiry window — the MECHANISM of the pin
	bi275ReqBound = 10 * time.Second  // failure bound on any single request/response read
)

const bi275ChatBody = `{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`

// bi275EchoUpstream answers any request with a canned non-stream completion.
func bi275EchoUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c275","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	})
}

// bi275Dial opens a raw conn to the relay listener and disarms it on
// cleanup (see the file header's bleed analysis).
func bi275Dial(t *testing.T, srv *httptest.Server) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), bi275ReqBound)
	if err != nil {
		t.Fatalf("dial relay listener: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// bi275WriteHead writes request headers declaring far more body than is
// ever sent — the stall shape: headers complete, body trickles to a halt.
func bi275WriteHead(t *testing.T, c net.Conn, path, key string, declared int, partial string) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "POST %s HTTP/1.1\r\nHost: relay.test\r\nAuthorization: Bearer %s\r\n", path, key)
	b.WriteString("Content-Type: application/json\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", declared, partial)
	c.SetWriteDeadline(time.Now().Add(bi275ReqBound))
	if _, err := c.Write([]byte(b.String())); err != nil {
		t.Fatalf("write stalled head to %s: %v", path, err)
	}
}

// bi275Outcome classifies whatever a stalled conn eventually delivers.
type bi275Outcome struct {
	status int    // parsed HTTP status, 0 when the terminal was IO-only
	body   string // response body when a full response arrived
	err    error  // IO error when the terminal was a bare close/reset
	pinned bool   // true = OUR failure bound fired first: server sent NOTHING
	raw    string // status line as seen, for the evidence log
}

// bi275AwaitTerminal waits for the server's terminal event on a stalled
// conn. A client-side deadline firing is classified pinned (the defect),
// never as a release: FIN surfaces as io.EOF and RST as a reset error,
// both immediate — neither is a timeout.
func bi275AwaitTerminal(c net.Conn, bound time.Duration) bi275Outcome {
	c.SetReadDeadline(time.Now().Add(bound))
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return bi275Outcome{pinned: true}
		}
		return bi275Outcome{err: err, raw: strings.TrimRight(line, "\r\n")}
	}
	o := bi275Outcome{raw: strings.TrimRight(line, "\r\n")}
	if fields := strings.SplitN(o.raw, " ", 3); len(fields) >= 2 {
		o.status, _ = strconv.Atoi(fields[1])
	}
	cl := 0
	for {
		hl, herr := br.ReadString('\n')
		if herr != nil {
			break
		}
		hl = strings.TrimRight(hl, "\r\n")
		if hl == "" {
			break
		}
		if v, ok := strings.CutPrefix(strings.ToLower(hl), "content-length:"); ok {
			cl, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if cl > 0 {
		buf := make([]byte, cl)
		if _, berr := io.ReadFull(br, buf); berr == nil {
			o.body = string(buf)
		}
	}
	return o
}

// bi275LivePost proves the freed slot serves the next request. Passes
// PRE-FIX BY DESIGN (a pinned handler does not wedge the whole server);
// its job is proving post-fix health — named as such in the report.
func bi275LivePost(t *testing.T, h *harness) {
	t.Helper()
	client := &http.Client{Timeout: bi275ReqBound}
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions",
		strings.NewReader(bi275ChatBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("post-release liveness request failed: %v — the aborted slot did not free the server", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-release liveness status = %d, want 200", resp.StatusCode)
	}
}

// bi275StallArm drives the stall shape against path: headers + a partial
// body, then silence. The handler MUST release within the injected bound
// and the stalled client MUST see a terminal event that is never a success.
func bi275StallArm(t *testing.T, h *harness, path string) {
	t.Helper()
	h.ph.BodyIdle = bi275StallIdle
	c := bi275Dial(t, h.server)
	bi275WriteHead(t, c, path, h.key, 8192,
		`{"model":"pub-model","messages":[{"role":"user","content":"`)
	start := time.Now()
	out := bi275AwaitTerminal(c, bi275ReleaseBound)
	release := time.Since(start)
	t.Logf("stall terminal on %s after %v: status=%d pinned=%v err=%v raw=%q body=%.160q",
		path, release, out.status, out.pinned, out.err, out.raw, out.body)
	if out.pinned {
		t.Fatalf("handler still pinned %v after the %v idle bound: the server sent NOTHING on the stalled conn — the pre-routing body read is unbounded (#275)",
			bi275ReleaseBound, bi275StallIdle)
	}
	if out.status != 0 && out.status != http.StatusBadRequest {
		t.Fatalf("stalled body answered with status %d — the abort must be the existing 400 body-read envelope, never a success class", out.status)
	}
	if out.status == http.StatusBadRequest && out.body != "" &&
		!strings.Contains(out.body, "could not read request body") {
		t.Fatalf("abort envelope changed: %q — neighbors answer body-read failures with this exact shape", out.body)
	}
	bi275LivePost(t, h)
}

// TestStalledChatBodyReadAbortsAndFreesTheSlot is the stall arm on the
// proxy's main pre-routing read (handle()). Pre-fix it dies on the release
// bound: the pinned handler never answers and never releases.
func TestStalledChatBodyReadAbortsAndFreesTheSlot(t *testing.T) {
	h := newHarness(t, bi275EchoUpstream())
	bi275StallArm(t, h, "/v1/chat/completions")
}

// TestStalledMCPBodyReadAbortsAndFreesTheSlot is the stall arm on MCP's
// twin read — the same unbounded shape on a second route (ticket: "Include
// MCP's read or list it as an explicit sibling under the same law" — this
// pin bundles it).
func TestStalledMCPBodyReadAbortsAndFreesTheSlot(t *testing.T) {
	h := newHarness(t, bi275EchoUpstream())
	bi275StallArm(t, h, "/mcp")
}

// bi275Pacer serves a payload in small chunks with a fixed gap — the
// honest slow-but-steady uploader: total duration spans many idle bounds,
// every inter-chunk gap is a small fraction of one.
type bi275Pacer struct {
	payload []byte
	sent    int
	gap     time.Duration
}

func (p *bi275Pacer) Read(b []byte) (int, error) {
	if p.sent >= len(p.payload) {
		return 0, io.EOF
	}
	time.Sleep(p.gap) // pacing IS the mechanism: slow-but-steady, gap 15x below the bound
	n := min(len(b), bi275SlowChunk, len(p.payload)-p.sent)
	copy(b[:n], p.payload[p.sent:p.sent+n])
	p.sent += n
	return n, nil
}

// TestSlowSteadyBodyUploadSurvivesTheIdleBound is the wire-behavior fence:
// a slow-but-steady maxBody-class upload completes IN FULL even though its
// total duration spans several idle bounds — the deadline resets per
// received chunk, it is not an absolute budget. Passes PRE-FIX BY DESIGN
// (healthy clients must see zero change); its teeth are against an
// absolute-total-budget implementation, which would cut it mid-upload.
func TestSlowSteadyBodyUploadSurvivesTheIdleBound(t *testing.T) {
	h := newHarness(t, bi275EchoUpstream())
	h.ph.BodyIdle = bi275SlowIdle
	payload := []byte(`{"model":"pub-model","messages":[{"role":"user","content":"` +
		strings.Repeat("x", 40*1024) + `"}]}`)
	client := &http.Client{Timeout: bi275SlowBound}
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions",
		&bi275Pacer{payload: payload, gap: bi275SlowGap})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("slow-but-steady upload failed after %v (%d bytes at <=%d B/chunk every %v, bound %v): %v — an honest upload must survive any TOTAL duration as long as bytes keep arriving",
			elapsed, len(payload), bi275SlowChunk, bi275SlowGap, bi275SlowIdle, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("slow-but-steady upload status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"content":"ok"`) {
		t.Fatalf("slow-but-steady upload echo lost: %.120q", body)
	}
	if elapsed < bi275SlowIdle {
		t.Fatalf("upload completed in %v — shorter than the %v idle bound: the pacing collapsed and this arm proved nothing",
			elapsed, bi275SlowIdle)
	}
	t.Logf("slow-but-steady upload: %d bytes in %v across the %v bound — survived", len(payload), elapsed, bi275SlowIdle)
}

// bi275WriteFull writes one complete request (exact Content-Length) on a
// raw conn.
func bi275WriteFull(t *testing.T, c net.Conn, key, body string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("POST /v1/chat/completions HTTP/1.1\r\nHost: relay.test\r\n")
	b.WriteString("Authorization: Bearer " + key + "\r\nContent-Type: application/json\r\n")
	b.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n")
	b.WriteString(body)
	c.SetWriteDeadline(time.Now().Add(bi275ReqBound))
	if _, err := c.Write([]byte(b.String())); err != nil {
		t.Fatalf("write request: %v", err)
	}
}

// bi275ReadResponse reads one complete HTTP response off a raw conn. Any
// IO error or timeout fails loudly: a healthy keep-alive conn must serve.
func bi275ReadResponse(t *testing.T, br *bufio.Reader, what string) (int, string) {
	t.Helper()
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("%s: reading response: %v", what, err)
	}
	fields := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
	status, _ := strconv.Atoi(fields[1])
	cl := 0
	for {
		hl, herr := br.ReadString('\n')
		if herr != nil {
			break
		}
		hl = strings.TrimRight(hl, "\r\n")
		if hl == "" {
			break
		}
		if v, ok := strings.CutPrefix(strings.ToLower(hl), "content-length:"); ok {
			cl, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	body := ""
	if cl > 0 {
		buf := make([]byte, cl)
		if _, berr := io.ReadFull(br, buf); berr != nil {
			t.Fatalf("%s: reading %d-byte body: %v", what, cl, berr)
		}
		body = string(buf)
	}
	return status, body
}

// TestRelayConnReusableAfterIdleBoundExpiry guards the success-path
// invariant: a completed bounded read leaves the conn reusable, even after
// the injected bound would have expired. Mechanism disclosure: the single
// sleep here (5x the injected bound) IS the test — any stale deadline must
// be given time to expire; it is not a performance bet. Honest ledger
// note (mutant M4, disclosed SURVIVOR): removing the deferred clear does
// NOT kill this pin under the shipped stdlib + server config — net/http
// overwrites the conn's read deadline at every request boundary, and a
// fully-consumed body makes the post-handler drain bookkeeping-only, so
// a leaked deadline has no reachable read to fire against. The pin
// therefore arms the invariant (keep-alive health after expiry) rather
// than a specific stdlib behavior, and passes PRE-FIX BY DESIGN.
func TestRelayConnReusableAfterIdleBoundExpiry(t *testing.T) {
	h := newHarness(t, bi275EchoUpstream())
	h.ph.BodyIdle = bi275KeepIdle
	c := bi275Dial(t, h.server)
	br := bufio.NewReader(c)

	bi275WriteFull(t, c, h.key, bi275ChatBody)
	c.SetReadDeadline(time.Now().Add(bi275ReqBound))
	st1, body1 := bi275ReadResponse(t, br, "request 1")
	if st1 != http.StatusOK {
		t.Fatalf("request 1 status = %d, want 200 (body %.80q)", st1, body1)
	}

	time.Sleep(bi275KeepWait) // the expiry window: past any leaked deadline

	bi275WriteFull(t, c, h.key, bi275ChatBody)
	c.SetReadDeadline(time.Now().Add(bi275ReqBound))
	st2, body2 := bi275ReadResponse(t, br, "request 2 (same conn, after idle expiry)")
	if st2 != http.StatusOK {
		t.Fatalf("request 2 on the same conn after idle expiry: status = %d — a leaked read deadline (armed but never cleared) killed the keep-alive conn; healthy clients must see ZERO change (body %.80q)", st2, body2)
	}
	if body2 != "" && !strings.Contains(body2, `"content":"ok"`) {
		t.Fatalf("request 2 echo lost: %.120q", body2)
	}
}
