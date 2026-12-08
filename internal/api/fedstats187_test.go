// #187, handler side (2): the fairness handlers must hand their reads the
// REQUEST's ctx, not a detached one.
//
// A `context.Background()` threaded through for shape is the failure mode
// this guards: it compiles, it looks converted, and it cancels nothing. The
// store-side pin cannot see it (the store honours whatever ctx it is given),
// so the pin has to be at the seam: a cancelled request must NOT get a
// served payload back. With r.Context() the reads fail and the handler
// answers its error path; with a background ctx they succeed and the page
// is served to a reader that is already gone — which is exactly the pooled
// connection #187 is about.
package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminFedStatsCancelledRequestDoesNotServe(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	setHubRole(t, e, tok)

	cases := []struct {
		name string
		path string
		// silent marks the handler that must write NOTHING at all on a
		// cancellation: AdminFedPerf is the one handler of this family
		// that logs, so a departure must not arrive in the log as a
		// failure. AdminFedStats keeps the family's generic 500 — a body
		// the disconnected client never reads, same as usage.go's
		// converted handlers do.
		silent bool
		call   func(w *httptest.ResponseRecorder, r *http.Request)
	}{
		{"AdminFedStats", "/api/admin/federation/stats?days=1", false,
			func(w *httptest.ResponseRecorder, r *http.Request) { e.api.AdminFedStats(w, r, nil) }},
		{"AdminFedPerf", "/api/admin/federation/perf?days=1", true,
			func(w *httptest.ResponseRecorder, r *http.Request) { e.api.AdminFedPerf(w, r, nil) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Control: on a live ctx the same call serves its payload.
			live := httptest.NewRecorder()
			c.call(live, httptest.NewRequest("GET", c.path, nil))
			if live.Code != http.StatusOK || live.Body.Len() == 0 {
				t.Fatalf("%s on a live ctx = %d %q, want 200 with a payload", c.name, live.Code, live.Body.String())
			}

			// The reader is gone before the first aggregate runs.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			req := httptest.NewRequest("GET", c.path, nil).WithContext(ctx)
			gone := httptest.NewRecorder()
			c.call(gone, req)
			// A recorder left untouched reads 200 with an empty body, so
			// "was a payload served" is the body question, not the code.
			if gone.Code == http.StatusOK && gone.Body.Len() != 0 {
				t.Errorf("%s served a payload to a cancelled request: the reads are not running on "+
					"r.Context() — a detached ctx compiles, looks converted and cancels nothing (#187)", c.name)
			}
			if c.silent && gone.Body.Len() != 0 {
				t.Errorf("%s answered a cancelled request with %d %q: a departure is not a server "+
					"failure and this handler logs what it answers — nothing must be said (#187)",
					c.name, gone.Code, gone.Body.String())
			}
		})
	}
}
