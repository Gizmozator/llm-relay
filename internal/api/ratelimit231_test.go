// Pins for #231: RateLimitLogin wraps BOTH POST /api/auth/login and POST
// /api/signup over one shared per-IP budget, but Signup answers 201
// Created. The refund must therefore fire on the whole 2xx band — the
// statusRecorder's own comment states the intent ("tell a failed login
// (4xx) from a successful one (2xx)") — not on a bare 200, and it must not
// widen to "anything below 4xx": a 3xx from a misconfigured proxy is not a
// success signal.
package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"llm-relay/internal/api"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

// Part A drives the shared budget to exhaustion with successful 201 signups
// and demands the follow-up login still runs; part B burns the budget on the
// LOGIN route and demands a valid signup is refused — the sharing is by
// construction (one Server, one loginLimiter store, key = ratelimit.SourceIP)
// and must not depend on route registration order or on signup being given
// its own key.
func TestSignupSuccessRefundsSharedLoginBudget(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	cfg := ratelimit.DefaultConfig()
	cfg.Login = ratelimit.Rate{Rate: 0.001, Burst: 3} // 3 credits, refill negligible
	e.api.Limits = &cfg                               // limiters init lazily, first request

	for i, name := range []string{"p231a", "p231b", "p231c"} {
		_, code, err := store.CreateInvite(e.db, "pin231", 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := signup(t, e, name, "passw0rd123", code)
		if st != http.StatusCreated {
			t.Fatalf("signup %d = %d, want 201", i+1, st)
		}
	}
	// Pre-fix these three 201s leave zero credit (the refund fired only on a
	// bare 200), so this login answers 429 — the household self-lockout the
	// ticket describes.
	resp := e.do(t, "POST", "/api/auth/login", `{"username":"admin","password":"adminpass1"}`, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login after successful signups = %d, want 200: "+
			"a 201 signup success must refund the shared bucket (#231)", resp.StatusCode)
	}

	// Part B: three failures on the login route drain the same burst. A valid
	// signup must then be refused — a mutant that keys signup's bucket
	// separately would answer 201 here.
	for i := 0; i < 3; i++ {
		resp := e.do(t, "POST", "/api/auth/login", `{"username":"ghost","password":"wrongpass"}`, "")
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failed login %d = %d, want 401", i+1, resp.StatusCode)
		}
	}
	_, code, err := store.CreateInvite(e.db, "pin231-shared", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := signup(t, e, "p231d", "passw0rd123", code)
	if st != http.StatusTooManyRequests {
		t.Fatalf("signup against a drained login budget = %d, want 429: "+
			"signup must share the per-IP login bucket (#231)", st)
	}
}

// The refund band is 2xx, not "< 400": a 3xx answer must NOT refund the
// budget. Driven through the real wrapper with a stand-in next that answers
// 302, so the assertion is about the wrapper's band and nothing else.
func TestLoginLimiterNoRefundOnRedirect(t *testing.T) {
	d := testfixture.Migrated(t, "rl231.db")
	cfg := ratelimit.DefaultConfig()
	cfg.Login = ratelimit.Rate{Rate: 0.001, Burst: 2}
	s := &api.Server{DB: d, JWTSecret: "test-secret-0123456789abcdefghij", JWTTTL: time.Hour, Limits: &cfg}
	mux := http.NewServeMux()
	mux.Handle("POST /probe", s.RateLimitLogin(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cli := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // observe the 302 itself, never follow it
	}}
	post := func() int {
		req, _ := http.NewRequest("POST", srv.URL+"/probe", nil)
		resp, err := cli.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 2; i++ {
		if st := post(); st != http.StatusFound {
			t.Fatalf("redirect probe %d = %d, want 302", i+1, st)
		}
	}
	if st := post(); st != http.StatusTooManyRequests {
		t.Fatalf("third probe = %d, want 429: a 3xx must NOT refund the shared "+
			"budget — the refund band is 2xx (#231)", st)
	}
}
