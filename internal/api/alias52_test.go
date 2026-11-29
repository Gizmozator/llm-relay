// Admin-set aliases over the API (ticket #52): the admin model PATCH grows
// an `alias` field with the collision matrix surfaced as 409s (vs canonical
// name / other alias / non-empty group name / federated name), the owner
// route (#36) gains it for own-backend rows, and a federated row accepts the
// alias as the ONE writable field while every other field stays peer-owned
// (400). Permission matrix: admin edits anything, backend owner edits own
// rows only (foreign rows keep the uniform 404), plain users are 403 on the
// admin route and 404 on foreign user-route rows.
package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// a52Model seeds an admin-owned backend + model and returns the row.
func a52Model(t *testing.T, e *testEnv, name string) store.Model {
	t.Helper()
	b, err := store.CreateBackend(e.db, "b-"+name, "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "up-"+name, name)
	if err != nil {
		t.Fatal(err)
	}
	return *m
}

func a52Patch(t *testing.T, e *testEnv, tok string, id int64, body string) *http.Response {
	t.Helper()
	return e.do(t, "PATCH", pathf("/api/admin/models/%d", id), body, tok)
}

func a52Alias(t *testing.T, e *testEnv, id int64) string {
	t.Helper()
	m, err := store.ModelByID(e.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Alias
}

// --- admin: set / clear / own-name refusal on a local row

func TestAdminAliasSetClear(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	admin := login(t, e)
	m := a52Model(t, e, "canon-one")

	if resp := a52Patch(t, e, admin, m.ID, `{"alias":"nick"}`); resp.StatusCode != 200 {
		b := errMessage(t, resp)
		t.Fatalf("set alias = %d %s", resp.StatusCode, b)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, m.ID); got != "nick" {
		t.Fatalf("alias = %q, want nick", got)
	}
	// Trim happens server-side; whitespace-only clears.
	if resp := a52Patch(t, e, admin, m.ID, `{"alias":"  "}`); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("clear alias = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, m.ID); got != "" {
		t.Fatalf("cleared alias = %q, want empty", got)
	}
	// Alias equal to the row's own canonical name is refused (400, precise).
	resp := a52Patch(t, e, admin, m.ID, `{"alias":"canon-one"}`)
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("alias = own name = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- collision matrix: every arm answers 409 with the alias-specific body

func TestAdminAliasCollisionMatrix(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	admin := login(t, e)
	m := a52Model(t, e, "plain")
	a52Model(t, e, "other-model")           // a plain canonical name to collide with
	a52Model(t, e, "hubslug/owner/fedname") // federated NAME shape, local row
	aliased := a52Model(t, e, "has-alias")
	if resp := a52Patch(t, e, admin, aliased.ID, `{"alias":"taken-alias"}`); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("seed alias: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Non-empty group owns its name.
	member := a52Model(t, e, "member")
	g, err := store.CreateGroup(e.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: member.ID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ alias, why string }{
		{"other-model", "canonical name of another row"},
		{"hubslug/owner/fedname", "federated canonical name"},
		{"taken-alias", "another row's alias"},
		{"pool", "non-empty group name"},
	}
	for _, tc := range cases {
		resp := a52Patch(t, e, admin, m.ID, fmt.Sprintf(`{"alias":%q}`, tc.alias))
		if resp.StatusCode != 409 {
			resp.Body.Close()
			t.Errorf("alias onto %s = %d, want 409", tc.why, resp.StatusCode)
		} else {
			if msg := errMessage(t, resp); msg != "alias already in use" {
				t.Errorf("alias onto %s body = %q", tc.why, msg)
			}
		}
		if got := a52Alias(t, e, m.ID); got != "" {
			t.Errorf("refused alias leaked: %q", got)
		}
	}
}

// --- federated rows: alias-only PATCH is the carve-out; everything else
// keeps the existing freeze (and alias + anything is refused whole)

func TestAdminAliasFederatedCarveOut(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	admin := login(t, e)
	fed := newFederatedModel(t, e, "peer7", store.PeerBackendURL(7), "shared-model")

	// The pre-existing freeze: no body, or any non-alias field.
	for _, body := range []string{`{}`, `{"enabled":false}`, `{"price_in":5}`, `{"fed_visibility":"off"}`} {
		resp := a52Patch(t, e, admin, fed.ID, body)
		if resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("federated PATCH %s = %d, want 400", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// Alias + a peer-owned field: refused whole (the client hears "no" for
	// the field it may not have, and the alias did not sneak through).
	resp := a52Patch(t, e, admin, fed.ID, `{"alias":"nick","enabled":false}`)
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("alias+enabled = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, fed.ID); got != "" {
		t.Fatalf("refused combo leaked alias %q", got)
	}
	// Alias-only: allowed — this is the local admin's own field.
	if resp := a52Patch(t, e, admin, fed.ID, `{"alias":"local-nick"}`); resp.StatusCode != 200 {
		b := errMessage(t, resp)
		t.Fatalf("alias-only on federated row = %d %s", resp.StatusCode, b)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, fed.ID); got != "local-nick" {
		t.Fatalf("federated alias = %q, want local-nick", got)
	}
	// Clearing works the same way.
	if resp := a52Patch(t, e, admin, fed.ID, `{"alias":""}`); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("clear federated alias = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- permission matrix: plain user 403 on the admin route; the owner route
// gives owners alias power on their own rows and keeps the uniform 404 for
// everything else (anti-oracle intact: invalid alias bodies on foreign rows
// still answer 404, never a validation hint).

func TestAdminAliasPermissions(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	admin := login(t, e)
	alice, _ := ubUser(t, e, "alice")
	bob, _ := ubUser(t, e, "bob")

	own := umModel(t, e, alice, "gpu1") // alice's own backend + model
	foreign := a52Model(t, e, "admin-owned")

	// Plain user on the ADMIN route: 403 (role gate, unchanged).
	if resp := a52Patch(t, e, alice, foreign.ID, `{"alias":"nope"}`); resp.StatusCode != 403 {
		resp.Body.Close()
		t.Errorf("plain user admin-route PATCH = %d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Owner route: alice sets the alias on her own row.
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"alias":"my-nick"}`, alice); resp.StatusCode != 200 {
		b := errMessage(t, resp)
		t.Fatalf("owner alias = %d %s", resp.StatusCode, b)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, own.ID); got != "my-nick" {
		t.Fatalf("owner alias = %q, want my-nick", got)
	}
	// bob (plain user, not the backend owner): uniform 404 on every body —
	// including alias bodies and bodies with invalid alias VALUES (the guard
	// runs before validation, so no oracle; a JSON type error is a decode
	// 400 for anyone and is not part of this matrix).
	for _, body := range []string{`{"alias":"steal"}`, `{"alias":"my-nick"}`, `{"alias":"x","price_in":-5}`} {
		resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), body, bob)
		if resp.StatusCode != 404 {
			resp.Body.Close()
			t.Errorf("bob alias PATCH %s = %d, want 404", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// The admin route still edits everything (admin > owner): alice's row.
	// (The alias is globally unique, so this also occupies "admin-over" for
	// the collision checks below.)
	if resp := a52Patch(t, e, admin, own.ID, `{"alias":"admin-over"}`); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("admin alias on owned row = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if got := a52Alias(t, e, own.ID); got != "admin-over" {
		t.Fatalf("admin override = %q", got)
	}
	// Owner route on a materialized row: still the uniform 404 (#36 guard —
	// the alias carve-out is admin-side only).
	fed := newFederatedModel(t, e, "peer8", store.PeerBackendURL(8), "shared-2")
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", fed.ID), `{"alias":"x"}`, alice); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("owner alias on materialized = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Owner alias validation mirrors the admin rules: own-name 400 (the row
	// umModel creates is named model-a), collision 409 — onto a canonical
	// name and onto another row's alias.
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"alias":"model-a"}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("owner alias = own name = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"alias":"admin-owned"}`, alice); resp.StatusCode != 409 {
		resp.Body.Close()
		t.Errorf("owner alias onto a canonical name = %d, want 409", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// …and onto ANOTHER row's alias: park one on the admin-owned model and
	// reach for it from alice's row.
	if resp := a52Patch(t, e, admin, foreign.ID, `{"alias":"admin-nick"}`); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("seed alias on foreign row = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"alias":"admin-nick"}`, alice); resp.StatusCode != 409 {
		resp.Body.Close()
		t.Errorf("owner alias onto another row's alias = %d, want 409", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}
