// The usage identity vocabulary (#150) is reserved at the username writers.
// A live account named `federation`, `Federation`, `Federation - <hub>`,
// `Peer: <partner>` or `(deleted user)` would fold into that identity's bucket
// wherever a usage view names its user (the by-user breakdown groups by id and
// labels in Go), while the fairness ledger — which keys by id — kept them
// apart: the two pages disagreeing about one row is the exact class #150
// closes. Same rule and same wording as #135's audit actors: refused at the
// writers, never filtered at read.
package api_test

import (
	"net/http"
	"testing"
)

func TestUsageIdentityNamesRefusedAsUsernames(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := login(t, e)

	// One name per label the resolver can produce.
	identityNames := []string{
		"federation",           // the spoke's own served identity (user_id 0)
		"Federation",           // the plain federation account (-1)
		"Federation - Big Hub", // one federation through one hub connection
		"Peer: partner-lab",    // a peering partner org
		"(deleted user)",       // the deletion marker
	}

	// Signup writer.
	code := createInvite(t, e, admin, `{"label":"friend"}`)
	for _, name := range identityNames {
		status, out := signup(t, e, name, "passw0rd123", code)
		if status != http.StatusBadRequest {
			t.Fatalf("signup %q = %d, want 400 (%v)", name, status, out)
		}
	}

	// Admin create writer: the same gate.
	for _, name := range identityNames {
		resp := e.do(t, "POST", "/api/admin/users",
			`{"username":"`+name+`","password":"passw0rd123","role":"user"}`, admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("admin create %q = %d, want 400", name, resp.StatusCode)
		}
	}

	// Both rename writers (#134) route through create's gate, so a rename
	// cannot park a name create would refuse.
	userTok, userID := createPlainUser(t, e, admin, "renamer")
	for _, name := range identityNames {
		resp := e.do(t, "PATCH", "/api/me", `{"username":"`+name+`"}`, userTok)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("self rename %q = %d, want 400", name, resp.StatusCode)
		}
		resp = e.do(t, "PATCH", pathf("/api/admin/users/%d", userID),
			`{"username":"`+name+`"}`, admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("admin rename %q = %d, want 400", name, resp.StatusCode)
		}
	}

	// Look-alikes stay registrable: the guard is the label vocabulary, not a
	// fuzzy match on the word "federation" or the prefix "Peer:".
	for _, name := range []string{"federation2", "my-federation", "FEDERATION", "Peer:", "Federation -"} {
		if status, out := signup(t, e, name, "passw0rd123", code); status == http.StatusBadRequest {
			t.Errorf("look-alike username %q was refused: %v", name, out)
		}
	}
}
