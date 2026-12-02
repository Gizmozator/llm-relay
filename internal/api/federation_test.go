// Federation API surfaces (plan 2026-11-22-relay-federation, task 1):
// self-service peers, admin peer management, the federation settings pair,
// the model sharing PATCH, and the token type-scoping matrix (API keys
// cannot touch /federation/*; the /v1 side of that proof lives in
// internal/proxy).
package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// userToken creates a regular user through the store and returns its JWT.
func userToken(t *testing.T, e *testEnv, name string) string {
	t.Helper()
	hash, _ := auth.HashPassword("userpass1")
	if _, err := store.CreateUser(e.db, name, "", hash, "user"); err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "POST", "/api/auth/login", `{"username":"`+name+`","password":"userpass1"}`, "")
	defer resp.Body.Close()
	var out struct {
		Token string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.Token == "" {
		t.Fatal("no token for " + name)
	}
	return out.Token
}

// createPeer creates a peer through the self-service endpoint and returns
// (id, raw token). The create response is the ONLY place the raw token
// appears — the tests lean on that.
func createPeer(t *testing.T, e *testEnv, tok, name string) (int64, string) {
	t.Helper()
	resp := e.do(t, "POST", "/api/peers", `{"name":"`+name+`"}`, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create peer = %d, want 201", resp.StatusCode)
	}
	var out struct {
		Peer struct {
			ID int64 `json:"id"`
		} `json:"peer"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Token, "fed-") {
		t.Fatalf("token %q, want fed- prefix", out.Token)
	}
	return out.Peer.ID, out.Token
}

func bodyString(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return string(b)
}

func TestPeerSelfService(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	alice := userToken(t, e, "alice")
	bob := userToken(t, e, "bob")

	// Create: raw token shown once, peer listed under the owner.
	id, token := createPeer(t, e, alice, "home")
	resp := e.do(t, "GET", "/api/peers", "", alice)
	body := bodyString(t, resp)
	var list struct {
		Peers []store.Peer `json:"peers"`
	}
	json.Unmarshal([]byte(body), &list)
	if len(list.Peers) != 1 || list.Peers[0].Name != "home" || list.Peers[0].OwnerName != "alice" {
		t.Fatalf("alice's list = %+v", list.Peers)
	}
	// The list must not carry the raw token (or any hash of it).
	if strings.Contains(body, token) {
		t.Error("peer list leaked the raw token")
	}

	// Bob sees none of it.
	resp = e.do(t, "GET", "/api/peers", "", bob)
	body = bodyString(t, resp)
	list.Peers = nil
	json.Unmarshal([]byte(body), &list)
	if len(list.Peers) != 0 {
		t.Errorf("bob's list = %s, want empty", body)
	}

	// Cross-user isolation: bob cannot rotate or delete alice's peer —
	// and gets a plain 404 (no existence leak, the RevokeKey pattern).
	if resp := e.do(t, "POST", pathf("/api/peers/%d/rotate", id), "", bob); resp.StatusCode != http.StatusNotFound {
		bodyString(t, resp)
		t.Errorf("bob rotate alice peer = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "DELETE", pathf("/api/peers/%d", id), "", bob); resp.StatusCode != http.StatusNotFound {
		bodyString(t, resp)
		t.Errorf("bob delete alice peer = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Rotate (own): new token shown once, the rotated-away token dies.
	resp = e.do(t, "POST", pathf("/api/peers/%d/rotate", id), "", alice)
	var rot struct {
		Token string `json:"token"`
	}
	body = bodyString(t, resp)
	json.Unmarshal([]byte(body), &rot)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(rot.Token, "fed-") || rot.Token == token {
		t.Fatalf("rotate = %d %q", resp.StatusCode, rot.Token)
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", token); resp.StatusCode != http.StatusUnauthorized {
		bodyString(t, resp)
		t.Error("rotated-away token still authenticates")
	} else {
		resp.Body.Close()
	}

	// Delete (own).
	if resp := e.do(t, "DELETE", pathf("/api/peers/%d", id), "", alice); resp.StatusCode != http.StatusNoContent {
		bodyString(t, resp)
		t.Errorf("delete = %d, want 204", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestAdminPeerManagement(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	_, _ = createPeer(t, e, alice, "home")

	// Admin list: every peer with owner name.
	resp := e.do(t, "GET", "/api/admin/peers", "", tok)
	var list struct {
		Peers []store.Peer `json:"peers"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Peers) != 1 || list.Peers[0].OwnerName != "alice" {
		t.Fatalf("admin list = %+v", list.Peers)
	}
	id := list.Peers[0].ID

	// A regular user cannot reach the admin surface.
	if resp := e.do(t, "GET", "/api/admin/peers", "", alice); resp.StatusCode != http.StatusForbidden {
		bodyString(t, resp)
		t.Errorf("user on admin peers = %d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Disable -> the (freshly rotated) token is refused 403, distinct
	// from unknown-token 401.
	if resp := e.do(t, "PATCH", pathf("/api/admin/peers/%d", id), `{"enabled":false}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("disable = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	rotResp := e.do(t, "POST", pathf("/api/admin/peers/%d/rotate", id), "", tok)
	var rot struct {
		Token string `json:"token"`
	}
	json.NewDecoder(rotResp.Body).Decode(&rot)
	rotResp.Body.Close()
	if rot.Token == "" {
		t.Fatal("admin rotate returned no token")
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", rot.Token); resp.StatusCode != http.StatusForbidden {
		bodyString(t, resp)
		t.Errorf("disabled peer ping = %d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Re-enable -> live again; the ping stub names the peer.
	if resp := e.do(t, "PATCH", pathf("/api/admin/peers/%d", id), `{"enabled":true}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("enable = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	resp = e.do(t, "GET", "/federation/v1/ping", "", rot.Token)
	var pong map[string]any
	body := bodyString(t, resp)
	json.Unmarshal([]byte(body), &pong)
	if resp.StatusCode != http.StatusOK || pong["pong"] != true || pong["peer_name"] != "home" {
		t.Errorf("ping after enable = %d %s", resp.StatusCode, body)
	}

	// Admin delete, then 404.
	if resp := e.do(t, "DELETE", pathf("/api/admin/peers/%d", id), "", tok); resp.StatusCode != http.StatusNoContent {
		bodyString(t, resp)
		t.Errorf("admin delete = %d, want 204", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "DELETE", pathf("/api/admin/peers/%d", id), "", tok); resp.StatusCode != http.StatusNotFound {
		bodyString(t, resp)
		t.Errorf("double delete = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// #66: the enable/disable commit and the echo read were two separate
// statements, and a failing read after the commit (the shape a concurrent
// delete leaves behind) answered 500 AFTER the change had taken effect and
// skipped the audit line for the landed change. The fix reads first: an
// unresolvable row is a clean 404 with nothing mutated, and a landed change
// is always audited. An orphaned peer row (owner gone: the bare enabled
// UPDATE still hits the row while PeerByID's owner JOIN finds nothing)
// reproduces that read-failure window deterministically.
func TestAdminUpdatePeerAuditsLandedChange(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	id, _ := createPeer(t, e, alice, "home")

	// A change that takes effect is answered AND audited (audit-after-
	// commit, the file's own convention).
	resp := e.do(t, "PATCH", pathf("/api/admin/peers/%d", id), `{"enabled":false}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable = %s", bodyString(t, resp))
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if body["enabled"] != false {
		t.Errorf("disable response = %v, want enabled=false", body)
	}
	entries, n, err := store.QueryAudit(context.Background(), e.db, store.AuditFilter{Category: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 || entries[0].Action != "peer.update" || entries[0].Target != "home" ||
		entries[0].Detail != "enabled=false" {
		t.Errorf("audit after a landed disable = %+v (n=%d), want newest peer.update target=home detail=enabled=false", entries, n)
	}

	// Orphan the peer on one dedicated connection (FK off there only): the
	// row stays, its owner does not — PeerByID now finds nothing while the
	// bare enabled UPDATE still lands. This is exactly the shape the old
	// echo read died in when a delete raced the commit.
	ctx := context.Background()
	c, err := e.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, `UPDATE peers SET owner_user_id=999999 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	c.Close()

	resp = e.do(t, "PATCH", pathf("/api/admin/peers/%d", id), `{"enabled":true}`, tok)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("PATCH on an unresolvable peer = %d, want 404 (read-first: no mutation, no 500 after commit)", resp.StatusCode)
	}
	resp.Body.Close()
	// The refused change leaves no audit line...
	_, n2, err := store.QueryAudit(context.Background(), e.db, store.AuditFilter{Category: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	if n2 != n {
		t.Errorf("audit grew for a change that did not take effect: %d -> %d", n, n2)
	}
	// ...and the row was not flipped (the old code committed first, then 500'd).
	var enabled int
	if err := e.db.QueryRow(`SELECT enabled FROM peers WHERE id=?`, id).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 {
		t.Errorf("enabled = %d after a 404 PATCH, want 0 — a change that answers 404 must not take effect", enabled)
	}
}

func TestFederationSettingsAPI(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")

	// Default read; a user can neither read nor write the pair.
	resp := e.do(t, "GET", "/api/admin/federation", "", tok)
	var f store.FederationSettings
	json.NewDecoder(resp.Body).Decode(&f)
	resp.Body.Close()
	if f.Role != "standalone" {
		t.Fatalf("default = %+v", f)
	}
	if resp := e.do(t, "GET", "/api/admin/federation", "", alice); resp.StatusCode != http.StatusForbidden {
		bodyString(t, resp)
		t.Errorf("user GET federation = %d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub"}`, alice); resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
	} else {
		resp.Body.Close()
	}

	// Validation taxonomy: bad role and spoke-without-token are 400s.
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"wizard"}`, tok); resp.StatusCode != http.StatusBadRequest {
		bodyString(t, resp)
		t.Error("bad role accepted")
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"spoke","hub_url":"https://h.fi"}`, tok); resp.StatusCode != http.StatusBadRequest {
		bodyString(t, resp)
		t.Error("spoke without token accepted")
	} else {
		resp.Body.Close()
	}

	// Spoke round-trip, then leaving spoke clears the config. Neither the
	// PUT response nor the GET may echo the stored token (#24 ruling): the
	// primary connection's token is a create-once secret shown only at
	// create — both read shapes carry hub_token_set, never the plaintext.
	resp = e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-abc"}`, tok)
	raw := bodyString(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid spoke PUT = %s", raw)
	}
	if strings.Contains(raw, "fed-abc") {
		t.Errorf("PUT response echoed the stored token: %s", raw)
	}
	raw = bodyString(t, e.do(t, "GET", "/api/admin/federation", "", tok))
	var f2 struct {
		store.FederationSettings
		HubTokenSet bool `json:"hub_token_set"`
	}
	json.Unmarshal([]byte(raw), &f2)
	if f2.Role != "spoke" || f2.HubURL != "https://hub.example.fi" || !f2.HubTokenSet {
		t.Errorf("spoke readback = %+v", f2)
	}
	if strings.Contains(raw, "fed-abc") {
		t.Errorf("legacy GET echoed the stored token: %s", raw)
	}
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"standalone"}`, tok); resp.StatusCode != http.StatusOK {
		bodyString(t, resp)
	} else {
		resp.Body.Close()
	}
	raw = bodyString(t, e.do(t, "GET", "/api/admin/federation", "", tok))
	var f3 struct {
		store.FederationSettings
		HubTokenSet bool `json:"hub_token_set"`
	}
	json.Unmarshal([]byte(raw), &f3)
	if f3.Role != "standalone" || f3.HubURL != "" || f3.HubTokenSet {
		t.Errorf("after clear = %+v", f3)
	}
}

// Disabling a user revokes their fed- tokens immediately — the KeyByHash
// contract (auth re-checks the live owner row; store.GetPeerByKeyHash
// returns ErrNotFound for a disabled owner).
func TestPeerAuthRevokedOnUserDisable(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	hash, _ := auth.HashPassword("userpass1")
	u, err := store.CreateUser(e.db, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "POST", "/api/auth/login", `{"username":"alice","password":"userpass1"}`, "")
	var loginOut struct {
		Token string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&loginOut)
	resp.Body.Close()
	if loginOut.Token == "" {
		t.Fatal("no token for alice")
	}
	_, fed := createPeer(t, e, loginOut.Token, "home")

	dis := true
	if _, err := store.UpdateUser(e.db, u.ID, nil, &dis, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", fed); resp.StatusCode != http.StatusUnauthorized {
		bodyString(t, resp)
		t.Errorf("disabled owner ping = %d, want 401", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	dis = false
	if _, err := store.UpdateUser(e.db, u.ID, nil, &dis, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", fed); resp.StatusCode != http.StatusOK {
		bodyString(t, resp)
		t.Errorf("re-enabled owner ping = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestFederationAuthMatrix(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	alice := userToken(t, e, "alice")

	// An sk- API key must NOT authenticate /federation/*: server tokens
	// and API keys live in different tables, so the scoping is structural
	// (plan Decision 3) — proven here from the client-key side.
	keyResp := e.do(t, "POST", "/api/keys", `{"name":"client"}`, alice)
	var key struct {
		Key string `json:"key"`
	}
	json.NewDecoder(keyResp.Body).Decode(&key)
	keyResp.Body.Close()
	if !strings.HasPrefix(key.Key, "sk-") {
		t.Fatalf("api key = %q", key.Key)
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", key.Key); resp.StatusCode != http.StatusUnauthorized {
		bodyString(t, resp)
		t.Errorf("sk- key on /federation = %d, want 401", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// fed- token authenticates the stub; anonymous does not.
	_, fed := createPeer(t, e, alice, "spoke-one")
	if resp := e.do(t, "GET", "/federation/v1/ping", "", fed); resp.StatusCode != http.StatusOK {
		bodyString(t, resp)
		t.Errorf("fed token ping = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "GET", "/federation/v1/ping", "", ""); resp.StatusCode != http.StatusUnauthorized {
		bodyString(t, resp)
		t.Errorf("anonymous ping = %d, want 401", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestModelFedVisibilityPATCH(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	userToken(t, e, "alice")
	au, _, err := store.UserByName(e.db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	userToken(t, e, "bob")
	bu, _, err := store.UserByName(e.db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	m := newCatalogModel(t, e, "node-a", "qwen")
	ids := strconv.FormatInt(au.ID, 10)

	// Default off on the admin row.
	if m.FedVisibility != "off" {
		t.Fatalf("fresh model fed_visibility = %q", m.FedVisibility)
	}

	// Set allowlist with the user; the row surfaces both fields.
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"fed_visibility":"allowlist","fed_user_ids":[`+ids+`]}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("allowlist PATCH = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	var got store.Model
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.FedVisibility != "allowlist" || len(got.FedUserIDs) != 1 || got.FedUserIDs[0] != au.ID {
		t.Errorf("model = %q/%v", got.FedVisibility, got.FedUserIDs)
	}

	// fed_user_ids without allowlist mode -> 400; unknown user -> 400;
	// bad visibility -> 400.
	for _, body := range []string{
		`{"fed_user_ids":[1]}`,
		`{"fed_visibility":"allowlist","fed_user_ids":[9999]}`,
		`{"fed_visibility":"yes"}`,
	} {
		if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok); resp.StatusCode != http.StatusBadRequest {
			bodyString(t, resp)
			t.Errorf("PATCH %s = %d, want 400", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}

	// 'owner' mode (ticket #21) is accepted and carries no list.
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"fed_visibility":"owner"}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("owner PATCH = %d %s", resp.StatusCode, bodyString(t, resp))
	} else {
		resp.Body.Close()
	}

	// Back to off clears the allowlist.
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"fed_visibility":"off"}`, tok)
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.FedVisibility != "off" || len(got.FedUserIDs) != 0 {
		t.Errorf("after off = %q/%v", got.FedVisibility, got.FedUserIDs)
	}

	// Validation runs before any mutation: a bogus fed_visibility must not
	// rename the model on the way to the 400 (validate-then-mutate).
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"name":"renamed","fed_visibility":"bogus"}`, tok); resp.StatusCode != http.StatusBadRequest {
		bodyString(t, resp)
		t.Fatalf("bogus fed_visibility = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if mm, err := store.ModelByID(e.db, m.ID); err != nil || mm.Name != "qwen" {
		t.Errorf("rename committed despite 400: %+v, %v", mm, err)
	}

	// PATCH semantics: switching to allowlist without naming fed_user_ids
	// keeps the stored list (unmentioned fields do not change); switching
	// to all/off clears it on purpose (those modes share with
	// everybody/nobody — a stale list would be a lie).
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"fed_visibility":"allowlist","fed_user_ids":[`+ids+`,`+strconv.FormatInt(bu.ID, 10)+`]}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed allowlist = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"fed_visibility":"allowlist"}`, tok)
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.FedVisibility != "allowlist" || len(got.FedUserIDs) != 2 {
		t.Errorf("allowlist-only PATCH wiped the list: %q/%v", got.FedVisibility, got.FedUserIDs)
	}
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"fed_visibility":"all"}`, tok)
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.FedVisibility != "all" || len(got.FedUserIDs) != 0 {
		t.Errorf("switch to all should clear the list: %q/%v", got.FedVisibility, got.FedUserIDs)
	}
}

// The three thin status surfaces banked from the task-5 review: the
// session-auth role endpoint (setup-guide gate), the spoke branch of the
// admin federation GET, and the online stamp on the admin peer list. The
// live-channel half drives a real dialer→hub channel between two wired
// instances (the same Manager the ws tests exercise).

func TestFedRoleEndpoint(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	alice := userToken(t, e, "alice")

	// Session-auth: anonymous is refused (this is not a public probe).
	if resp := e.do(t, "GET", "/api/federation/role", "", ""); resp.StatusCode != http.StatusUnauthorized {
		bodyString(t, resp)
		t.Errorf("anonymous role = %d, want 401", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Standalone: the role plus an empty federation name (ticket #22 —
	// the name field is always present, non-empty only for a hub that
	// set one).
	var out map[string]string
	resp := e.do(t, "GET", "/api/federation/role", "", alice)
	body := bodyString(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("role = %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["role"] != "standalone" || out["fed_name"] != "" || len(out) != 2 {
		t.Fatalf("standalone payload = %s, want role + empty fed_name only", body)
	}

	// Spoke role: still role-only — the stored hub_url/token must not ride
	// this endpoint (it is readable by every user, the admin pair is not).
	setFedRole(t, e, admin, "spoke", "https://127.0.0.1:1", "fed-secret-token", "")
	resp = e.do(t, "GET", "/api/federation/role", "", alice)
	body = bodyString(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("spoke role = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "127.0.0.1") || strings.Contains(body, "fed-secret-token") {
		t.Errorf("role endpoint leaked spoke config: %s", body)
	}
	out = map[string]string{}
	json.Unmarshal([]byte(body), &out)
	if out["role"] != "spoke" || out["fed_name"] != "" || len(out) != 2 {
		t.Errorf("spoke payload = %s", body)
	}

	// The admin GET's spoke branch while the dialer cannot reach anything:
	// the key is present, connected=false, identity empty.
	resp = e.do(t, "GET", "/api/admin/federation", "", admin)
	var st struct {
		Role  string `json:"role"`
		Spoke *struct {
			Connected  bool   `json:"connected"`
			HubName    string `json:"hub_name"`
			HubVersion string `json:"hub_version"`
		} `json:"spoke"`
	}
	body = bodyString(t, resp)
	json.Unmarshal([]byte(body), &st)
	if st.Role != "spoke" || st.Spoke == nil || st.Spoke.Connected ||
		st.Spoke.HubName != "" || st.Spoke.HubVersion != "" {
		t.Errorf("disconnected spoke branch = %s", body)
	}
	// The role endpoint follows the stored role for admins too.
	if resp := e.do(t, "GET", "/api/federation/role", "", admin); resp.StatusCode != http.StatusOK {
		bodyString(t, resp)
		t.Error("admin role read failed")
	} else {
		resp.Body.Close()
	}
}

// Ticket #22: the federation name rides the admin settings pair, the
// role endpoint (every user's topbar chip reads it) and the audit trail.
func TestFedNameSetting(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	alice := userToken(t, e, "alice")

	put := func(body string) (int, string) {
		resp := e.do(t, "PUT", "/api/admin/federation", body, admin)
		return resp.StatusCode, bodyString(t, resp)
	}
	var fed struct {
		Role    string `json:"role"`
		FedName string `json:"fed_name"`
	}

	// PUT → response echo → GET round-trip; the store trims.
	code, body := put(`{"role":"hub","fed_name":"  My Federation  "}`)
	if code != http.StatusOK {
		t.Fatalf("put hub+name = %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &fed); err != nil || fed.Role != "hub" ||
		fed.FedName != "My Federation" {
		t.Fatalf("put echo = %s (err %v), want hub + trimmed name", body, err)
	}
	resp := e.do(t, "GET", "/api/admin/federation", "", admin)
	body = bodyString(t, resp)
	if err := json.Unmarshal([]byte(body), &fed); err != nil || fed.FedName != "My Federation" {
		t.Errorf("admin GET = %s (err %v), want the stored name", body, err)
	}

	// The role endpoint (session auth, any user) carries the name while
	// the role is hub — the topbar chip's only data source.
	resp = e.do(t, "GET", "/api/federation/role", "", alice)
	body = bodyString(t, resp)
	if err := json.Unmarshal([]byte(body), &fed); err != nil || fed.Role != "hub" ||
		fed.FedName != "My Federation" {
		t.Errorf("role endpoint = %s (err %v), want hub + name", body, err)
	}

	// Over the 64-char bound is a 400 (the store's validation surfaced).
	if code, body = put(`{"role":"hub","fed_name":"` + strings.Repeat("x", 65) + `"}`); code != http.StatusBadRequest {
		t.Errorf("65-char name = %d %s, want 400", code, body)
	}

	// Leaving hub mode clears the name everywhere — even when the PUT
	// still carries one (the store drops it, ticket #22): neither the
	// admin GET nor the role endpoint may keep advertising a federation
	// this box is no longer the hub of.
	if code, body = put(`{"role":"spoke","hub_url":"https://hub.example.fi",` +
		`"hub_token":"fed-x","fed_name":"My Federation"}`); code != http.StatusOK {
		t.Fatalf("put spoke+name = %d %s", code, body)
	}
	resp = e.do(t, "GET", "/api/admin/federation", "", admin)
	body = bodyString(t, resp)
	if err := json.Unmarshal([]byte(body), &fed); err != nil || fed.Role != "spoke" ||
		fed.FedName != "" {
		t.Errorf("admin GET after leaving hub = %s (err %v), want spoke + empty name", body, err)
	}
	resp = e.do(t, "GET", "/api/federation/role", "", alice)
	body = bodyString(t, resp)
	if err := json.Unmarshal([]byte(body), &fed); err != nil || fed.Role != "spoke" ||
		fed.FedName != "" {
		t.Errorf("role endpoint after leaving hub = %s (err %v), want spoke + empty name", body, err)
	}

	// The name change is audited: public UI text, not secret like the hub
	// token (which must never appear in the trail).
	resp = e.do(t, "GET", "/api/admin/audit?category=federation", "", admin)
	body = bodyString(t, resp)
	var trail struct {
		Entries []struct {
			Action string `json:"action"`
			Detail string `json:"detail"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &trail); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, en := range trail.Entries {
		if en.Action == "federation.update" && strings.Contains(en.Detail, `fed_name="My Federation"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit entry recorded the name change: %s", body)
	}
	if strings.Contains(body, "hub_token") {
		t.Errorf("audit trail carries a token field: %s", body)
	}
}

// Ticket #90: a spoke is savable with ZERO hubs (standby spoke — the role
// first, connections afterwards), and role=hub is not savable without a
// federation name. The status endpoints must stay honest in the standby
// state: role spoke, no live connection, empty connection list.
func TestStandbySpokeAndRequiredFedName(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	alice := userToken(t, e, "alice")

	put := func(body string) (int, string) {
		resp := e.do(t, "PUT", "/api/admin/federation", body, admin)
		return resp.StatusCode, bodyString(t, resp)
	}

	// Hub without a name — missing and whitespace-only — is a 400 with the
	// store's honest phrase (no compatibility hedging, ticket #90).
	for _, body := range []string{`{"role":"hub"}`, `{"role":"hub","fed_name":""}`, `{"role":"hub","fed_name":"   "}`} {
		code, out := put(body)
		if code != http.StatusBadRequest || !strings.Contains(out, "federation name") {
			t.Errorf("PUT %s = %d %s, want 400 naming the federation name", body, code, out)
		}
	}

	// Standby spoke: the role alone, no hub_url, no connections. 200.
	if code, out := put(`{"role":"spoke"}`); code != http.StatusOK {
		t.Fatalf("standby spoke PUT = %d %s, want 200", code, out)
	}

	// The settings read is honest: spoke, no live channel, and the legacy
	// dial triple empty (nothing was ever dialed from).
	code, body := put(`{"role":"spoke"}`)
	if code != http.StatusOK {
		t.Fatalf("re-PUT spoke = %d %s", code, body)
	}
	var st struct {
		Role   string `json:"role"`
		HubURL string `json:"hub_url"`
		Spoke  *struct {
			Connected bool `json:"connected"`
		} `json:"spoke"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if st.Role != "spoke" || st.HubURL != "" || st.Spoke == nil || st.Spoke.Connected {
		t.Errorf("standby spoke status = %s, want spoke / no dial config / not connected", body)
	}

	// The connection list is honestly empty — the standby state, not an error.
	resp := e.do(t, "GET", "/api/admin/federation/connections", "", admin)
	body = bodyString(t, resp)
	if resp.StatusCode != http.StatusOK || body != "[]\n" && body != "[]" {
		t.Errorf("standby connections = %d %s, want 200 []", resp.StatusCode, body)
	}

	// The public role endpoint (the topbar chip's source) says spoke too.
	resp = e.do(t, "GET", "/api/federation/role", "", alice)
	body = bodyString(t, resp)
	if !strings.Contains(body, `"role":"spoke"`) {
		t.Errorf("role endpoint = %s, want spoke", body)
	}

	// Adding a connection afterwards works — the standby spoke is not a
	// dead end; the list is the only path the UI uses.
	resp = e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"Later hub","hub_url":"https://hub.example.fi","fed_token":"fed-abc"}`, admin)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("connection after standby spoke = %d %s, want 201", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/federation/connections", "", admin)
	body = bodyString(t, resp)
	if !strings.Contains(body, "Later hub") {
		t.Errorf("connections after add = %s", body)
	}
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(apiWaitTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestSpokeStatusAndPeerOnline(t *testing.T) {
	hub := newTestEnv(t, http.NotFoundHandler())
	hadmin := login(t, hub)
	sp := newTestEnv(t, http.NotFoundHandler())
	sadmin := login(t, sp)

	_, token := createPeer(t, hub, hadmin, "home")
	setFedRole(t, hub, hadmin, "hub", "", "", "")
	setFedRole(t, sp, sadmin, "spoke", hub.srv.URL, token, pinOf(hub))

	type spokeBranch struct {
		Connected  bool   `json:"connected"`
		HubName    string `json:"hub_name"`
		HubVersion string `json:"hub_version"`
	}
	readSpoke := func() *spokeBranch {
		resp := sp.do(t, "GET", "/api/admin/federation", "", sadmin)
		defer resp.Body.Close()
		var st struct {
			Spoke *spokeBranch `json:"spoke"`
		}
		json.NewDecoder(resp.Body).Decode(&st)
		return st.Spoke
	}
	readOnline := func() bool {
		resp := hub.do(t, "GET", "/api/admin/peers", "", hadmin)
		defer resp.Body.Close()
		var list struct {
			Peers []struct {
				Name   string `json:"name"`
				Online bool   `json:"online"`
			} `json:"peers"`
		}
		json.NewDecoder(resp.Body).Decode(&list)
		for _, p := range list.Peers {
			if p.Name == "home" {
				return p.Online
			}
		}
		return false
	}

	// Connect: the spoke branch flips to connected and carries the hub's
	// hello_ack identity (default manager version is "dev").
	waitFor(t, "spoke channel connected", func() bool {
		s := readSpoke()
		return s != nil && s.Connected
	})
	if s := readSpoke(); s.HubName == "" || s.HubVersion != "dev" {
		t.Errorf("hub identity = %+v, want hello_ack name + version \"dev\"", s)
	}
	// The hub stamps the same channel onto the peer row.
	waitFor(t, "peer online stamp", readOnline)

	// Disable the peer: the kick drops the channel, and both stamps flip
	// back (the spoke's reconnect attempts are refused 403 while disabled).
	pid := peerIDByName(t, hub, hadmin, "home")
	if resp := hub.do(t, "PATCH", "/api/admin/peers/"+strconv.FormatInt(pid, 10),
		`{"enabled":false}`, hadmin); resp.StatusCode != http.StatusOK {
		t.Fatalf("disable = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	waitFor(t, "spoke branch flips to disconnected", func() bool {
		s := readSpoke()
		return s != nil && !s.Connected && s.HubName == ""
	})
	waitFor(t, "peer online stamp clears", func() bool { return !readOnline() })
}

// peerIDByName finds a peer's id through the admin list (tests create
// peers by name).
func peerIDByName(t *testing.T, e *testEnv, admin, name string) int64 {
	t.Helper()
	resp := e.do(t, "GET", "/api/admin/peers", "", admin)
	defer resp.Body.Close()
	var list struct {
		Peers []store.Peer `json:"peers"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	for _, p := range list.Peers {
		if p.Name == name {
			return p.ID
		}
	}
	t.Fatalf("peer %q not found", name)
	return 0
}

// Hub-connection list (ticket #24): the fed- token is shown exactly once —
// on create — and never echoed by any read or update path (rows carry
// token_set instead). The endpoints are admin-only, and the audit trail
// records every edit WITHOUT the secret.
func TestHubConnectionTokenDiscipline(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")

	// Non-admin is refused across the whole surface.
	if resp := e.do(t, "GET", "/api/admin/federation/connections", "", alice); resp.StatusCode != http.StatusForbidden {
		bodyString(t, resp)
		t.Errorf("alice list = %d, want 403", resp.StatusCode)
	}
	if resp := e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"x","hub_url":"https://h.example.fi","fed_token":"fed-x"}`, alice); resp.StatusCode != http.StatusForbidden {
		bodyString(t, resp)
		t.Errorf("alice create = %d, want 403", resp.StatusCode)
	}

	// Create: 201, token_set is true, and the response does NOT echo the secret
	// back (#110): the spoke already holds the token it pasted in, so returning
	// it is needless exposure — defense in depth keeps it out of the payload.
	resp := e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"main","hub_url":"https://h1.example.fi","fed_token":"fed-secret1"}`, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d, want 201", resp.StatusCode)
	}
	createBody := bodyString(t, resp)
	if strings.Contains(createBody, "fed-secret1") || strings.Contains(createBody, `"fed_token"`) {
		t.Errorf("create response must not echo the secret: %s", createBody)
	}
	var created struct {
		Connection store.HubConnection `json:"connection"`
	}
	if err := json.Unmarshal([]byte(createBody), &created); err != nil {
		t.Fatal(err)
	}
	if !created.Connection.TokenSet || created.Connection.Label != "main" {
		t.Errorf("created row = %+v, want token_set on label main", created.Connection)
	}
	id := created.Connection.ID

	// List: the row is there, the secret is not.
	resp = e.do(t, "GET", "/api/admin/federation/connections", "", tok)
	body := bodyString(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(body, `"label":"main"`) {
		t.Fatalf("list = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "fed-secret1") || strings.Contains(body, `"fed_token"`) ||
		strings.Contains(body, `"token"`) {
		t.Errorf("list leaked a token field: %s", body)
	}
	if !strings.Contains(body, `"token_set":true`) {
		t.Errorf("list must report token_set: %s", body)
	}

	// PATCH without fed_token keeps the stored secret (still token_set) and
	// still never echoes it.
	resp = e.do(t, "PATCH", pathf("/api/admin/federation/connections/%d", id),
		`{"label":"renamed"}`, tok)
	body = bodyString(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(body, `"label":"renamed"`) {
		t.Fatalf("patch = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "fed-secret1") || !strings.Contains(body, `"token_set":true`) {
		t.Errorf("patch must keep the secret unshown: %s", body)
	}

	// Audit: create + update recorded, neither detail carrying the secret.
	entries, n, err := store.QueryAudit(context.Background(), e.db, store.AuditFilter{Q: "hubconn"})
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("audit rows for hubconn = %d, want >= 2", n)
	}
	var sawCreate, sawUpdate bool
	for _, en := range entries {
		if strings.Contains(en.Detail, "fed-secret1") {
			t.Errorf("audit entry %v carries the token", en)
		}
		switch en.Action {
		case "hubconn.create":
			sawCreate = true
		case "hubconn.update":
			sawUpdate = true
		}
	}
	if !sawCreate || !sawUpdate {
		t.Errorf("audit actions = %+v, want create and update", entries)
	}

	// Delete: 204, row gone, delete audited.
	if resp := e.do(t, "DELETE", pathf("/api/admin/federation/connections/%d", id), "", tok); resp.StatusCode != http.StatusNoContent {
		bodyString(t, resp)
		t.Errorf("delete = %d, want 204", resp.StatusCode)
	}
	resp = e.do(t, "GET", "/api/admin/federation/connections", "", tok)
	body = bodyString(t, resp)
	if strings.Contains(body, "renamed") {
		t.Errorf("connection survived delete: %s", body)
	}
}

// blockNextReload arms the failure injection both degraded-reload tests use:
// a synthetic row whose purge DELETE aborts (trigger), plus a role flip
// behind the manager's back so the next Reload takes the purge path. The
// ghost URL is deliberately NOT the connection's own synthetic backend, so
// a later ConnRemoved purge still succeeds.
func blockNextReload(t *testing.T, e *testEnv) {
	t.Helper()
	ghost := "hub://c999"
	if _, err := e.db.Exec(`INSERT INTO backends(name,base_url,created_at)
		VALUES('ghost', ?, '2026-01-01T00:00:00Z')`, ghost); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`CREATE TRIGGER block_purge BEFORE DELETE ON backends
		WHEN old.base_url = '` + ghost + `'
		BEGIN SELECT RAISE(ABORT, 'boom: purge blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE settings SET value='standalone' WHERE key='federation_role'`); err != nil {
		t.Fatal(err)
	}
}

// Finding 9 (MED), reshaped by #110: a failed live reload after a COMMITTED
// create must not turn into a 500 — the row is stored and the degraded
// reconcile rides as a warning beside it. The response no longer carries the
// token (#110: the spoke already holds the secret it pasted in), so the
// invariant is now "201 + connection + warning, and the secret stays out".
func TestHubConnCreateSurvivesReloadFailure(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-x"}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("spoke PUT = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	blockNextReload(t, e)
	resp := e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"second","hub_url":"https://h2.example.fi","fed_token":"fed-2"}`, tok)
	body := bodyString(t, resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create with failing reload = %d %s, want 201 + warning", resp.StatusCode, body)
	}
	if !strings.Contains(body, "warning") {
		t.Errorf("no degraded-reload warning beside the payload: %s", body)
	}
	// #110: even on the degraded path the secret is never echoed back.
	if strings.Contains(body, "fed-2") || strings.Contains(body, `"fed_token"`) {
		t.Errorf("create must not echo the secret even when the reload fails: %s", body)
	}
}

// Finding 8 (MED): deleting a connection must purge its materialized rows
// even when the live reload fails — the rows are orphaned either way, and
// skipping the purge on the 500 left them routable-but-dead until restart.
func TestHubConnDeletePurgesDespiteReloadFailure(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-x"}`, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("spoke PUT = %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	id, ok := store.PrimaryHubConnectionID(e.db)
	if !ok {
		t.Fatal("primary connection missing after the spoke PUT")
	}
	// Stand-in materialized rows for THAT connection: its synthetic backend
	// plus a model on it (what a live hub frame would have left behind).
	res, err := e.db.Exec(`INSERT INTO backends(name,base_url,created_at)
		VALUES('mat', '` + store.HubBackendURL(id) + `', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	bid, _ := res.LastInsertId()
	if _, err := e.db.Exec(`INSERT INTO models(backend_id,upstream_model,name,busy_threshold_pct)
		VALUES(?, 'up', 'matmodel', 80)`, bid); err != nil {
		t.Fatal(err)
	}
	blockNextReload(t, e)
	resp := e.do(t, "DELETE", "/api/admin/federation/connections/"+strconv.FormatInt(id, 10), "", tok)
	bodyString(t, resp) // the reconcile failure is honestly a 500...
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("delete with failing reload = %d, want 500", resp.StatusCode)
	}
	// ...but the purge must have run anyway: connection row gone, and the
	// materialized rows with it.
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM hub_connections WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("connection row survived the delete: %d", n)
	}
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM backends WHERE base_url=?`,
		store.HubBackendURL(id)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("materialized backend survived the failed-reload delete (routable-but-dead): %d rows", n)
	}
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM models WHERE name='matmodel'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("materialized model survived the failed-reload delete: %d rows", n)
	}
}
