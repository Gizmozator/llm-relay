// Scan-3 audit fixes (#135): the audit actor namespace is reserved at the
// username writers — "system" (the machine channel) and user#<digits> (the
// vanished-account fallback shape) must never become registrable usernames,
// because the append-only trail could never untangle them later.
package api_test

import (
	"net/http"
	"testing"
)

func TestReservedActorNamesRefused(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)

	// Signup writer: refused before the code is spent (400, not 403/201).
	code := createInvite(t, e, tok, `{"label":"friend"}`)
	for _, name := range []string{"system", "user#7"} {
		status, _ := signup(t, e, name, "passw0rd123", code)
		if status != http.StatusBadRequest {
			t.Fatalf("signup %q = %d, want 400", name, status)
		}
	}
	// Look-alikes stay registrable (the guard is exact, not a prefix rule).
	if status, _ := signup(t, e, "system2", "passw0rd123", code); status == http.StatusBadRequest {
		t.Fatal("look-alike username system2 was refused")
	}

	// Admin create writer: same rule.
	for _, name := range []string{"system", "user#42"} {
		resp := e.do(t, "POST", "/api/admin/users",
			`{"username":"`+name+`","password":"passw0rd123","role":"user"}`, tok)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("admin create %q = %d, want 400", name, resp.StatusCode)
		}
	}
}
