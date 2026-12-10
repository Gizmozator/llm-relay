// Fail-first regression pins for #295: readBodyBounded's deadline-armed
// branch DOCUMENTED a limit+1 sentinel bound ("reads at most limit+1 bytes"
// at :141; "the limit+1 shape keeps the caller's oversize check intact" at
// :182-183) but did not ENFORCE it — the loop read full 32 KiB chunks while
// len(body) <= int(limit), so once the body reached exactly limit one more
// full-chunk read fired and the returned slice could overshoot the
// documented bound by up to len(buf)-1 bytes. Both current call sites
// (handle's maxBody read, MCP's 1 MiB read) compare len(body) > cap
// explicitly, so wire behaviour never moved — the false part was the
// CONTRACT: a future caller trusting the advertised sentinel shape (e.g.
// len(body) == limit+1 as the oversize signal) would mis-classify. The fix
// caps each chunk read at int(limit)+1-len(body), making the armed branch
// honour the exact limit+1 bound the two io.LimitReader branches already
// delivered.
//
// Harness fidelity (the INVERSE of the #275 lesson, disclosed): a real
// listener cannot hand us the SERVER-side Read chunk sizes, so these pins
// call readBodyBounded directly against a synthetic request whose Body
// delivers fixed-size chunks deterministically, plus a ResponseWriter that
// implements SetReadDeadline — http.ResponseController's SetReadDeadline
// type-switches on interface{ SetReadDeadline(time.Time) error } along the
// Unwrap chain (net/http/responsecontroller.go), so the ARMED branch runs
// with no sockets, no sleeps, no timing dependence and no goroutines
// (race-clean by construction). The fail-open guard arm uses a plain
// recorder, which genuinely cannot carry deadlines — armErr fires and the
// LimitReader branch runs, exactly as on an HTTP/2 conn.
package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const (
	b295Limit    = 1000      // injected cap under test
	b295Chunk    = 1000      // deterministic delivery size per Read
	b295Oversize = 2500      // payload size for the oversize arms (> limit)
	b295Fits     = 500       // payload size for the fits arm (< limit)
	b295IdleArm  = time.Hour // huge idle bound: no deadline can fire mid-test
)

// b295Payload returns deterministic pseudo-random bytes — a content check
// compares the whole slice, so a repeated-byte filler could pass a corrupted
// prefix by accident and this one cannot.
func b295Payload(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte((i*37 + 11) % 251)
	}
	return p
}

// b295ChunkReader delivers a payload in fixed-size chunks, honouring the
// caller's buffer width (io.Reader contract) but never exceeding b295Chunk:
// pre-fix every read asks for the full 32 KiB buffer so n is always the
// chunk size; post-fix the capped tail read (room < chunk) is what proves
// the cap took effect. productives counts reads that returned n > 0 — the
// re-arm accounting denominator.
type b295ChunkReader struct {
	payload     []byte
	sent        int
	chunk       int
	productives int
}

func (cr *b295ChunkReader) Read(b []byte) (int, error) {
	if cr.sent >= len(cr.payload) {
		return 0, io.EOF
	}
	n := min(len(b), cr.chunk, len(cr.payload)-cr.sent)
	copy(b[:n], cr.payload[cr.sent:cr.sent+n])
	cr.sent += n
	if n > 0 {
		cr.productives++
	}
	return n, nil
}

func (cr *b295ChunkReader) Close() error { return nil }

// b295ArmedWriter carries conn-style deadlines: every SetReadDeadline call
// is recorded, nonzero deadline = initial arm or per-chunk re-arm, zero = the
// deferred success-path clear. The armed branch runs against it with no
// real conn anywhere.
type b295ArmedWriter struct {
	httptest.ResponseRecorder
	arms   int
	clears int
}

func (w *b295ArmedWriter) SetReadDeadline(t time.Time) error {
	if t.IsZero() {
		w.clears++
	} else {
		w.arms++
	}
	return nil
}

// b295BoundedRead drives one readBodyBounded call and returns the outcome
// with the arming ledger attached.
func b295BoundedRead(t *testing.T, h *Handler, w *b295ArmedWriter, payload []byte, limit int64) ([]byte, *b295ChunkReader) {
	t.Helper()
	cr := &b295ChunkReader{payload: payload, chunk: b295Chunk}
	req, err := http.NewRequest(http.MethodPost, "/v1/chat/completions", cr)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	body, rerr := h.readBodyBounded(w, req, limit)
	if rerr != nil {
		t.Fatalf("bounded read failed: %v", rerr)
	}
	return body, cr
}

// TestReadBodyBoundedArmedPathHonorsLimitPlusOneSentinel is the named RED
// leg: an oversized body on the BodyIdle-armed path must come back at MOST
// limit+1 bytes, with the sentinel EXACTLY limit+1 and the prefix intact.
// Pre-fix the loop's second full-chunk read lands len(body) at 2*chunk =
// 2000 against a bound of 1001 — 999 bytes of slack past the documented
// contract. Post-fix the tail read is capped to room = 1 byte and the
// sentinel is exact. The arming ledger (initial arm + one re-arm per
// productive chunk + exactly one success-path clear) proves the fix leaves
// the #275 deadline semantics untouched.
func TestReadBodyBoundedArmedPathHonorsLimitPlusOneSentinel(t *testing.T) {
	h := &Handler{BodyIdle: b295IdleArm}
	payload := b295Payload(b295Oversize)
	w := &b295ArmedWriter{ResponseRecorder: *httptest.NewRecorder()}
	body, cr := b295BoundedRead(t, h, w, payload, b295Limit)

	if len(body) > b295Limit+1 {
		t.Fatalf("armed path overshot the documented limit+1 sentinel: len(body) = %d, bound = %d (limit %d + 1) — %d bytes of slack ride past the contract the helper's own doc promises (#295)",
			len(body), b295Limit+1, b295Limit, len(body)-(b295Limit+1))
	}
	if len(body) != b295Limit+1 {
		t.Fatalf("oversized body must surface the EXACT limit+1 sentinel: len(body) = %d, want %d — the sentinel shape is what keeps the callers' oversize check honest (#295)",
			len(body), b295Limit+1)
	}
	if !bytes.Equal(body, payload[:b295Limit+1]) {
		t.Fatal("sentinel prefix corrupted: body != payload[:limit+1] (#295)")
	}
	if w.arms != 1+cr.productives {
		t.Fatalf("idle-deadline arming broken: arms = %d, want 1 initial + %d per-chunk re-arms — the #295 bound fix must not touch re-arm semantics (#275)",
			w.arms, cr.productives)
	}
	if w.clears != 1 {
		t.Fatalf("success-path deadline clears = %d, want exactly 1 (#295)", w.clears)
	}
}

// TestReadBodyBoundedUnboundedBranchKeepsExactBound guards the branch the
// fix does NOT touch: BodyIdle <= 0 takes the plain io.LimitReader(r.Body,
// limit+1) path, whose bound has always been exact. Passes PRE-FIX BY
// DESIGN — its teeth are against a future edit routing this branch through
// the chunk loop (or loosening the LimitReader cap).
func TestReadBodyBoundedUnboundedBranchKeepsExactBound(t *testing.T) {
	h := &Handler{} // BodyIdle zero → unbounded LimitReader branch
	payload := b295Payload(b295Oversize)
	w := &b295ArmedWriter{ResponseRecorder: *httptest.NewRecorder()}
	body, _ := b295BoundedRead(t, h, w, payload, b295Limit)

	if len(body) != b295Limit+1 {
		t.Fatalf("unbounded branch lost its exact LimitReader bound: len(body) = %d, want exactly %d (#295 regression guard)",
			len(body), b295Limit+1)
	}
	if !bytes.Equal(body, payload[:b295Limit+1]) {
		t.Fatal("unbounded branch prefix corrupted (#295 regression guard)")
	}
	if w.arms != 0 || w.clears != 0 {
		t.Fatalf("unbounded branch touched the deadline machinery: arms = %d, clears = %d, want 0/0 (#295 regression guard)",
			w.arms, w.clears)
	}
}

// TestReadBodyBoundedFailOpenBranchKeepsExactBound guards the second
// untouched branch: a ResponseWriter that cannot carry deadlines (an HTTP/2
// conn rejects SetReadDeadline) fails OPEN to the LimitReader path with the
// same exact bound. A plain recorder is used deliberately — it genuinely
// does not implement the deadline method, so armErr fires deterministically
// and the fail-open branch runs. Passes PRE-FIX BY DESIGN (regression
// guard, same class as the sibling above).
func TestReadBodyBoundedFailOpenBranchKeepsExactBound(t *testing.T) {
	h := &Handler{BodyIdle: b295IdleArm}
	payload := b295Payload(b295Oversize)
	w := httptest.NewRecorder() // no SetReadDeadline → arm fails open
	cr := &b295ChunkReader{payload: payload, chunk: b295Chunk}
	req, err := http.NewRequest(http.MethodPost, "/v1/chat/completions", cr)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	body, rerr := h.readBodyBounded(w, req, b295Limit)
	if rerr != nil {
		t.Fatalf("fail-open bounded read failed: %v", rerr)
	}
	if len(body) != b295Limit+1 {
		t.Fatalf("fail-open branch lost its exact LimitReader bound: len(body) = %d, want exactly %d (#295 regression guard)",
			len(body), b295Limit+1)
	}
	if !bytes.Equal(body, payload[:b295Limit+1]) {
		t.Fatal("fail-open branch prefix corrupted (#295 regression guard)")
	}
}

// TestReadBodyBoundedFitsBodyUntouchedUnderArmedPath is the healthy-client
// fence: a body UNDER the cap comes back complete and byte-identical on the
// armed path — the tightening must never truncate a fitting upload. Passes
// PRE-FIX BY DESIGN (the pre-fix loop also stops at EOF for fitting bodies);
// its teeth are against over-tightening mutants (a cap that fires early, or
// a loop exit that drops the tail chunk).
func TestReadBodyBoundedFitsBodyUntouchedUnderArmedPath(t *testing.T) {
	h := &Handler{BodyIdle: b295IdleArm}
	payload := b295Payload(b295Fits)
	w := &b295ArmedWriter{ResponseRecorder: *httptest.NewRecorder()}
	body, cr := b295BoundedRead(t, h, w, payload, b295Limit)

	if len(body) != b295Fits {
		t.Fatalf("fitting body truncated: len(body) = %d, want %d — a body under the cap must pass through whole (#295)",
			len(body), b295Fits)
	}
	if !bytes.Equal(body, payload) {
		t.Fatal("fitting body corrupted: body != payload (#295)")
	}
	if w.arms != 1+cr.productives {
		t.Fatalf("idle-deadline arming broken on the fits path: arms = %d, want 1 initial + %d per-chunk re-arms (#295)",
			w.arms, cr.productives)
	}
	if w.clears != 1 {
		t.Fatalf("success-path deadline clears = %d, want exactly 1 (#295)", w.clears)
	}
}
