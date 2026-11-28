// Regression test for the scan-2 Go fix batch: an XFF whose rightmost
// entry is empty must fall back to the socket address, not mint the shared
// empty-string identity (#57).
package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScan2SourceIPTrailingCommaFallsBack(t *testing.T) {
	mk := func(xff string) *http.Request {
		r := httptest.NewRequest("POST", "/api/auth/login", nil)
		r.RemoteAddr = "192.0.2.7:52100"
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	// "1.2.3.4," / "1.2.3.4, " → the rightmost entry is empty: every client
	// sending such a header would otherwise share ONE bucket key and ONE
	// lockout pair (cross-client interference driven by a request header).
	for _, xff := range []string{"1.2.3.4,", "1.2.3.4, "} {
		if got := SourceIP(mk(xff), true); got != "192.0.2.7" {
			t.Errorf("XFF %q: got %q, want the peer 192.0.2.7", xff, got)
		}
	}
	// A header that is only whitespace/commas behaves the same.
	if got := SourceIP(mk(" , "), true); got != "192.0.2.7" {
		t.Errorf("blank XFF: got %q, want the peer", got)
	}
}
