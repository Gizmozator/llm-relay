// Ticket #74 tests: the tier-1 connect bucket is a per-source-IP budget that
// time alone refills. A successful auth used to Reset it, so one valid token
// (any logged-in user can mint their own fed- token) kept the whole address's
// credits full while an unlimited stream of failed token lookups ran beside it
// — a throttle bypass. Both gates share the bucket: /federation/v1/* (PeerAuth)
// and /remote/v1/connect (RemoteAuth).
package api_test

import (
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/ratelimit"
)

// connectBurst is the connect tier's burst in these tests: small enough to
// drain in a handful of requests, with a fast refill so recovery is observable
// without sleeping on the production 0.2/s.
const connectBurst = 4

func fastConnect() *ratelimit.Config {
	cfg := ratelimit.DefaultConfig()
	cfg.Connect = ratelimit.Rate{Rate: 20, Burst: connectBurst}
	return &cfg
}

// statusOf runs one request and closes the body, returning the status (plus
// the Retry-After header, which the 429s must always carry).
func statusOf(t *testing.T, e *testEnv, method, path, tok string) (int, string) {
	t.Helper()
	resp := e.do(t, method, path, "", tok)
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Retry-After")
}

// The bypass itself: a success spends a credit and hands nothing back.
func TestConnectBucketSuccessNoRefill(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.Limits = fastConnect() // before the first request: limiters init lazily
	alice, _ := ubUser(t, e, "alice")
	_, good := createPeer(t, e, alice, "spoke-a")
	const bad = "fed-00000000000000000000000000000000000000000000000000"

	// burst 4: three failed lookups (401 each) leave exactly one credit.
	for i := range connectBurst - 1 {
		if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusUnauthorized {
			t.Fatalf("bad token #%d = %d, want 401", i+1, code)
		}
	}
	// The good token spends the last credit: auth succeeds...
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusOK {
		t.Fatalf("good token = %d, want 200", code)
	}
	// ...and does NOT refill the address's bucket. Before #74 this attempt
	// rode the reset credits and answered 401 instead of 429 — that is the
	// bypass: one success per 5 s kept the failure stream free forever.
	if code, wait := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusTooManyRequests {
		t.Errorf("failed lookup right after a success = %d, want 429 (a success must not refill the shared IP bucket)", code)
	} else if wait == "" {
		t.Error("429 without Retry-After")
	}
	// An empty bucket gates the lookup, not the verdict: the good token is
	// refused too until time refills it.
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusTooManyRequests {
		t.Errorf("good token on an empty bucket = %d, want 429", code)
	}

	// Recovery is by time only: 100 ms at 20/s is ~2 credits — enough for
	// one honest auth, not for a flood.
	time.Sleep(100 * time.Millisecond)
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusOK {
		t.Fatalf("good token after the refill = %d, want 200", code)
	}
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusUnauthorized {
		t.Errorf("bad token after the refill = %d, want 401", code)
	}
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusTooManyRequests {
		t.Errorf("second bad token after the refill = %d, want 429", code)
	}
}

// The other half: a legit peer is never locked out. Honest reconnect traffic
// is one auth per channel (the WS is long-lived) and the dialer's backoff
// floor is 1 s, so a run of successes inside the burst all pass.
func TestConnectBucketLegitPeerWithinBudget(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.Limits = fastConnect()
	alice, _ := ubUser(t, e, "alice")
	_, good := createPeer(t, e, alice, "spoke-a")

	for i := range connectBurst {
		if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusOK {
			t.Fatalf("reconnect %d of %d = %d, want 200 (the burst must cover honest reconnects)",
				i+1, connectBurst, code)
		}
	}
	// Past the burst, in the same instant, the address is throttled — with
	// the wait spelled out, and it recovers on its own.
	if code, wait := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusTooManyRequests {
		t.Errorf("reconnect past the burst = %d, want 429", code)
	} else if wait == "" {
		t.Error("429 without Retry-After")
	}
	time.Sleep(100 * time.Millisecond)
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusOK {
		t.Errorf("reconnect after waiting out the bucket = %d, want 200", code)
	}
}

// The remote gate (RemoteAuth) shares this bucket space and the same
// no-reset contract; TestRemoteConnectNoResetOnAuth in remote_test.go pins it
// through the connector endpoint.
