// #255 message-hygiene cluster, C.34: every password-bound writer counts
// BYTES (Go len() on the raw string — bcrypt's wall is bytes), yet the floor
// messages said "characters" and the 72-byte ceiling was baked as a literal
// at all three writers while maxPassBytes sat right there in api.go. #140
// already settled the question client-side (api.test.ts: "password policy
// mirrors the server's byte rule"); these arms make the server texts tell
// the same truth and derive from the bound constants.
//
// The wire legs drive real endpoints and read real bodies (errMsgOf rides
// from invites_test.go); the source-shape leg refuses re-baked bound
// literals at any of the three writers. RED pre-fix: every floor leg answers
// "characters" and all three files carry the baked literals. The ceiling
// legs pass pre-fix BY DESIGN — their wording is already truthful; they
// guard the fix from moving a number or unit while deriving it.
package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestPasswordBoundMessagesAreByteHonest(t *testing.T) {
	const (
		selfFloor  = "new password must be at least 8 bytes" // tracks minPassBytes
		selfCeil   = "new password must be at most 72 bytes" // tracks maxPassBytes
		formFloor  = "username required; password must be at least 8 bytes"
		patchFloor = "password must be at least 8 bytes"
		ceil       = "password must be at most 72 bytes"
	)
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)

	arms := []struct{ name, method, path, body, want string }{
		{"self-change floor", "POST", "/api/auth/change_password",
			`{"old_password":"adminpass1","new_password":"short"}`, selfFloor},
		{"self-change ceiling", "POST", "/api/auth/change_password",
			`{"old_password":"adminpass1","new_password":"` + strings.Repeat("z", 80) + `"}`, selfCeil},
		{"admin-create password leg", "POST", "/api/admin/users",
			`{"username":"pwprobe","password":"short","role":"user"}`, formFloor},
		{"admin-update floor", "PATCH", "/api/admin/users/1", `{"password":"short"}`, patchFloor},
		{"admin-update ceiling", "PATCH", "/api/admin/users/1",
			`{"password":"` + strings.Repeat("y", 80) + `"}`, ceil},
	}
	for _, a := range arms {
		resp := e.do(t, a.method, a.path, a.body, admin)
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", a.name, resp.StatusCode)
			continue
		}
		if got := errMsgOf(out); got != a.want {
			t.Errorf("%s: message %q, want %q", a.name, got, a.want)
		}
	}

	// The invite/signup writer shares the admin-create wording (invites.go):
	// its floor leg carries the same truth. A fresh code — a refused signup
	// must not be assumed to leave the code usable.
	code := createInvite(t, e, admin, `{}`)
	st, out := signup(t, e, "pwprobe-invitee", "short", code)
	if st != http.StatusBadRequest {
		t.Errorf("signup floor: status %d, want 400", st)
	} else if got := errMsgOf(out); got != formFloor {
		t.Errorf("signup floor: message %q, want %q", got, formFloor)
	}
}

// Source shape: no password writer may bake a bound literal into its
// rejection text again — the texts derive from the bound constants, the
// api.go var block's own convention ("a future bump cannot silently leave
// stale numbers"). Fails CLOSED pre-fix: the literals sit in all three
// files today.
func TestNoBakedPasswordBoundLiterals(t *testing.T) {
	baked := regexp.MustCompile(`writeErr\(w, http\.StatusBadRequest, "[^"]*(at least 8 characters|at most 72 bytes)`)
	for _, f := range []string{"api.go", "admin.go", "invites.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := baked.FindString(string(src)); m != "" {
			t.Errorf("%s bakes a password bound into response text (%s…) — derive from the constant (#255)", f, m)
		}
	}
}
