// User model settings API tests (ticket #36): the model-side companion of
// #35. Toggle-off byte-identity, owner isolation (uniform 404, no existence
// leak — including for INVALID bodies on foreign rows), the platform-field
// refusals (name / alias / bench / backend_id / group), the #33 fast-pass
// invariants and the #21 share pair through the user route, and the audit
// trail with the acting user as actor.
package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"llm-relay/internal/store"
)

// umModel seeds one owned backend + one synced model for the caller and
// returns the model row.
func umModel(t *testing.T, e *testEnv, token, name string) store.Model {
	t.Helper()
	resp := e.do(t, "POST", "/api/backends", fmt.Sprintf(`{"name":%q,"base_url":"http://127.0.0.1:9"}`, name), token)
	if resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("backend create = %d: %s", resp.StatusCode, b)
	}
	var b store.Backend
	ubDecode(t, resp, &b)
	resp = e.do(t, "POST", pathf("/api/backends/%d/models", b.ID), `{"model_ids":["model-a"]}`, token)
	if resp.StatusCode != 201 {
		bb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("model add = %d: %s", resp.StatusCode, bb)
	}
	var added struct {
		Created []store.Model `json:"created"`
	}
	ubDecode(t, resp, &added)
	if len(added.Created) != 1 {
		t.Fatalf("model add created %d rows", len(added.Created))
	}
	return added.Created[0]
}

// --- acceptance: toggle off → the user model routes do not exist, byte-for-byte

func TestUserModelsToggleOff(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	tok, _ := ubUser(t, e, "alice")

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/models/mine"},
		{"PATCH", "/api/models/1"},
		{"GET", "/api/users"},
	} {
		resp := e.do(t, tc.method, tc.path, `{}`, tok)
		assertSpa404(t, resp, tc.method+" "+tc.path)
	}
	// Unauthenticated too: the disabled feature must not introduce a 401.
	resp := e.do(t, "GET", "/api/models/mine", "", "")
	assertSpa404(t, resp, "unauth GET /api/models/mine")

	// On: the surface answers (and the admin GET /api/models is untouched).
	ubOn(t, e)
	if resp := e.do(t, "GET", "/api/models/mine", "", tok); resp.StatusCode != 200 {
		t.Fatalf("after toggle on: status = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- acceptance: own-backend models only; the allowed field set; audit actor

func TestUserModelsSelfService(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	bob, bobID := ubUser(t, e, "bob")
	admin := login(t, e)

	m := umModel(t, e, alice, "gpu1")
	idPath := pathf("/api/models/%d", m.ID)

	// List: alice sees exactly her one model; bob sees none.
	var list struct {
		Models []store.Model `json:"models"`
	}
	resp := e.do(t, "GET", "/api/models/mine", "", alice)
	ubDecode(t, resp, &list)
	if len(list.Models) != 1 || list.Models[0].ID != m.ID {
		t.Fatalf("alice list = %+v", list.Models)
	}
	resp = e.do(t, "GET", "/api/models/mine", "", bob)
	var blist struct {
		Models []store.Model `json:"models"`
	}
	ubDecode(t, resp, &blist)
	if len(blist.Models) != 0 {
		t.Fatalf("bob must see nothing: %+v", blist.Models)
	}

	// PATCH own: the allowed field set round-trips.
	resp = e.do(t, "PATCH", idPath, `{"price_in":100,"price_out":200,"context_length":8192,"enabled":false,"visibility":"internal"}`, alice)
	var pm store.Model
	ubDecode(t, resp, &pm)
	if resp.StatusCode != 200 || pm.PriceIn != 100 || pm.PriceOut != 200 ||
		pm.ContextLength != 8192 || pm.Enabled || pm.Visibility != "internal" {
		t.Fatalf("own PATCH = %d %+v", resp.StatusCode, pm)
	}

	// Foreign / missing → uniform 404 on every body shape.
	for _, body := range []string{`{"price_in":1}`, `{"enabled":true}`} {
		if resp := e.do(t, "PATCH", idPath, body, bob); resp.StatusCode != 404 {
			resp.Body.Close()
			t.Errorf("bob PATCH %s = %d, want 404", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	if resp := e.do(t, "PATCH", "/api/models/9999", `{"price_in":1}`, alice); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("missing id = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Anti-oracle: a FOREIGN row with an INVALID body answers 404, not 400 —
	// validation never runs before the owner guard.
	invalid := []string{
		`{"price_in":-5}`,
		`{"busy_threshold_pct":99999}`,
		`{"visibility":"sideways"}`,
		`{"fastpass_mode":"sideways"}`,
		`{"fastpass_schedule":"nope"}`,
		`{"fed_visibility":"sideways"}`,
		`{"fed_user_ids":[1]}`,
		`{"name":"renamed"}`,
		`{"bench_tok_per_s":10}`,
	}
	for _, body := range invalid {
		if resp := e.do(t, "PATCH", idPath, body, bob); resp.StatusCode != 404 {
			resp.Body.Close()
			t.Errorf("bob invalid PATCH %s = %d, want 404", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}

	// Platform fields on an OWN row are refused with 400 when mentioned
	// (never silently dropped): name, bench speeds, backend reassignment,
	// group. (#52: alias left this list — owners set it on their own rows.)
	for _, body := range []string{
		`{"name":"renamed"}`, `{"bench_tok_per_s":10}`,
		`{"bench_pp_tok_per_s":100}`, `{"backend_id":2}`, `{"group":"g1"}`,
		`{"price_in":5,"name":"sneaky"}`,
	} {
		resp := e.do(t, "PATCH", idPath, body, alice)
		if resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("platform field PATCH %s = %d, want 400", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// The sneaky combo wrote nothing: the price stayed at 100.
	if cur, _ := store.ModelByID(e.db, m.ID); cur.PriceIn != 100 {
		t.Errorf("refused patch leaked a field: price_in = %d", cur.PriceIn)
	}

	// #33 fast-pass invariants through the user route.
	if resp := e.do(t, "PATCH", idPath, `{"fastpass_mode":"owner"}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fastpass with no gate = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", idPath, `{"fastpass_mode":"owner","concurrency_limit":2,"fastpass_limit":3}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fastpass_limit > concurrency = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", idPath, `{"fastpass_user_ids":[1]}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fastpass_user_ids without allowlist mode = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", idPath, `{"fastpass_mode":"allowlist","fastpass_user_ids":[9999]}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fastpass unknown user = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp = e.do(t, "PATCH", idPath, `{"fastpass_mode":"owner","concurrency_limit":2,"fastpass_limit":1,"fastpass_schedule":"08:00-16:00"}`, alice)
	var fm store.Model
	ubDecode(t, resp, &fm)
	if resp.StatusCode != 200 || fm.FastpassMode != "owner" || fm.FastpassLimit != 1 ||
		fm.ConcurrencyLimit != 2 || fm.FastpassSchedule != "08:00-16:00" {
		t.Fatalf("valid fastpass PATCH = %d %+v", resp.StatusCode, fm)
	}

	// #21 share pair: allowlist of a real user works; pairing + unknown-user
	// rules match the admin surface.
	if resp := e.do(t, "PATCH", idPath, `{"fed_user_ids":[1]}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fed_user_ids without allowlist = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", idPath, `{"fed_visibility":"allowlist","fed_user_ids":[9999]}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("fed unknown user = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp = e.do(t, "PATCH", idPath, fmt.Sprintf(`{"fed_visibility":"allowlist","fed_user_ids":[%d]}`, bobID), alice)
	var shm store.Model
	ubDecode(t, resp, &shm)
	if resp.StatusCode != 200 || shm.FedVisibility != "allowlist" || len(shm.FedUserIDs) != 1 || shm.FedUserIDs[0] != bobID {
		t.Fatalf("fed share PATCH = %d %+v", resp.StatusCode, shm)
	}

	// GET /api/users: the picker shape — identity only, no admin columns.
	resp = e.do(t, "GET", "/api/users", "", alice)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("users list = %d", resp.StatusCode)
	}
	var ul struct {
		Users []map[string]any `json:"users"`
	}
	if err := json.Unmarshal(raw, &ul); err != nil {
		t.Fatalf("users decode: %v", err)
	}
	if len(ul.Users) != 3 {
		t.Fatalf("users = %v, want alice/bob/admin", ul.Users)
	}
	for _, u := range ul.Users {
		for _, leak := range []string{"role", "price_multiplier", "disabled", "pass_changed_at", "fed_red_limit"} {
			if _, ok := u[leak]; ok {
				t.Errorf("user option leaked admin field %q: %v", leak, u)
			}
		}
	}

	// Every mutation audited with the acting user (not the admin).
	resp = e.do(t, "GET", "/api/admin/audit?category=model", "", admin)
	var ap struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	ubDecode(t, resp, &ap)
	seen := 0
	for _, en := range ap.Entries {
		if en.Action == "model.update" && en.Actor == "alice" {
			seen++
		}
	}
	if seen == 0 {
		t.Errorf("no alice model.update audit entries: %+v", ap.Entries)
	}

	// Admin surface unchanged: an admin still edits user-owned rows freely.
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"busy_threshold_pct":90}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Errorf("admin PATCH of a user-owned model = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- acceptance: materialized rows are invisible/refused on the user surface

func TestUserModelsMaterialized(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, aliceID := ubUser(t, e, "alice")

	// A materialized row even ON a backend owned by alice (the materializer
	// never does this — the store guard excludes synthetic backends anyway).
	fed := newFederatedModelWithOwner(t, e, "peer7", store.PeerBackendURL(7), "shared-model", aliceID)
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", fed.ID), `{"price_in":1}`, alice); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("materialized PATCH = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	var list struct {
		Models []store.Model `json:"models"`
	}
	resp := e.do(t, "GET", "/api/models/mine", "", alice)
	ubDecode(t, resp, &list)
	for _, m := range list.Models {
		if m.ID == fed.ID {
			t.Errorf("materialized row leaked into the user list: %+v", list.Models)
		}
	}
}

// newFederatedModelWithOwner is newFederatedModel with a forced owner on the
// synthetic backend (defence-in-depth probe: even a mis-owned materialized
// row must stay invisible to the user surface).
func newFederatedModelWithOwner(t *testing.T, e *testEnv, backendName, baseURL, modelName string, ownerID int64) *store.Model {
	t.Helper()
	m := newFederatedModel(t, e, backendName, baseURL, modelName)
	be, err := store.BackendByID(e.db, m.BackendID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBackendOwner(e.db, be.ID, &ownerID); err != nil {
		t.Fatal(err)
	}
	return m
}

// --- acceptance: plain validation errors on own rows match the admin rules

func TestUserModelsValidation(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	m := umModel(t, e, alice, "gpu1")
	idPath := pathf("/api/models/%d", m.ID)

	for _, tc := range []struct{ body, why string }{
		{`{"price_in":-1}`, "negative price"},
		{`{"price_cache_read":-1}`, "negative cache price"},
		{`{"context_length":-1}`, "negative context"},
		{`{"concurrency_limit":-1}`, "negative concurrency"},
		{`{"fastpass_limit":-1}`, "negative fastpass limit"},
		{`{"fastpass_slots":-1}`, "negative fastpass slots"},
		{`{"busy_threshold_pct":10001}`, "busy threshold over range"},
		{`{"busy_threshold_pct":-1}`, "busy threshold negative"},
		{`{"visibility":"sideways"}`, "visibility enum"},
		{`{"fed_visibility":"sideways"}`, "fed visibility enum"},
		{`{"fastpass_mode":"sideways"}`, "fastpass mode enum"},
		{`{"fastpass_schedule":"25:00-26:00"}`, "fastpass schedule shape"},
	} {
		resp := e.do(t, "PATCH", idPath, tc.body, alice)
		if resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("%s: PATCH %s = %d, want 400", tc.why, tc.body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// A valid minimal PATCH still lands after the refusals.
	if resp := e.do(t, "PATCH", idPath, `{"price_in":7}`, alice); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Errorf("valid PATCH after refusals = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- the fastpass allowlist pairing round-trips through the user route

func TestUserModelsFastpassAllowlist(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	bob, bobID := ubUser(t, e, "bob")
	_ = bob
	m := umModel(t, e, alice, "gpu1")
	idPath := pathf("/api/models/%d", m.ID)

	// mode=allowlist + a real user list: accepted, stored, and the owner is
	// implicitly first (the list is the extra users).
	resp := e.do(t, "PATCH", idPath, fmt.Sprintf(`{"concurrency_limit":4,"fastpass_mode":"allowlist","fastpass_user_ids":[%d]}`, bobID), alice)
	var fm store.Model
	ubDecode(t, resp, &fm)
	if resp.StatusCode != 200 || fm.FastpassMode != "allowlist" || len(fm.FastpassUserIDs) != 1 || fm.FastpassUserIDs[0] != bobID {
		t.Fatalf("fastpass allowlist PATCH = %d %+v", resp.StatusCode, fm)
	}
	// Moving the mode back to owner clears the stored list (the #33 rule).
	resp = e.do(t, "PATCH", idPath, `{"fastpass_mode":"owner"}`, alice)
	ubDecode(t, resp, &fm)
	if resp.StatusCode != 200 || len(fm.FastpassUserIDs) != 0 {
		t.Fatalf("mode move must clear the list: %d %+v", resp.StatusCode, fm)
	}
}
