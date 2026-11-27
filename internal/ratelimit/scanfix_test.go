// Whole-repo scan fix round: X-Forwarded-For identity must come from the
// LAST header line (the one our own reverse proxy appends), not the first
// (which an attacker supplies).
package ratelimit

import (
	"net/http/httptest"
	"testing"
)

func TestSourceIPUsesLastXFFLine(t *testing.T) {
	// Go's ReverseProxy appends the peer address with Header.Add, which
	// creates a SEPARATE header line. Header.Get returns only the first —
	// the attacker's own line — so the rightmost-of-first rule handed the
	// identity choice back to the client.
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.9:5555"
	r.Header.Add("X-Forwarded-For", "203.0.113.66") // attacker-supplied line
	r.Header.Add("X-Forwarded-For", "198.51.100.7") // appended by our proxy
	if got := SourceIP(r, true); got != "198.51.100.7" {
		t.Errorf("trust on: got %q, want 198.51.100.7 (rightmost of the LAST line)", got)
	}
	// Multiple attacker lines cannot outrank the proxy's append.
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.RemoteAddr = "192.0.2.9:5555"
	r2.Header.Add("X-Forwarded-For", "203.0.113.1")
	r2.Header.Add("X-Forwarded-For", "203.0.113.2, 203.0.113.3")
	r2.Header.Add("X-Forwarded-For", "198.51.100.8")
	if got := SourceIP(r2, true); got != "198.51.100.8" {
		t.Errorf("multi-line attack: got %q, want 198.51.100.8", got)
	}
	// Single-line behavior unchanged: rightmost entry of the one line.
	r3 := httptest.NewRequest("GET", "/", nil)
	r3.RemoteAddr = "192.0.2.9:5555"
	r3.Header.Add("X-Forwarded-For", "203.0.113.4, 198.51.100.9")
	if got := SourceIP(r3, true); got != "198.51.100.9" {
		t.Errorf("single line: got %q, want 198.51.100.9", got)
	}
	// Trust off: the header is never consulted.
	if got := SourceIP(r, false); got != "192.0.2.9" {
		t.Errorf("trust off: got %q, want the socket peer 192.0.2.9", got)
	}
}
