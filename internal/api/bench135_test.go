// Benchmark error mapping (#135): a model whose backend row was deleted
// since discovery must answer 404, not a retryable-looking 500. Note on
// what this pins: store.ModelByID joins backends, so the orphan fixture
// already 404s at the FIRST lookup ("model not found") — the new
// BackendByID ErrNotFound branch covers only the microsecond TOCTOU
// between the two queries and is not unit-injectable. The fixture forces
// the orphan state (FKs briefly off on a pinned connection) and pins the
// end-to-end 404 answer for the stale-row shape.
package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

func TestBenchmarkDeletedBackendAnswers404(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	b, err := store.CreateBackend(e.db, "gone", "http://127.0.0.1:9/", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "up-id", "orphan-model")
	if err != nil {
		t.Fatal(err)
	}
	// Pin one connection so the PRAGMA applies to the delete below, drop
	// the backend under the FK rule, then restore it.
	e.db.SetMaxOpenConns(1)
	if _, err := e.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM backends WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	e.db.SetMaxOpenConns(4)

	resp := e.do(t, "POST", fmt.Sprintf("/api/admin/models/%d/benchmark", m.ID), "", tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("benchmark with a deleted backend = %d, want 404", resp.StatusCode)
	}
}
