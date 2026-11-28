// Internal tests (package api) for the export's mid-stream failure path
// (ticket #27, ocr round finding): the mux-driven tests cannot inject a
// write failure, so these call the handler directly with a ResponseWriter
// that starts failing after the headers went out — the state a client that
// dies mid-download produces — and pin the honest "# incomplete:" note.
package api

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// failWriter records everything written but reports a write error once the
// body passes failAfter bytes. The csv.Writer buffers, so with a small
// failAfter the single flush write at the end is what fails — exactly the
// "status 200 already sent, then the socket died" case.
type failWriter struct {
	body      bytes.Buffer
	header    http.Header
	failAfter int
	written   int
}

func (f *failWriter) Header() http.Header { return f.header }
func (f *failWriter) WriteHeader(int)     {}
func (f *failWriter) Write(p []byte) (int, error) {
	f.written += len(p)
	f.body.Write(p)
	if f.written > f.failAfter {
		return len(p), errors.New("connection reset by peer")
	}
	return len(p), nil
}

func TestUsageRequestsExportIncompleteNote(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/export.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	for _, ts := range []string{"2026-11-20T10:00:00Z", "2026-11-21T10:00:00Z", "2026-11-22T10:00:00Z"} {
		if err := store.InsertUsage(d, &store.UsageEvent{TS: ts, UserID: u.ID, KeyID: 1,
			Endpoint: "chat", ModelRequ: "m1", Prompt: 1, Status: 200}); err != nil {
			t.Fatal(err)
		}
	}

	s := &Server{DB: d}
	req := httptest.NewRequest("GET", "/api/usage/requests/export?from=2026-11-01&to=2026-12-31", nil)
	w := &failWriter{header: http.Header{}, failAfter: 10}
	s.UsageRequestsExport(w, req, &auth.Claims{UserID: u.ID, Role: "user"})

	lines := strings.Split(strings.TrimRight(w.body.String(), "\n"), "\n")
	last := lines[len(lines)-1]
	// The note is a comment line (never a data row), names how many rows
	// made it out, and carries the cause.
	if !strings.HasPrefix(last, "# incomplete: export stopped after 3 rows") {
		t.Errorf("last line = %q, want the incomplete note naming the 3 streamed rows", last)
	}
	if !strings.Contains(last, "connection reset by peer") {
		t.Errorf("note does not carry the cause: %q", last)
	}
}

// scan2 #17: each export builds up to ~40 MB in memory and the personal
// route is plain Auth — without a concurrency bound one user in a loop
// could stack unbounded builds until the box swapped. The semaphore must
// answer honestly with 429 + Retry-After when both slots are busy, and
// release its slot on return.
func TestUsageRequestsExportConcurrencyCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/export-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: d}
	req := httptest.NewRequest("GET", "/api/usage/requests/export?from=2026-11-01&to=2026-12-31", nil)
	claims := &auth.Claims{UserID: u.ID, Role: "user"}

	// Occupy both slots: the next export is refused, not queued.
	exportSlots <- struct{}{}
	exportSlots <- struct{}{}
	w := httptest.NewRecorder()
	s.UsageRequestsExport(w, req, claims)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("export with both slots busy = %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}

	// One slot frees: the next export goes through and releases its own
	// slot on return (a leak would leave the store full again).
	<-exportSlots
	w2 := httptest.NewRecorder()
	s.UsageRequestsExport(w2, req, claims)
	if w2.Code != http.StatusOK {
		t.Fatalf("export with a free slot = %d, want 200", w2.Code)
	}
	select {
	case exportSlots <- struct{}{}:
		<-exportSlots // restore: the store is shared across tests
	default:
		t.Error("handler leaked its export slot")
	}
}
