// Invite codes at the HTTP layer (ticket #25): the admin mint/list/revoke
// surface, the public invite-gated signup (happy path → the new account
// really can sign in; every rejection path), and the login-limiter ride.
package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// createInvite mints a code through the admin API and returns the
// plaintext (shown once in the response).
func createInvite(t *testing.T, e *testEnv, tok, body string) string {
	t.Helper()
	code, _ := createInviteFull(t, e, tok, body)
	return code
}

// createInviteFull also returns the row id (for revoke-by-id).
func createInviteFull(t *testing.T, e *testEnv, tok, body string) (string, int64) {
	t.Helper()
	resp := e.do(t, "POST", "/api/admin/invites", body, tok)
	if resp.StatusCode != http.StatusCreated {
		b, _ := json.Marshal(resp)
		t.Fatalf("invite create = %d (%s)", resp.StatusCode, b)
	}
	var out struct {
		Invite store.Invite `json:"invite"`
		Code   string       `json:"code"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if !strings.HasPrefix(out.Code, "inv-") {
		t.Fatalf("create response code = %q", out.Code)
	}
	return out.Code, out.Invite.ID
}

// signup posts the public form; returns status and the decoded body.
func signup(t *testing.T, e *testEnv, username, password, code string) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password, "code": code})
	resp := e.do(t, "POST", "/api/signup", string(body), "")
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	return resp.StatusCode, out
}

func errMsgOf(out map[string]any) string {
	if m, ok := out["error"].(map[string]any); ok {
		if s, ok := m["message"].(string); ok {
			return s
		}
	}
	return ""
}

func hoursFromNow(h int) string {
	return time.Now().UTC().Add(time.Duration(h) * time.Hour).Format(time.RFC3339)
}

func TestSignupHappyPath(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	code := createInvite(t, e, tok, `{"label":"friend"}`)

	status, out := signup(t, e, "friend", "passw0rd123", code)
	if status != http.StatusCreated {
		t.Fatalf("signup = %d (%s)", status, errMsgOf(out))
	}
	if out["token"] == "" || out["token"] == nil {
		t.Fatal("signup did not return a session token")
	}
	u, _ := out["user"].(map[string]any)
	if u["role"] != "user" || u["username"] != "friend" {
		t.Fatalf("signup user = %v", u)
	}
	// The whole point: the new account can actually sign in on its own.
	resp := e.do(t, "POST", "/api/auth/login", `{"username":"friend","password":"passw0rd123"}`, "")
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("login as the invited user = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	// Standard defaults: role=user with the DB default multiplier (1).
	resp = e.do(t, "GET", "/api/admin/users", "", tok)
	var users struct {
		Users []store.User `json:"users"`
	}
	json.NewDecoder(resp.Body).Decode(&users)
	resp.Body.Close()
	found := false
	for _, u := range users.Users {
		if u.Username == "friend" {
			found = true
			if u.Role != "user" || u.PriceMultiplier != 1 || u.Disabled {
				t.Errorf("invited user row = %+v, want role=user multiplier=1 enabled", u)
			}
		}
	}
	if !found {
		t.Error("invited user missing from the admin list")
	}
	// The audit trail carries both entries, actor = the new account.
	for _, want := range []struct{ action, actor string }{
		{"user.create", "friend"}, {"invite.use", "friend"},
	} {
		resp := e.do(t, "GET", "/api/admin/audit?q="+want.action, "", tok)
		var page struct {
			Entries []store.AuditEntry `json:"entries"`
		}
		json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		hit := false
		for _, en := range page.Entries {
			if en.Action == want.action && en.Actor == want.actor {
				hit = true
			}
		}
		if !hit {
			t.Errorf("audit has no %s by %q", want.action, want.actor)
		}
	}
}

func TestSignupCodeRejections(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// Missing / unknown code → 403 (signup is closed, not open).
	if st, out := signup(t, e, "x", "passw0rd123", ""); st != http.StatusForbidden {
		t.Errorf("missing code = %d (%s), want 403", st, errMsgOf(out))
	}
	if st, _ := signup(t, e, "x", "passw0rd123", "inv-"+strings.Repeat("0", 40)); st != http.StatusForbidden {
		t.Errorf("unknown code = %d, want 403", st)
	}
	// Expired: seeded straight into the store (the API refuses to mint a
	// dead code, so time travel is the only way one exists).
	exp := hoursFromNow(-1)
	_, dead, err := store.CreateInvite(e.db, "old", 1, &exp)
	if err != nil {
		t.Fatal(err)
	}
	if st, out := signup(t, e, "x", "passw0rd123", dead); st != http.StatusForbidden ||
		!strings.Contains(errMsgOf(out), "expired") {
		t.Errorf("expired code = %d (%s), want 403 expired", st, errMsgOf(out))
	}
	// Revoked.
	revoked, revokedID := createInviteFull(t, e, tok, `{}`)
	resp := e.do(t, "POST", "/api/admin/invites/"+itoa(int(revokedID))+"/revoke", "", tok)
	if resp.StatusCode != http.StatusNoContent {
		resp.Body.Close()
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if st, out := signup(t, e, "x", "passw0rd123", revoked); st != http.StatusForbidden ||
		!strings.Contains(errMsgOf(out), "revoked") {
		t.Errorf("revoked code = %d (%s), want 403 revoked", st, errMsgOf(out))
	}
	// Used: first signup wins, the copycat gets 403.
	once := createInvite(t, e, tok, `{}`)
	if st, out := signup(t, e, "winner", "passw0rd123", once); st != http.StatusCreated {
		t.Fatalf("first signup = %d (%s)", st, errMsgOf(out))
	}
	if st, out := signup(t, e, "copycat", "passw0rd123", once); st != http.StatusForbidden ||
		!strings.Contains(errMsgOf(out), "used") {
		t.Errorf("reused code = %d (%s), want 403 used", st, errMsgOf(out))
	}
	// The copycat's account must not exist (the loser's user is undone).
	resp = e.do(t, "POST", "/api/auth/login", `{"username":"copycat","password":"passw0rd123"}`, "")
	if resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		t.Error("the refused signup still left an account behind")
	}
	resp.Body.Close()
}

func TestSignupInputRejections(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// Weak password → 400 (same policy as admin user create).
	c1 := createInvite(t, e, tok, `{}`)
	if st, _ := signup(t, e, "weak", "short", c1); st != http.StatusBadRequest {
		t.Errorf("weak password = %d, want 400", st)
	}
	// Empty username → 400.
	if st, _ := signup(t, e, "  ", "passw0rd123", c1); st != http.StatusBadRequest {
		t.Errorf("empty username = %d, want 400", st)
	}
	// Taken username → 409 (the bootstrap admin).
	if st, _ := signup(t, e, "admin", "passw0rd123", c1); st != http.StatusConflict {
		t.Errorf("taken username = %d, want 409", st)
	}
	// None of those rejections spent the code: a clean signup still lands.
	if st, out := signup(t, e, "late", "passw0rd123", c1); st != http.StatusCreated {
		t.Fatalf("signup after rejections = %d (%s)", st, errMsgOf(out))
	}
}

// #83: the username cap mirrors the password cap — a leaked invite code
// must not buy a megabyte user row plus oversized audit copies. 64 bytes
// is the cap, so 65 is the first refusal.
func TestSignupUsernameCap(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	code := createInvite(t, e, tok, `{}`)
	if st, out := signup(t, e, strings.Repeat("u", 64), "passw0rd123", code); st != http.StatusCreated {
		t.Fatalf("64-byte username = %d (%s), want 201", st, errMsgOf(out))
	}
	code2 := createInvite(t, e, tok, `{}`)
	if st, _ := signup(t, e, strings.Repeat("u", 65), "passw0rd123", code2); st != http.StatusBadRequest {
		t.Errorf("65-byte username = %d, want 400", st)
	}
	// The refusal spent nothing: a legal name still signs up on that code.
	if st, out := signup(t, e, "legal", "passw0rd123", code2); st != http.StatusCreated {
		t.Fatalf("signup after cap refusal = %d (%s), want 201", st, errMsgOf(out))
	}
}

// Signup rides the tier-1 login bucket: hammering the public form from one
// source drains it and gets 429 + Retry-After, exactly like password
// guessing.
func TestSignupRateLimited(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	login(t, e) // resets the bucket (200)
	bad := "inv-" + strings.Repeat("a", 40)
	sawLimit := false
	for i := 0; i < 12; i++ {
		st, _ := signup(t, e, "guesser", "passw0rd123", bad)
		if st == http.StatusTooManyRequests {
			sawLimit = true
			break
		}
		if st != http.StatusForbidden {
			t.Fatalf("attempt %d = %d, want 403 before the limiter bites", i+1, st)
		}
	}
	if !sawLimit {
		t.Fatal("12 signup attempts never hit the login rate limiter")
	}
}

func TestInviteAdminLifecycle(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// Create with label + future expiry.
	resp := e.do(t, "POST", "/api/admin/invites",
		`{"label":"pal","expires_at":"`+hoursFromNow(24)+`"}`, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", resp.StatusCode)
	}
	var made struct {
		Invite store.Invite `json:"invite"`
		Code   string       `json:"code"`
	}
	json.NewDecoder(resp.Body).Decode(&made)
	resp.Body.Close()
	if made.Invite.Label != "pal" || made.Invite.ExpiresAt == "" || made.Invite.Status != "unused" {
		t.Errorf("created invite = %+v", made.Invite)
	}
	// Validation: past expiry, bad format, oversized label → 400.
	for _, body := range []string{
		`{"expires_at":"` + hoursFromNow(-1) + `"}`,
		`{"expires_at":"tomorrow"}`,
		`{"label":"` + strings.Repeat("x", 65) + `"}`,
	} {
		resp := e.do(t, "POST", "/api/admin/invites", body, tok)
		if resp.StatusCode != http.StatusBadRequest {
			resp.Body.Close()
			t.Errorf("create %s = %d, want 400", body, resp.StatusCode)
		}
		resp.Body.Close()
	}

	// A used invite (for the revoke-a-used-code path).
	usedCode := createInvite(t, e, tok, `{"label":"spent"}`)
	if st, _ := signup(t, e, "spent-guy", "passw0rd123", usedCode); st != http.StatusCreated {
		t.Fatalf("signup = %d", st)
	}

	// List: newest first, status + used_by joined.
	resp = e.do(t, "GET", "/api/admin/invites", "", tok)
	var list struct {
		Invites []store.Invite `json:"invites"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Invites) != 2 {
		t.Fatalf("list len = %d, want 2", len(list.Invites))
	}
	if list.Invites[0].Label != "spent" {
		t.Errorf("not newest-first: %+v", list.Invites)
	}
	if list.Invites[0].Status != "used" || list.Invites[0].UsedByName != "spent-guy" {
		t.Errorf("used row = %+v", list.Invites[0])
	}

	// Revoke the live one → 204; list flips to revoked; re-revoke is a
	// no-op 204; revoking the used one → 409; unknown → 404; bad id → 400.
	resp = e.do(t, "POST", "/api/admin/invites/"+itoa(int(made.Invite.ID))+"/revoke", "", tok)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/invites", "", tok)
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if list.Invites[1].Status != "revoked" {
		t.Errorf("after revoke = %+v", list.Invites[1])
	}
	resp = e.do(t, "POST", "/api/admin/invites/"+itoa(int(made.Invite.ID))+"/revoke", "", tok)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("double revoke = %d, want 204", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(t, "POST", "/api/admin/invites/"+itoa(int(list.Invites[0].ID))+"/revoke", "", tok)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("revoke used = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(t, "POST", "/api/admin/invites/9999/revoke", "", tok)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("revoke missing = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(t, "POST", "/api/admin/invites/nope/revoke", "", tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("revoke bad id = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Audit trail: create + revoke entries, actor = admin.
	resp = e.do(t, "GET", "/api/admin/audit?category=invite", "", tok)
	var page struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	seen := map[string]int{}
	for _, en := range page.Entries {
		if en.Actor == "admin" {
			seen[en.Action]++
		}
	}
	for _, want := range []string{"invite.create", "invite.revoke"} {
		if seen[want] == 0 {
			t.Errorf("audit missing %s", want)
		}
	}
	// The double revoke above (204 + 204) must have audited exactly ONE
	// revocation: the trail is the forensic record, no forged entries.
	if seen["invite.revoke"] != 1 {
		t.Errorf("invite.revoke entries = %d, want exactly 1 (idempotent revoke must not re-audit)", seen["invite.revoke"])
	}

	// The minted code never appears in the list or the audit trail.
	for _, en := range page.Entries {
		if strings.Contains(en.Detail, made.Code) || strings.Contains(en.Target, made.Code) {
			t.Error("the plaintext code leaked into the audit trail")
		}
	}
	for _, iv := range list.Invites {
		if iv.ExpiresAt == made.Code || iv.Label == made.Code {
			t.Error("the plaintext code leaked into the list")
		}
	}

	// Non-admin: the whole admin surface is closed.
	resp = e.do(t, "POST", "/api/admin/users", `{"username":"plain","password":"passw0rd123","role":"user"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create plain user = %d", resp.StatusCode)
	}
	resp = e.do(t, "POST", "/api/auth/login", `{"username":"plain","password":"passw0rd123"}`, "")
	var sess struct {
		Token string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&sess)
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/invites", "", sess.Token)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("plain user list invites = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestSignupStorageFailureIs500 pins the error taxonomy (ocr finding): a
// raw storage failure during the invite consume is a logged 500, never a
// fake "code is not valid" 403 — and no account may stand. Since #40 the
// create+consume is ONE tx, so a blocked invite UPDATE rolls the insert
// back too: the old compensation path (failed delete → disable fallback)
// is gone, the honest outcome is that the account never existed. Triggers
// block the invite UPDATE (raw error, not a sentinel) and the user DELETE
// (proving no compensation is attempted or needed).
func TestSignupStorageFailureIs500(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	code := createInvite(t, e, tok, `{"label":"boom"}`)

	mustExec := func(q string) {
		t.Helper()
		if _, err := e.db.Exec(q); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`CREATE TRIGGER blk_invite_upd BEFORE UPDATE ON invite_codes
		BEGIN SELECT RAISE(ABORT, 'trigger: invite update blocked'); END`)
	mustExec(`CREATE TRIGGER blk_user_del BEFORE DELETE ON users
		BEGIN SELECT RAISE(ABORT, 'trigger: user delete blocked'); END`)
	defer func() {
		e.db.Exec(`DROP TRIGGER blk_invite_upd`)
		e.db.Exec(`DROP TRIGGER blk_user_del`)
	}()

	status, out := signup(t, e, "victim", "hunter2hunter2", code)
	if status != http.StatusInternalServerError {
		t.Errorf("storage failure = %d %v, want 500", status, out)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username='victim'`).Scan(&n); err != nil {
		t.Fatalf("count victim: %v", err)
	}
	if n != 0 {
		t.Errorf("victim accounts = %d, want 0 — the create must roll back with the failed consume", n)
	}
}
