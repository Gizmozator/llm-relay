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
	// [ocr 6] Junk in the rightmost entry ("unknown", "x") must fall
	// through too: any constant non-IP token minted by a header would
	// otherwise collapse every client sending it onto ONE bucket key —
	// the identical failure the empty-entry fallback removes.
	for _, xff := range []string{"unknown", "x", "1.2.3.4, unknown", "203.0.113.9, 999.1.1.1"} {
		if got := SourceIP(mk(xff), true); got != "192.0.2.7" {
			t.Errorf("junk XFF %q: got %q, want the peer", xff, got)
		}
	}
	// A real rightmost IP still wins (the trust rule itself is intact).
	if got := SourceIP(mk("203.0.113.9, 198.51.100.4"), true); got != "198.51.100.4" {
		t.Errorf("valid XFF regressed: got %q", got)
	}
}
