// Ticket #74 tests: the tier-1 connect bucket is a per-source-IP budget that
// time alone refills. A successful auth used to Reset it, so one valid token
// (any logged-in user can mint their own fed- token) kept the whole address's
// credits full while an unlimited stream of failed token lookups ran beside it
// — a throttle bypass. Both gates share the bucket: /federation/v1/* (PeerAuth)
// and /remote/v1/connect (RemoteAuth).
//
// Timing convention: internal/ratelimit drives its buckets with an injected
// clock, but these tests go through the HTTP handlers, which call time.Now()
// themselves — there is nothing to inject from out here. So instead of sleeping
// on wall-clock credit arithmetic (a flake: under -race every request costs
// milliseconds more than the plan assumed), the legs that spend exact credits
// run on a bucket that cannot refill in practice (frozenConnect: one credit per
// 1000 s), and the leg that needs a refill polls until the bucket has actually
// come back (fastConnect + waitForCredit). No fixed sleep is compared against a
// fixed credit count anywhere in this file.
package api_test

import (
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/ratelimit"
)

// connectBurst is the bucket size these tests spend through: small enough to
// drain in a handful of requests.
const connectBurst = 4

// frozenConnect is the connect tier with a real burst and effectively no
// refill, so "spend exactly N credits" is exact no matter how long the test
// and its HTTP round-trips take.
func frozenConnect() *ratelimit.Config {
	cfg := ratelimit.DefaultConfig()
	cfg.Connect = ratelimit.Rate{Rate: 0.001, Burst: connectBurst}
	return &cfg
}

// fastConnect refills at 20 credits/s with a tiny burst: for the leg that must
// watch a drained bucket come back on its own.
func fastConnect() *ratelimit.Config {
	cfg := ratelimit.DefaultConfig()
	cfg.Connect = ratelimit.Rate{Rate: 20, Burst: 2}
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

// waitForCredit hammers the endpoint with a bad token until the bucket has
// given a credit back (the bad attempt gets its 401 instead of a 429). Polls
// with a generous deadline instead of guessing how long a refill takes.
func waitForCredit(t *testing.T, e *testEnv, bad string) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad)
		if code == http.StatusUnauthorized {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// The bypass itself: a success spends a credit and hands nothing back.
func TestConnectBucketSuccessNoRefill(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.Limits = frozenConnect() // before the first request: limiters init lazily
	alice, _ := ubUser(t, e, "alice")
	_, good := createPeer(t, e, alice, "spoke-a")
	const bad = "fed-00000000000000000000000000000000000000000000000000"

	// burst 4: three failed lookups (401 each) leave exactly one credit —
	// the bucket cannot refill during the test, so that stays true however
	// long these round-trips take.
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
	// refused too until time refills it (recovery itself is
	// TestConnectBucketRecoversByTime).
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusTooManyRequests {
		t.Errorf("good token on an empty bucket = %d, want 429", code)
	}
}

// The other half: a legit peer is never locked out. Honest reconnect traffic
// is one auth per channel (the WS is long-lived) and the dialer's first retry
// sleep is jittered 0.5–1 s, so a run of successes inside the burst all pass.
func TestConnectBucketLegitPeerWithinBudget(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.Limits = frozenConnect()
	alice, _ := ubUser(t, e, "alice")
	_, good := createPeer(t, e, alice, "spoke-a")

	for i := range connectBurst {
		if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusOK {
			t.Fatalf("reconnect %d of %d = %d, want 200 (the burst must cover honest reconnects)",
				i+1, connectBurst, code)
		}
	}
	// Past the burst, in the same instant, the address is throttled — with
	// the wait spelled out, and it recovers on its own (next test).
	if code, wait := statusOf(t, e, "GET", "/federation/v1/ping", good); code != http.StatusTooManyRequests {
		t.Errorf("reconnect past the burst = %d, want 429", code)
	} else if wait == "" {
		t.Error("429 without Retry-After")
	}
}

// Recovery is by time alone — no success, no reset, just the bucket refilling.
// Driven on a fast tier and POLLED, because "how long until a credit is back"
// is exactly the quantity a -race build makes unpredictable.
func TestConnectBucketRecoversByTime(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.Limits = fastConnect()
	const bad = "fed-00000000000000000000000000000000000000000000000000"

	// Drain the bucket (burst 2) with failures only.
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusUnauthorized {
		t.Fatalf("first bad token = %d, want 401", code)
	}
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusUnauthorized {
		t.Fatalf("second bad token = %d, want 401", code)
	}
	if code, _ := statusOf(t, e, "GET", "/federation/v1/ping", bad); code != http.StatusTooManyRequests {
		t.Fatalf("third bad token = %d, want 429 (bucket drained)", code)
	}
	// Time gives credits back on its own: the same failing request is
	// answered 401 again once one credit has accrued.
	if !waitForCredit(t, e, bad) {
		t.Fatal("bucket never recovered from time alone within 5 s at 20 credits/s")
	}
}

// The remote gate (RemoteAuth) shares this bucket space and the same
// no-reset contract; TestRemoteConnectNoResetOnAuth in remote_test.go pins it
// through the connector endpoint.
