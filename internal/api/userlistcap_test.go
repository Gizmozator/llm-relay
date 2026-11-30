// Ticket #73 tests: the fed_user_ids / fastpass_user_ids allowlists are
// capped on save (an oversized list is re-parsed on every later read of the
// row and linearly scanned per proxied request, so the cost is permanent, not
// per-save), the cap is named in the 400, and the batched existence check
// still refuses unknown ids. Both routes that take these lists are covered:
// the admin model PATCH and the self-service model PATCH (#36).
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// userListCap mirrors the server's maxUserListMembers. The cap is part of the
// wire contract (the 400 names it), so the test pins the number rather than
// reaching into the package for it.
const userListCap = 256

// seedUsers creates n users straight through the store (one bcrypt hash for
// all of them — the rows, not the hashing, are what the test needs) and
// returns their ids in creation order.
func seedUsers(t *testing.T, e *testEnv, n int) []int64 {
	t.Helper()
	hash, err := auth.HashPassword("userpass1")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, n)
	for i := range n {
		u, err := store.CreateUser(e.db, fmt.Sprintf("cap-user-%04d", i), "", hash, "user")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, u.ID)
	}
	return ids
}

// idList renders ids as a JSON array body fragment.
func idList(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// ghostIDs returns n ids that belong to no user (well past any row a test
// env creates).
func ghostIDs(n int) []int64 {
	out := make([]int64, 0, n)
	for i := range n {
		out = append(out, int64(9_000_000+i))
	}
	return out
}

// patchModel PATCHes one admin model route and returns the response.
func patchModel(t *testing.T, e *testEnv, modelID int64, body, tok string) *http.Response {
	t.Helper()
	return e.do(t, "PATCH", pathf("/api/admin/models/%d", modelID), body, tok)
}

// assertCap400 checks the response is the cap refusal: 400 whose message
// names the limit (not a generic "too many", not the unknown-user message).
func assertCap400(t *testing.T, resp *http.Response, what string) {
	t.Helper()
	msg := bodyString(t, resp)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(msg, strconv.Itoa(userListCap)) ||
		strings.Contains(msg, "unknown user") {
		t.Errorf("%s = %d %s, want 400 naming the cap %d", what, resp.StatusCode, msg, userListCap)
	}
}

// --- fed_user_ids on the admin route

func TestFedUserIDsCap(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "qwen")
	all := seedUsers(t, e, userListCap)

	// At the cap: accepted, and the whole list lands on the row.
	resp := patchModel(t, e, m.ID,
		`{"fed_visibility":"allowlist","fed_user_ids":[`+idList(all)+`]}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("at-cap PATCH = %d: %s", resp.StatusCode, bodyString(t, resp))
	}
	var got store.Model
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(got.FedUserIDs) != userListCap {
		t.Errorf("at-cap PATCH stored %d ids, want %d", len(got.FedUserIDs), userListCap)
	}

	// One over the cap: refused with the cap named. Every id is real here,
	// so the cap is what bites — not the existence check.
	resp = patchModel(t, e, m.ID,
		`{"fed_visibility":"allowlist","fed_user_ids":[`+idList(append(all, all[0]))+`]}`, tok)
	assertCap400(t, resp, "fed_user_ids at cap+1")

	// The cap is checked BEFORE the existence query: an oversized list of
	// ghosts gets the cap message (and no oversized IN-list is ever built).
	resp = patchModel(t, e, m.ID,
		`{"fed_visibility":"allowlist","fed_user_ids":[`+idList(ghostIDs(userListCap+1))+`]}`, tok)
	assertCap400(t, resp, "oversized ghost fed_user_ids")

	// The batched check still refuses unknown ids, including one ghost
	// hidden among valid ones (a partial match must not slip through).
	resp = patchModel(t, e, m.ID,
		`{"fed_visibility":"allowlist","fed_user_ids":[`+
			idList([]int64{all[0], ghostIDs(1)[0], all[1]})+`]}`, tok)
	msg := bodyString(t, resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(msg, "unknown user") {
		t.Errorf("mixed valid/ghost fed_user_ids = %d %s, want 400 unknown user", resp.StatusCode, msg)
	}

	// And a fully valid list under the cap is still accepted after all that.
	resp = patchModel(t, e, m.ID,
		`{"fed_visibility":"allowlist","fed_user_ids":[`+idList(all[:2])+`]}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("small valid fed_user_ids = %d: %s", resp.StatusCode, bodyString(t, resp))
	}
}

// --- fastpass_user_ids on the admin route

func TestFastpassUserIDsCap(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "qwen")
	all := seedUsers(t, e, userListCap)

	// At the cap: accepted (mode allowlist + a gate, per the #33 invariants).
	resp := patchModel(t, e, m.ID, `{"concurrency_limit":4,"fastpass_mode":"allowlist",`+
		`"fastpass_user_ids":[`+idList(all)+`]}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("at-cap fastpass PATCH = %d: %s", resp.StatusCode, bodyString(t, resp))
	}
	var got store.Model
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(got.FastpassUserIDs) != userListCap {
		t.Errorf("at-cap fastpass PATCH stored %d ids, want %d", len(got.FastpassUserIDs), userListCap)
	}

	resp = patchModel(t, e, m.ID, `{"concurrency_limit":4,"fastpass_mode":"allowlist",`+
		`"fastpass_user_ids":[`+idList(append(all, all[0]))+`]}`, tok)
	assertCap400(t, resp, "fastpass_user_ids at cap+1")

	resp = patchModel(t, e, m.ID, `{"concurrency_limit":4,"fastpass_mode":"allowlist",`+
		`"fastpass_user_ids":[`+idList(ghostIDs(userListCap+1))+`]}`, tok)
	assertCap400(t, resp, "oversized ghost fastpass_user_ids")

	resp = patchModel(t, e, m.ID, `{"concurrency_limit":4,"fastpass_mode":"allowlist",`+
		`"fastpass_user_ids":[`+idList([]int64{all[0], ghostIDs(1)[0]})+`]}`, tok)
	msg := bodyString(t, resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(msg, "unknown user") {
		t.Errorf("mixed valid/ghost fastpass_user_ids = %d %s, want 400 unknown user", resp.StatusCode, msg)
	}
}

// --- the same lists on the self-service route (#36)

func TestUserListCapSelfServiceRoute(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	m := umModel(t, e, alice, "cap-model")
	path := pathf("/api/models/%d", m.ID)

	// Over the cap on either list: 400 naming the cap, same as the admin route.
	resp := e.do(t, "PATCH", path, `{"fed_visibility":"allowlist","fed_user_ids":[`+
		idList(ghostIDs(userListCap+1))+`]}`, alice)
	assertCap400(t, resp, "self-service fed_user_ids oversized")

	resp = e.do(t, "PATCH", path, `{"concurrency_limit":4,"fastpass_mode":"allowlist",`+
		`"fastpass_user_ids":[`+idList(ghostIDs(userListCap+1))+`]}`, alice)
	assertCap400(t, resp, "self-service fastpass_user_ids oversized")

	// At the cap: accepted (the cap is a bound, not a smaller secret limit).
	resp = e.do(t, "PATCH", path, `{"fed_visibility":"allowlist","fed_user_ids":[`+
		idList(seedUsers(t, e, userListCap))+`]}`, alice)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("self-service at-cap fed_user_ids = %d: %s", resp.StatusCode, bodyString(t, resp))
	}
}
