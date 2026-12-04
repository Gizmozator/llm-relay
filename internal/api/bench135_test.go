// Benchmark error mapping (#135): a model whose backend row was deleted
// since discovery must answer 404 "backend not found" (the AdminRedetectModel
// mapping), not a retryable-looking 500. The orphan state is normally
// unconstructible (DeleteBackend refuses while models exist, FKs are on), so
// the fixture forces it on a single pinned connection with FKs briefly off —
// exactly the stale-row shape the mapping defends against.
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
