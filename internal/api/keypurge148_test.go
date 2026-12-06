// API-level tests for the key purge endpoint (#148): DELETE /api/keys/{id}
// stays the soft revoke, DELETE /api/keys/{id}/purge removes the row — and
// refuses, with the reason, for a key the usage log still names or that is
// still live. The list beside it must order revoked last and carry the same
// has_usage verdict the guard applies, so the page can show the truth without
// guessing.
package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func keyPath(id int64) string   { return "/api/keys/" + strconv.FormatInt(id, 10) }
func purgePath(id int64) string { return keyPath(id) + "/purge" }

// keyPurgeFixture: alice owns a revoked key that served, a live key that never
// served, and a revoked key that never served; bob owns one revoked unused key.
// Every id is a real api_keys row, and bob's is exactly the shape the purge
// deletes — so his neighbour's attempts fail on ownership, not on state.
type keyPurgeFixture struct {
	alice, bob  string // session tokens
	aliceServed int64  // revoked, has usage rows
	aliceClean  int64  // live, never served
	aliceGone   int64  // revoked, never served — the deletable one
	bobClean    int64  // bob's own, revoked and never served
}

func seedKeyPurge(t *testing.T, e *testEnv, admin string) keyPurgeFixture {
	t.Helper()
	var f keyPurgeFixture
	aliceID := seedHistoryUser(t, e, admin, "alice")
	bobID := seedHistoryUser(t, e, admin, "bob")
	mk := func(user int64, name string) int64 {
		k, err := store.CreateKey(e.db, user, name, "hash-"+name, "sk-"+name)
		if err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	f.aliceServed = mk(aliceID, "served")
	f.aliceClean = mk(aliceID, "clean")
	f.aliceGone = mk(aliceID, "retired")
	f.bobClean = mk(bobID, "bob-clean")
	retire := func(user, key int64) {
		if err := store.RevokeKey(e.db, key, user); err != nil {
			t.Fatal(err)
		}
	}
	retire(aliceID, f.aliceServed)
	retire(aliceID, f.aliceGone)
	retire(bobID, f.bobClean)
	if err := store.InsertUsage(e.db, &store.UsageEvent{
		TS: "2026-12-01T10:00:00Z", UserID: aliceID, KeyID: f.aliceServed,
		Endpoint: "chat", ModelRequ: "m1", Prompt: 4, CostTotal: 2, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	f.alice = loginAs(t, e, "alice", "pass123456")
	f.bob = loginAs(t, e, "bob", "pass123456")
	return f
}

func listKeyNames(t *testing.T, e *testEnv, tok string) []string {
	t.Helper()
	resp := e.do(t, "GET", "/api/keys", "", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("list keys = %d", resp.StatusCode)
	}
	var out struct {
		Keys []store.APIKey `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, k := range out.Keys {
		names = append(names, k.Name+" revoked="+boolWord(k.RevokedAt != nil)+" usage="+boolWord(k.HasUsage))
	}
	return names
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestPurgeKeyEndpoint(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyPurge(t, e, admin)

	// The list: revoked last (in creation order), and the served key marked.
	want := []string{"clean revoked=false usage=false", "served revoked=true usage=true",
		"retired revoked=true usage=false"}
	if got := listKeyNames(t, e, f.alice); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v", got, want)
	}

	// The key that served cannot be deleted — and the answer says why.
	resp := e.do(t, "DELETE", purgePath(f.aliceServed), "", f.alice)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("purge served key = %d, want 409", resp.StatusCode)
	}
	if msg := errMessage(t, resp); !strings.Contains(msg, "usage") {
		t.Errorf("409 message = %q, want it to name the usage history", msg)
	}
	if got := listKeyNames(t, e, f.alice); len(got) != 3 {
		t.Fatalf("refused purge changed the list: %v", got)
	}

	// A live key is refused too, and the message gives the order of operations:
	// revoke first. The page never offers this button on a live row, so the 409
	// is the API's own rule, not a mirror of the UI.
	resp = e.do(t, "DELETE", purgePath(f.aliceClean), "", f.alice)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("purge live key = %d, want 409", resp.StatusCode)
	}
	if msg := errMessage(t, resp); !strings.Contains(msg, "revoke") {
		t.Errorf("409 message = %q, want it to say revoke first", msg)
	}
	if got := listKeyNames(t, e, f.alice); len(got) != 3 {
		t.Fatalf("refused purge of a live key changed the list: %v", got)
	}

	// Revoked and never served: gone for good.
	resp = e.do(t, "DELETE", purgePath(f.aliceGone), "", f.alice)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("purge revoked-unused key = %d, want 204", resp.StatusCode)
	}
	resp.Body.Close()
	if got := listKeyNames(t, e, f.alice); len(got) != 2 {
		t.Fatalf("after purge = %v, want the live and the served key", got)
	}
	// Purging it again is a plain 404 (no second delete, no existence leak).
	if resp := e.do(t, "DELETE", purgePath(f.aliceGone), "", f.alice); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("double purge = %d, want 404", resp.StatusCode)
	}
}

func TestPurgeKeyScoping(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyPurge(t, e, admin)

	// Another user's key id — deletable or not — is a 404, never a 409: the
	// route must not double as a probe for what other accounts hold. bobClean
	// is revoked and unused, so only ownership can stop alice here.
	if resp := e.do(t, "DELETE", purgePath(f.bobClean), "", f.alice); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign clean key = %d, want 404", resp.StatusCode)
	}
	if got := listKeyNames(t, e, f.bob); len(got) != 1 {
		t.Fatalf("alice's refused purge touched bob's row: %v", got)
	}
	if resp := e.do(t, "DELETE", purgePath(f.aliceServed), "", f.bob); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign served key = %d, want 404", resp.StatusCode)
	}
	// No session at all, and a path that is not an id.
	if resp := e.do(t, "DELETE", "/api/keys/1/purge", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated purge = %d, want 401", resp.StatusCode)
	}
	if resp := e.do(t, "DELETE", "/api/keys/nope/purge", "", f.alice); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad id purge = %d, want 400", resp.StatusCode)
	}
}

// The revoke route keeps its meaning: the two endpoints must not be confused,
// so revoking still leaves the row (and its name in the usage history).
func TestRevokeKeyStillSoft(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyPurge(t, e, admin)

	resp := e.do(t, "DELETE", keyPath(f.aliceClean), "", f.alice)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke = %d, want 204", resp.StatusCode)
	}
	resp.Body.Close()
	if got := listKeyNames(t, e, f.alice); len(got) != 3 {
		t.Fatalf("revoke removed the row: %v", got)
	}
}
