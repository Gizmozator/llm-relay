// Username rename (#134) at the API layer: self-service rename through
// PATCH /api/me, admin rename through PATCH /api/admin/users/{id}. A taken
// name answers 409 with create's wording; the collision check agrees with
// LOGIN's (case-sensitive) lookup semantics; the original name is kept
// admin-only (never on the self payload); every rename is audited with
// actor + old → new; and the token epoch is untouched — existing sessions
// and API keys keep working, login uses the new name immediately.
package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// createPlainUser creates a regular account through the admin API (the
// shared makeUser helper) and returns a fresh JWT and the account id.
func createPlainUser(t *testing.T, e *testEnv, admin, name string) (string, int64) {
	t.Helper()
	id := makeUser(t, e, admin, name, "userpass123", "user")
	return loginAs(t, e, name, "userpass123"), id
}

type adminUserRow struct {
	ID               int64   `json:"id"`
	Username         string  `json:"username"`
	PreviousUsername *string `json:"previous_username"`
}

func adminUserRows(t *testing.T, e *testEnv, admin string) []adminUserRow {
	t.Helper()
	resp := e.do(t, "GET", "/api/admin/users", "", admin)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin users = %d", resp.StatusCode)
	}
	var out struct {
		Users []adminUserRow `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Users
}

func findAdminUser(t *testing.T, rows []adminUserRow, name string) adminUserRow {
	t.Helper()
	for _, u := range rows {
		if u.Username == name {
			return u
		}
	}
	t.Fatalf("user %q not in admin list", name)
	return adminUserRow{}
}

// readAll drains a body (already checked non-nil by callers) into a string.
func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The self-service rename end-to-end: 200 with the new name, the caller's
// OWN session survives the rename (epoch untouched), login resolves the new
// name immediately and the old one is dead, the self payload never carries
// previous_username, and the admin list does.
func TestSelfRenameFlow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	tok, _ := createPlainUser(t, e, admin, "alice")
	// Park the epoch in the past so any write to now() would show.
	if _, err := e.db.Exec(`UPDATE users SET tokens_valid_after='2020-01-01T00:00:00Z' WHERE username='alice'`); err != nil {
		t.Fatal(err)
	}

	resp := e.do(t, "PATCH", "/api/me", `{"username":"alice2"}`, tok)
	body := readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self rename = %d (%s)", resp.StatusCode, body)
	}
	if strings.Contains(body, "previous_username") {
		t.Errorf("self PATCH payload carries previous_username (#134 admin-only): %s", body)
	}

	// The SAME JWT still works after the rename — a rename revokes nothing.
	resp = e.do(t, "GET", "/api/me", "", tok)
	body = readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me after self rename = %d, want 200 (rename must not touch tokens_valid_after)", resp.StatusCode)
	}
	if strings.Contains(body, "previous_username") {
		t.Errorf("GET /api/me carries previous_username (#134 admin-only): %s", body)
	}
	var me struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil {
		t.Fatal(err)
	}
	if me.Username != "alice2" {
		t.Errorf("me username = %q, want alice2", me.Username)
	}

	// The parked epoch survived the rename untouched.
	var epoch string
	if err := e.db.QueryRow(`SELECT tokens_valid_after FROM users WHERE username='alice2'`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if epoch != "2020-01-01T00:00:00Z" {
		t.Errorf("tokens_valid_after = %q after rename, want the parked epoch", epoch)
	}

	// Login uses the new name immediately; the old name no longer resolves.
	if resp := e.do(t, "POST", "/api/auth/login", `{"username":"alice2","password":"userpass123"}`, ""); resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Errorf("login with new name = %d, want 200", resp.StatusCode)
	}
	if resp := e.do(t, "POST", "/api/auth/login", `{"username":"alice","password":"userpass123"}`, ""); resp.StatusCode != http.StatusUnauthorized {
		resp.Body.Close()
		t.Errorf("login with old name = %d, want 401", resp.StatusCode)
	}

	// The admin list carries the original name; the login response does not.
	row := findAdminUser(t, adminUserRows(t, e, admin), "alice2")
	if row.PreviousUsername == nil || *row.PreviousUsername != "alice" {
		t.Errorf("admin list previous_username = %v, want alice", row.PreviousUsername)
	}
	resp = e.do(t, "POST", "/api/auth/login", `{"username":"alice2","password":"userpass123"}`, "")
	body = readAll(t, resp.Body)
	resp.Body.Close()
	if strings.Contains(body, "previous_username") {
		t.Errorf("login payload carries previous_username (#134 admin-only): %s", body)
	}
}

func TestSelfRenameCollision(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	aliceTok, _ := createPlainUser(t, e, admin, "alice")
	createPlainUser(t, e, admin, "bob")

	resp := e.do(t, "PATCH", "/api/me", `{"username":"bob"}`, aliceTok)
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("rename onto a taken name = %d, want 409", resp.StatusCode)
	}
	if errMsgOf(out) != "username taken" {
		t.Errorf("collision message = %q, want %q", errMsgOf(out), "username taken")
	}
	// The refused rename changed nothing.
	resp = e.do(t, "GET", "/api/me", "", aliceTok)
	body := readAll(t, resp.Body)
	resp.Body.Close()
	if !strings.Contains(body, `"username":"alice"`) {
		t.Errorf("refused rename changed the account: %s", body)
	}
}

// The collision check must agree with login lookup semantics EXACTLY:
// UserByName resolves with a plain `username=?` (SQLite's BINARY collation
// — case-sensitive), so a case variant is a legal new name, not a clash.
func TestSelfRenameCaseVariantMatchesLogin(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	createPlainUser(t, e, admin, "mixedcase")
	renamerTok, _ := createPlainUser(t, e, admin, "renamer")

	resp := e.do(t, "PATCH", "/api/me", `{"username":"MixedCase"}`, renamerTok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("case-variant rename = %d, want 200 (login lookup is case-sensitive, so this is no clash)", resp.StatusCode)
	}
	// Both names now resolve to distinct accounts, exactly as login sees them.
	if resp := e.do(t, "POST", "/api/auth/login", `{"username":"MixedCase","password":"userpass123"}`, ""); resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Errorf("login with the case-variant new name = %d, want 200", resp.StatusCode)
	}
	if resp := e.do(t, "POST", "/api/auth/login", `{"username":"mixedcase","password":"userpass123"}`, ""); resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Errorf("the case-variant neighbour must keep its own login = %d, want 200", resp.StatusCode)
	}
}

// Rename routes through the create-side gate: whitespace-only, over-cap and
// reserved-actor names are refused with create's wording.
func TestSelfRenameValidation(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	tok, _ := createPlainUser(t, e, admin, "validator")
	cases := []struct {
		body string
		want string
	}{
		{`{"username":"   "}`, "username required"},
		{`{"username":"` + strings.Repeat("u", 65) + `"}`, "username must be at most 64 bytes"},
		{`{"username":"system"}`, "username is reserved"},
		{`{"username":"user#7"}`, "username is reserved"},
		{`{}`, "display_name or username required"},
	}
	for _, tc := range cases {
		resp := e.do(t, "PATCH", "/api/me", tc.body, tok)
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d, want 400", tc.body, resp.StatusCode)
			continue
		}
		if errMsgOf(out) != tc.want {
			t.Errorf("PATCH %s message = %q, want %q", tc.body, errMsgOf(out), tc.want)
		}
	}
	// 64 bytes is the cap, so it is the last size that lands.
	resp := e.do(t, "PATCH", "/api/me", `{"username":"`+strings.Repeat("v", 64)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("64-byte rename = %d, want 200", resp.StatusCode)
	}
}

func TestSelfRenameAudit(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	tok, _ := createPlainUser(t, e, admin, "audited")
	resp := e.do(t, "PATCH", "/api/me", `{"username":"renamed-guy"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self rename = %d", resp.StatusCode)
	}
	resp = e.do(t, "GET", "/api/admin/audit?page_size=20", "", admin)
	defer resp.Body.Close()
	var out struct {
		Entries []struct {
			Actor  string `json:"actor"`
			Action string `json:"action"`
			Target string `json:"target"`
			Detail string `json:"detail"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	for _, en := range out.Entries {
		if en.Action == "user.self.rename" {
			// Actor snapshot = the OLD name: the identity that acted was
			// "audited" until this very rename.
			if en.Actor != "audited" || en.Target != "renamed-guy" || en.Detail != "audited → renamed-guy" {
				t.Errorf("self-rename audit entry = %+v, want actor=audited target=renamed-guy detail=%q",
					en, "audited → renamed-guy")
			}
			return
		}
	}
	t.Error("no user.self.rename audit entry after a self rename")
}

// Admin rename: any user, audited under the admin's actor, original name
// preserved across renames, target's session untouched, and the same
// collision/validation rules as the self path.
func TestAdminRename(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	targetTok, targetID := createPlainUser(t, e, admin, "target")

	// First rename: 200, previous_username (admin surface) = the original.
	resp := e.do(t, "PATCH", pathf("/api/admin/users/%d", targetID), `{"username":"moved"}`, admin)
	body := readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin rename = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(body, `"previous_username":"target"`) {
		t.Errorf("admin PATCH response should carry the original name: %s", body)
	}
	// The renamed account's own session keeps working (epoch untouched).
	if resp := e.do(t, "GET", "/api/me", "", targetTok); resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Errorf("renamed user's session = %d, want 200", resp.StatusCode)
	}

	// Second rename: the ORIGINAL survives.
	resp = e.do(t, "PATCH", pathf("/api/admin/users/%d", targetID), `{"username":"moved2"}`, admin)
	body = readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second admin rename = %d", resp.StatusCode)
	}
	if !strings.Contains(body, `"previous_username":"target"`) {
		t.Errorf("second rename must keep the original: %s", body)
	}
	row := findAdminUser(t, adminUserRows(t, e, admin), "moved2")
	if row.PreviousUsername == nil || *row.PreviousUsername != "target" {
		t.Errorf("admin list previous_username = %v, want target (original preserved)", row.PreviousUsername)
	}

	// Audit: one user.rename entry per rename, actor = the admin, both
	// halves of each move in the detail.
	resp = e.do(t, "GET", "/api/admin/audit?page_size=30", "", admin)
	defer resp.Body.Close()
	var out struct {
		Entries []struct {
			Actor  string `json:"actor"`
			Action string `json:"action"`
			Target string `json:"target"`
			Detail string `json:"detail"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	var renames []struct {
		Actor  string `json:"actor"`
		Action string `json:"action"`
		Target string `json:"target"`
		Detail string `json:"detail"`
	}
	for _, en := range out.Entries {
		if en.Action == "user.rename" {
			renames = append(renames, en)
		}
	}
	if len(renames) != 2 {
		t.Fatalf("user.rename entries = %d, want 2: %+v", len(renames), out.Entries)
	}
	// Newest first: moved → moved2, then target → moved.
	if renames[0].Actor != "admin" || renames[0].Target != "moved2" || renames[0].Detail != "moved → moved2" {
		t.Errorf("latest rename entry = %+v, want admin/moved2/%q", renames[0], "moved → moved2")
	}
	if renames[1].Actor != "admin" || renames[1].Target != "moved" || renames[1].Detail != "target → moved" {
		t.Errorf("first rename entry = %+v, want admin/moved/%q", renames[1], "target → moved")
	}

	// Collision: renaming onto an existing name → 409 with create's wording.
	resp = e.do(t, "PATCH", pathf("/api/admin/users/%d", targetID), `{"username":"admin"}`, admin)
	var errOut map[string]any
	json.NewDecoder(resp.Body).Decode(&errOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || errMsgOf(errOut) != "username taken" {
		t.Errorf("admin rename onto a taken name = %d %q, want 409 username taken", resp.StatusCode, errMsgOf(errOut))
	}

	// Validation: the create-side gate guards the admin path too.
	for _, tc := range []struct{ body, want string }{
		{`{"username":"  "}`, "username required"},
		{`{"username":"` + strings.Repeat("u", 65) + `"}`, "username must be at most 64 bytes"},
		{`{"username":"system"}`, "username is reserved"},
	} {
		resp := e.do(t, "PATCH", pathf("/api/admin/users/%d", targetID), tc.body, admin)
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || errMsgOf(out) != tc.want {
			t.Errorf("admin rename %s = %d %q, want 400 %q", tc.body, resp.StatusCode, errMsgOf(out), tc.want)
		}
	}
}

// A rename and a display-name edit may share one PATCH /api/me call; both
// land and both are audited.
func TestSelfRenameWithDisplayName(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	tok, _ := createPlainUser(t, e, admin, "bothfields")
	resp := e.do(t, "PATCH", "/api/me", `{"username":"both2","display_name":"Both"}`, tok)
	body := readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("combined PATCH = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(body, `"username":"both2"`) || !strings.Contains(body, `"display_name":"Both"`) {
		t.Errorf("combined PATCH did not apply both fields: %s", body)
	}
}

// Review #134 (non-blocking 1): a combined self PATCH that trips the
// display_name cap must answer 400 with the username UNTOUCHED — every
// field is validated before anything lands.
func TestSelfRenameAtomicWhenDisplayNameBad(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	tok, _ := createPlainUser(t, e, admin, "atomicself")
	resp := e.do(t, "PATCH", "/api/me", `{"username":"freshname","display_name":"`+strings.Repeat("x", 65)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rename + oversized display_name = %d, want 400", resp.StatusCode)
	}
	me := e.do(t, "GET", "/api/me", "", tok)
	body := readAll(t, me.Body)
	me.Body.Close()
	if !strings.Contains(body, `"username":"atomicself"`) {
		t.Errorf("username moved despite the 400: %s", body)
	}
	if strings.Contains(body, `"username":"freshname"`) {
		t.Errorf("renamed to freshname despite the 400: %s", body)
	}
}

// Review #134 (non-blocking 2): an admin PATCH whose rename collides must
// answer 409 with the other fields UNTOUCHED (the rename rides the same
// store tx as the rest).
func TestAdminRenameAtomicOnCollision(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	_, victimID := createPlainUser(t, e, admin, "victim")
	_, _ = createPlainUser(t, e, admin, "taken")
	resp := e.do(t, "PATCH", fmt.Sprintf("/api/admin/users/%d", victimID),
		`{"username":"taken","display_name":"sneaked"}`, admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("rename onto a taken name = %d, want 409", resp.StatusCode)
	}
	list := e.do(t, "GET", "/api/admin/users", "", admin)
	body := readAll(t, list.Body)
	list.Body.Close()
	if strings.Contains(body, "sneaked") {
		t.Errorf("display_name landed despite the 409: %s", body)
	}
	// The victim must still answer to its own name: the refused rename left
	// the row alone (the "taken" row is the other account, so match on the
	// victim's own entry).
	if !strings.Contains(body, `"username":"victim"`) {
		t.Errorf("victim no longer present under its old name despite the 409: %s", body)
	}
}
