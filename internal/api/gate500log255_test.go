// #255 message-hygiene cluster, C.193: writeGateError's default arm turned
// every unmapped accept failure into a bare 500 with NO log line — the
// operator sees a failed price acceptance and the log holds zero trace,
// unlike every sibling branch of the same handler (the read-back logs, the
// notice-create logs). Trigger without touching auth or closing the DB:
// drop the models table under a migrated env, so AcceptFedModelPrice's
// proposal read fails with "no such table" — neither ErrNotFound nor
// ErrInvalid, so it rides the default arm. RED pre-fix: the 500 still
// lands, the captured log stays EMPTY. Post-fix the log names the door,
// the model id and the cause.
package api_test

import (
	"io"
	"log"
	"net/http"
	"strings"
	"testing"
)

func TestAcceptUnmappedFailureIsLogged(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if _, err := e.db.Exec(`DROP TABLE models`); err != nil {
		t.Fatal(err)
	}
	old := log.Writer()
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	resp := e.do(t, "POST", "/api/admin/models/42/price/accept", `{}`, tok)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("unmapped accept failure: status %d, want 500", resp.StatusCode)
	}
	got := buf.String()
	if !strings.Contains(got, "price-gate accept") || !strings.Contains(got, "no such table") ||
		!strings.Contains(got, "model 42") {
		t.Errorf("unmapped accept failure left no usable log trace (log = %q) — operators need the door, the model id and the cause (#255)", got)
	}
}
