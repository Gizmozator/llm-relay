// Scan-3 misc fix (#135): the route-neutral rate-limit message.
package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// [ratelimit.go:41] The tier-1 wrapper is mounted on the public signup
// route too, so the 429 there must not say "login".
func TestRateLimitMessageRouteNeutral(t *testing.T) {
	e := newTestEnv(t, nil)
	code, body := 0, ""
	for i := 0; i < 40; i++ {
		resp := e.do(t, "POST", "/api/signup", `{"username":"x","password":"passw0rd123","code":"nope"}`, "")
		body = bodyString(t, resp)
		code = resp.StatusCode
		if code == http.StatusTooManyRequests {
			break
		}
	}
	if code != http.StatusTooManyRequests {
		t.Fatalf("no 429 after 40 signup attempts (last %d %s)", code, body)
	}
	if !strings.Contains(body, "too many attempts") || strings.Contains(body, "login") {
		t.Fatalf("429 body = %s, want route-neutral wording", body)
	}
}
