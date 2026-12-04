// Scan-3 api-surface fixes (#135): the API key name bound, and the /api/info
// TLS fingerprint failure signal.
package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// [api.go:854] The key name was only checked for non-emptiness, so a client
// could park a ~1 MiB string in api_keys.name (decode's body cap). It now
// carries the same oversized-row bound as usernames (#83 class).
func TestCreateKeyNameBound(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	resp := e.do(t, "POST", "/api/keys", `{"name":"`+strings.Repeat("x", 65)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized key name = %d, want 400", resp.StatusCode)
	}
	// Exactly at the bound still lands (the bound is maxKeyNameBytes).
	resp = e.do(t, "POST", "/api/keys", `{"name":"`+strings.Repeat("y", 64)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("64-byte key name = %d, want 201", resp.StatusCode)
	}
}

// [api.go:556] The doc promises a real lookup failure is "not silently
// rendered as 'no cert'", but the old default branch only logged: the wire
// answer was byte-identical to the ErrNotFound case. A failed lookup now
// carries a distinguishable tls_fingerprint_error flag (the table is dropped
// to force the failure — ErrNotFound itself must NOT set it).
func TestInfoTLSCertStates(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)

	// No certificate configured: neither key present.
	var out map[string]any
	resp := e.do(t, "GET", "/api/info", "", tok)
	ubDecode(t, resp, &out)
	if _, ok := out["tls_fingerprint"]; ok {
		t.Fatal("tls_fingerprint present without a certificate")
	}
	if _, ok := out["tls_fingerprint_error"]; ok {
		t.Fatal("tls_fingerprint_error set on the plain no-cert case")
	}

	// Real lookup failure: the flag distinguishes it from "no cert".
	if _, err := e.db.Exec(`DROP TABLE remote_tls`); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, "GET", "/api/info", "", tok)
	out = nil
	ubDecode(t, resp, &out)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("info with failed fingerprint lookup = %d, want 200", resp.StatusCode)
	}
	if out["tls_fingerprint_error"] != true {
		t.Fatalf("tls_fingerprint_error = %v, want true on a lookup failure", out["tls_fingerprint_error"])
	}
}

// [notices.go:56] parseNoticeExpiry validated at sub-second precision but
// stored at second precision: an expiry inside the current wall second
// passed the full-precision check, truncated to `...:00Z` on the way in,
// and the store's string compare read it back as already expired — a 201
// minting a notice that is never served and occupies a cap slot until the
// sweep. The check must run on the stored shape.
func TestNoticeExpiryCheckedAtStoredPrecision(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	// Next-second-boundary expiry: passes any full-precision future check
	// but truncates to a second that may already have rolled over by the
	// time the insert lands — the dead-on-arrival shape the margin refuses.
	exp := time.Now().UTC().Truncate(time.Second).Add(time.Second).Format(time.RFC3339Nano)
	resp := e.do(t, "POST", "/api/admin/notices", `{"title":"tight","expires_at":"`+exp+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("notice with in-second expiry = %d, want 400", resp.StatusCode)
	}
	// A clearly-future expiry still lands, canonicalized.
	exp = time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
	resp = e.do(t, "POST", "/api/admin/notices", `{"title":"fine","expires_at":"`+exp+`"}`, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("notice with future expiry = %d, want 201", resp.StatusCode)
	}
}
