// #187, handler side: a federation stats request whose reader went away
// must stop, and must not be answered as if something failed.
//
// AdminFedPerf is the one handler of this family that talks to the operator
// (it logs a failed reconstruction), so it is the one call site that has to
// tell context.Canceled from a real error: a navigated-away page is not a
// server failure, and a log line per departure buries the failures that
// need reading. The store-side reads return the cancellation like any other
// error (store/fedstats187_internal_test.go pins that); this pins what the
// handler does with it.
package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// setHubRole puts the test server into hub role through its own endpoint —
// the role gate runs before any read, so without it every case below would
// answer role-only and prove nothing.
func setHubRole(t *testing.T, e *testEnv, tok string) {
	t.Helper()
	resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	}
	resp.Body.Close()
}

func TestFedPerfCancelledRequestIsNotAnswered(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	setHubRole(t, e, tok)

	// Control: the same call on a live ctx answers 200 with a payload, so
	// the empty result below is about the cancellation and nothing else.
	live := httptest.NewRecorder()
	liveReq := httptest.NewRequest("GET", "/api/admin/federation/perf?days=1", nil)
	e.api.AdminFedPerf(live, liveReq, nil)
	if live.Code != http.StatusOK || live.Body.Len() == 0 {
		t.Fatalf("live perf = %d %q, want 200 with a payload", live.Code, live.Body.String())
	}

	// The reader hangs up before the first query runs. A recorder nobody writes
	// to reads 200 with an empty body, so the assertion is about the body: no
	// answer reached a client that is not there.
	gone := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	goneReq := httptest.NewRequest("GET", "/api/admin/federation/perf?days=1", nil).WithContext(ctx)
	e.api.AdminFedPerf(gone, goneReq, nil)
	if gone.Body.Len() != 0 {
		t.Errorf("a cancelled perf request was answered with %q: the client is gone, and a "+
			"500 body here is a real error's shape — a cancellation must not be reported as one "+
			"(#187)", gone.Body.String())
	}
}
