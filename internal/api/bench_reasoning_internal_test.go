// Internal test: benchmarking reasoning models. gufo-style engines stream
// thinking as delta.reasoning_content deltas before any delta.content — and
// a small max_tokens budget can be spent entirely on thinking, so a healthy
// decode can stream zero content deltas. The bench parser timed only content
// deltas and answered 502 "upstream returned no usage or too few streamed
// tokens" on exactly those engines (usage present, completion_tokens > 0,
// firstTok never set).
//
// The same parser must also survive content/reasoning_content arriving as
// content-part arrays (#54 shape on the forwarding path): a string-typed
// field fails the whole frame unmarshal, and a frame carrying both a delta
// and the trailing usage would lose the usage with it.
package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// newHTTPBenchDB makes a migrated db holding one plain HTTP backend with one
// model — the benchmark's dialable-backend path (newBenchDB in the remote
// test covers the remote:// path).
func newHTTPBenchDB(t *testing.T, baseURL string) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/bench.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	b, err := store.CreateBackend(d, "http_backend", baseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b.ID, "reasoner", "Reasoner"); err != nil {
		t.Fatal(err)
	}
	return d
}

// serveSSE answers every request with the given SSE body.
func serveSSE(t *testing.T, sse string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runBenchmark(t *testing.T, d *sql.DB) *httptest.ResponseRecorder {
	t.Helper()
	s := &Server{DB: d}
	rec := httptest.NewRecorder()
	s.AdminBenchmarkModel(rec, benchReq(t, d), &auth.Claims{UserID: 1, Role: "admin"})
	return rec
}

// The reported failure: a thinking model whose whole completion streams as
// reasoning_content (zero content deltas) must benchmark, not 502.
func TestBenchmarkReasoningOnlyStream(t *testing.T) {
	var b strings.Builder
	b.WriteString("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n")
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&b, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think%d \",\"role\":\"assistant\"}}]}\n\n", i)
		time.Sleep(time.Millisecond)
	}
	b.WriteString("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":63,\"completion_tokens\":500,\"completion_tokens_details\":{\"reasoning_tokens\":500}}}\n\n")
	b.WriteString("data: [DONE]\n\n")

	d := newHTTPBenchDB(t, serveSSE(t, b.String()).URL)
	rec := runBenchmark(t, d)
	if rec.Code != http.StatusOK {
		t.Fatalf("benchmark = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		BenchTokPerS float64 `json:"bench_tok_per_s"`
		Completion   int64   `json:"completion_tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Completion != 500 {
		t.Errorf("completion_tokens = %d, want 500", out.Completion)
	}
	if out.BenchTokPerS <= 0 {
		t.Errorf("bench_tok_per_s = %v, want > 0", out.BenchTokPerS)
	}
}

// #54 shape: content/reasoning_content as content-part arrays, with the
// trailing usage sharing the last content frame. The string-typed parser
// failed both frames' unmarshal — no timing AND no usage → 502.
func TestBenchmarkArrayDeltasKeepUsage(t *testing.T) {
	var b strings.Builder
	b.WriteString("data: {\"choices\":[{\"delta\":{\"reasoning_content\":[{\"type\":\"text\",\"text\":\"hm \"}]}}]}\n\n")
	time.Sleep(time.Millisecond) // distinct timestamps for the two timed deltas
	b.WriteString("data: {\"choices\":[{\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"hi \"}]}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":42}}\n\n")
	b.WriteString("data: [DONE]\n\n")

	d := newHTTPBenchDB(t, serveSSE(t, b.String()).URL)
	rec := runBenchmark(t, d)
	if rec.Code != http.StatusOK {
		t.Fatalf("benchmark = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		BenchTokPerS float64 `json:"bench_tok_per_s"`
		Completion   int64   `json:"completion_tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Completion != 42 {
		t.Errorf("completion_tokens = %d, want 42", out.Completion)
	}
	if out.BenchTokPerS <= 0 {
		t.Errorf("bench_tok_per_s = %v, want > 0", out.BenchTokPerS)
	}
}

// The fix widens what counts as a streamed token, not whether a token
// stream is required: usage claiming tokens but zero text deltas must
// still be refused.
func TestBenchmarkNoTextDeltasStill502(t *testing.T) {
	sse := "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":5}}\n\n" +
		"data: [DONE]\n\n"

	d := newHTTPBenchDB(t, serveSSE(t, sse).URL)
	rec := runBenchmark(t, d)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("benchmark = %d %s, want 502", rec.Code, rec.Body.String())
	}
}
