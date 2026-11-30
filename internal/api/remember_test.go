// Ticket #57 tests: remember-me login TTL selection and the per-user token
// epoch (users.tokens_valid_after) that revokes dashboard JWTs — password
// change, role change, admin sign-out-all, the iat edges, and the role
// mismatch belt on the auth middleware.
package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// jwt57Secret is the secret newTestEnv builds its Server with; needed here to
// mint hand-crafted tokens (missing iat, forged role) for the edge tests.
const jwt57Secret = "test-secret-0123456789abcdefghij"

// login57 posts an arbitrary login body and returns the issued token.
func login57(t *testing.T, e *testEnv, body string) string {
	t.Helper()
	resp := e.do(t, "POST", "/api/auth/login", body, "")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("login %s: status %d (%s)", body, resp.StatusCode, b)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if out.Token == "" {
		t.Fatal("login returned no token")
	}
	return out.Token
}

// claims57 parses a token signed with the test secret (signature + exp are
// verified; the epoch lives in the middleware, not the parser).
func claims57(t *testing.T, tok string) *auth.Claims {
	t.Helper()
	c, err := auth.ParseToken(jwt57Secret, tok)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}
	return c
}

// mint57 signs a dashboard token directly — the only way to build the
// hand-crafted shapes (no iat, forged role) the middleware must catch.
func mint57(t *testing.T, claims auth.Claims) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwt57Secret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// ttlOf returns exp-iat as the token carries them.
func ttlOf(t *testing.T, tok string) time.Duration {
	t.Helper()
	c := claims57(t, tok)
	if c.ExpiresAt == nil || c.IssuedAt == nil {
		t.Fatalf("token lacks iat/exp: %+v", c.RegisteredClaims)
	}
	return c.ExpiresAt.Sub(c.IssuedAt.Time)
}

// expectStatus runs a request and asserts the status, closing the body.
func expectStatus(t *testing.T, e *testEnv, method, path, body, token string, want int, what string) {
	t.Helper()
	resp := e.do(t, method, path, body, token)
	if resp.StatusCode != want {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("%s: %s %s = %d (%s), want %d", what, method, path, resp.StatusCode, b, want)
	}
	resp.Body.Close()
}

func TestLoginRememberTTL(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	body := `{"username":"admin","password":"adminpass1"`

	// Unchecked (explicit false, and the absent-field case every older
	// client sends): the default JWTTTL (1 h in this env) is untouched.
	for _, b := range []string{body + `,"remember":false}`, body + `}`} {
		tok := login57(t, e, b)
		if d := ttlOf(t, tok); d < time.Hour-5*time.Second || d > time.Hour+5*time.Second {
			t.Errorf("default-TTL login (%s): exp-iat = %v, want ~1h", b, d)
		}
	}

	// Checked with JWTTTLRemember unset: the DefaultRememberTTL fallback
	// (one year), never a zero/expired token.
	tok := login57(t, e, body+`,"remember":true}`)
	if d := ttlOf(t, tok); d < api.DefaultRememberTTL-5*time.Second || d > api.DefaultRememberTTL+5*time.Second {
		t.Errorf("remember login (unset): exp-iat = %v, want ~%v", d, api.DefaultRememberTTL)
	}

	// Configured value wins (main.go wires JWT_TTL_REMEMBER here).
	e.api.JWTTTLRemember = 72 * time.Hour
	tok = login57(t, e, body+`,"remember":true}`)
	if d := ttlOf(t, tok); d < 72*time.Hour-5*time.Second || d > 72*time.Hour+5*time.Second {
		t.Errorf("remember login (72h): exp-iat = %v, want ~72h", d)
	}
}

// makeUser creates an account through the admin API and returns its id.
func makeUser(t *testing.T, e *testEnv, admin, username, password, role string) int64 {
	t.Helper()
	resp := e.do(t, "POST", "/api/admin/users",
		fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, username, password, role), admin)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create %s: %d", username, resp.StatusCode)
	}
	var u store.User
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.ID == 0 {
		t.Fatalf("create %s returned no id", username)
	}
	return u.ID
}

// oldSession parks the account's epoch in the past and mints a token issued
// an hour ago — a session that predates whatever revoking change comes
// next, deterministically. (A real login in the same second as the change
// would sit inside the documented ±1 s epoch granularity, so the revocation
// tests use pre-dated tokens instead of racing the clock.)
func oldSession(t *testing.T, e *testEnv, id int64, role string) string {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after='2020-01-01T00:00:00Z' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	return mint57(t, auth.Claims{UserID: id, Role: role, RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(time.Now().Add(-time.Hour)),
	}})
}

func TestPasswordChangeRevokesAllTokens(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	bobID := makeUser(t, e, admin, "bob", "bobpass123", "user")

	// A session established before the rotation — exactly what a stolen
	// remember-me token is. The epoch granularity (±1 s) makes same-second
	// real logins untestable; the store tests pin that UpdateUser stamps.
	bob := oldSession(t, e, bobID, "user")
	expectStatus(t, e, "GET", "/api/me", "", bob, http.StatusOK, "bob before change")

	resp := e.do(t, "POST", "/api/auth/change_password",
		`{"old_password":"bobpass123","new_password":"bobpass456"}`, bob)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("change password: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// The pre-change token (remember-me included) is dead: the password
	// change bumped the epoch.
	resp = e.do(t, "GET", "/api/me", "", bob)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("pre-change token after password change: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// The new password mints a live session.
	fresh := loginAs(t, e, "bob", "bobpass456")
	expectStatus(t, e, "GET", "/api/me", "", fresh, http.StatusOK, "post-change login")
}

func TestAdminPasswordResetRevokesToken(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	id := makeUser(t, e, admin, "bob", "bobpass123", "user")
	bob := oldSession(t, e, id, "user")

	expectStatus(t, e, "PATCH", fmt.Sprintf("/api/admin/users/%d", id), `{"password":"adminset99"}`,
		admin, http.StatusOK, "admin reset")

	resp := e.do(t, "GET", "/api/me", "", bob)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token after admin password reset: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestRoleChangeRevokesToken(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	id := makeUser(t, e, admin, "bob", "bobpass123", "user")
	bob := oldSession(t, e, id, "user")

	expectStatus(t, e, "PATCH", fmt.Sprintf("/api/admin/users/%d", id), `{"role":"admin"}`,
		admin, http.StatusOK, "promote")

	// The old token carries role=user: the epoch bump (and the role belt
	// behind it) must kill it — the dashboard may never ride a stale role.
	resp := e.do(t, "GET", "/api/me", "", bob)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token after role change: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	fresh := loginAs(t, e, "bob", "bobpass123")
	expectStatus(t, e, "GET", "/api/admin/audit", "", fresh, http.StatusOK, "promoted login on admin surface")
}

func TestSignOutAll(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	id := makeUser(t, e, admin, "bob", "bobpass123", "user")
	bob := oldSession(t, e, id, "user")

	expectStatus(t, e, "POST", fmt.Sprintf("/api/admin/users/%d/sign-out-all", id), "",
		admin, http.StatusOK, "sign-out-all")

	resp := e.do(t, "GET", "/api/me", "", bob)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token after sign-out-all: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// The account itself is untouched: signing in again works immediately.
	fresh := loginAs(t, e, "bob", "bobpass123")
	expectStatus(t, e, "GET", "/api/me", "", fresh, http.StatusOK, "re-login after sign-out-all")

	// Admin-only surface.
	resp = e.do(t, "POST", fmt.Sprintf("/api/admin/users/%d/sign-out-all", id), "", fresh)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("sign-out-all as non-admin: %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// Unknown id: 404, not a silent success.
	resp = e.do(t, "POST", "/api/admin/users/999999/sign-out-all", "", admin)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("sign-out-all unknown user: %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	// The trail records the force-logout.
	resp = e.do(t, "GET", "/api/admin/audit", "", admin)
	var ap struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&ap)
	resp.Body.Close()
	found := false
	for _, en := range ap.Entries {
		if en.Action == "user.signout" && en.Target == "bob" {
			found = true
		}
	}
	if !found {
		t.Errorf("audit has no user.signout entry for bob: %+v", ap.Entries)
	}
}

func TestRoleMismatchBelt(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	bobID := makeUser(t, e, admin, "bob", "bobpass123", "user")
	adminID := claims57(t, admin).UserID

	// A correctly signed token claiming admin for a plain user: the epoch
	// is untouched (iat is now), so ONLY the role belt can reject it. This
	// is the belt the ticket asks for — the middleware must never let a
	// token act on a role the live row does not carry.
	forged := mint57(t, auth.Claims{UserID: bobID, Role: "admin", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(time.Now()),
	}})
	resp := e.do(t, "GET", "/api/me", "", forged)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("forged-admin-role token: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
	// And it must die before the admin gate, not pass Auth and fail Admin.
	resp = e.do(t, "GET", "/api/admin/audit", "", forged)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("forged-admin-role token on admin route: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// The mirror case: a user-role token for the admin account.
	downgrade := mint57(t, auth.Claims{UserID: adminID, Role: "user", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(time.Now()),
	}})
	resp = e.do(t, "GET", "/api/me", "", downgrade)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("downgrade-role token for admin account: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Sanity: bob's genuine token (matching role) still rides.
	bob := loginAs(t, e, "bob", "bobpass123")
	expectStatus(t, e, "GET", "/api/me", "", bob, http.StatusOK, "genuine token under belt")
}

func TestTokenEpochIatEdges(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	bobID := makeUser(t, e, admin, "bob", "bobpass123", "user")

	// No iat at all: the token cannot prove it postdates the epoch, so it
	// is rejected (SignToken always stamps iat — only a hand-crafted
	// token lacks it).
	noIat := mint57(t, auth.Claims{UserID: bobID, Role: "user", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}})
	resp := e.do(t, "GET", "/api/me", "", noIat)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token without iat: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// iat exactly on the epoch boundary: NOT before the epoch, so it is
	// accepted — the documented ±1 s second-precision contract (same
	// boundary the old pass_changed_at check had).
	u, err := store.UserByID(e.db, bobID)
	if err != nil {
		t.Fatal(err)
	}
	if u.TokensValidAfter == "" {
		t.Fatal("created user carries no epoch")
	}
	epoch, err := time.Parse(time.RFC3339, u.TokensValidAfter)
	if err != nil {
		t.Fatal(err)
	}
	onBoundary := mint57(t, auth.Claims{UserID: bobID, Role: "user", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(epoch),
	}})
	expectStatus(t, e, "GET", "/api/me", "", onBoundary, http.StatusOK, "token with iat == epoch")

	// One second before the epoch: dead.
	before := mint57(t, auth.Claims{UserID: bobID, Role: "user", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(epoch.Add(-time.Second)),
	}})
	resp = e.do(t, "GET", "/api/me", "", before)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token with iat == epoch-1s: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// '' epoch (a hypothetical pre-0032 row): no epoch to enforce, so the
	// check is skipped — pinning the documented fail-open for that value.
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after='' WHERE id=?`, bobID); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, e, "GET", "/api/me", "", before, http.StatusOK, "pre-epoch row with stale token")
}

// #75: a tokens_valid_after that is non-empty but unparseable is an epoch this
// relay cannot read, not an epoch that is absent — the check fails CLOSED and
// the row is named in the log exactly once (the epoch is read on every
// authenticated request, so per-request logging would be its own flood).
// An empty epoch keeps meaning "no epoch" and a parseable epoch is untouched.
func TestTokenEpochUnparseableFailsClosed(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	bobID := makeUser(t, e, admin, "bob", "bobpass123", "user")
	tok := login57(t, e, `{"username":"bob","password":"bobpass123"}`)
	expectStatus(t, e, "GET", "/api/me", "", tok, http.StatusOK, "honest epoch")

	// A distinct value per run: the once-per-value assertion below is about
	// this row, whatever else the binary has already logged.
	garbage := fmt.Sprintf("not-a-timestamp-%d", time.Now().UnixNano())
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after=? WHERE id=?`, garbage, bobID); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	// Three requests: before #75 the parse error skipped the check entirely
	// (200, silent), and after it the rejection repeats without repeating
	// the line.
	for i := range 3 {
		resp := e.do(t, "GET", "/api/me", "", tok)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("request %d with an unparseable epoch = %d, want 401", i+1, resp.StatusCode)
		}
		resp.Body.Close()
	}
	log.SetOutput(old)
	out := buf.String()
	if n := strings.Count(out, garbage); n != 1 {
		t.Errorf("unparseable epoch appeared in %d log lines, want exactly 1:\n%s", n, out)
	}
	if !strings.Contains(out, "RFC3339") {
		t.Errorf("log line does not name the parse failure:\n%s", out)
	}

	// '' still means "no epoch" (the documented fail-open value).
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after='' WHERE id=?`, bobID); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, e, "GET", "/api/me", "", tok, http.StatusOK, "empty epoch = no epoch")

	// A parseable epoch is unchanged: future kills the session, past lets it
	// ride (the ±1 s boundary itself is TestTokenEpochIatEdges).
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after=? WHERE id=?`, future, bobID); err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "GET", "/api/me", "", tok)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token before a future epoch = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after=? WHERE id=?`, past, bobID); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, e, "GET", "/api/me", "", tok, http.StatusOK, "token after a past epoch")
}

// #75 companion: the logged value is clipped. The column is free-form TEXT, so
// a tampered row can hold megabytes, and the line reporting the corruption must
// not become the bigger problem. The token is rejected either way.
func TestTokenEpochBadValueLogClipped(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	bobID := makeUser(t, e, admin, "bob", "bobpass123", "user")
	tok := login57(t, e, `{"username":"bob","password":"bobpass123"}`)

	long := fmt.Sprintf("epoch-garbage-%d-%s", time.Now().UnixNano(), strings.Repeat("x", 500))
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after=? WHERE id=?`, long, bobID); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	resp := e.do(t, "GET", "/api/me", "", tok)
	log.SetOutput(old)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token with an oversized unparseable epoch = %d, want 401", resp.StatusCode)
	}
	out := buf.String()
	if strings.Contains(out, long) {
		t.Errorf("log carried the whole %d-byte value:\n%s", len(long), out)
	}
	if !strings.Contains(out, long[:40]) {
		t.Errorf("log line lost the clipped prefix:\n%s", out)
	}
	if want := fmt.Sprintf("(+%d bytes)", len(long)-80); !strings.Contains(out, want) {
		t.Errorf("log line does not state the clipped remainder's size (want %q):\n%s", want, out)
	}
}
