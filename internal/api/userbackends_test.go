// Self-service backends API tests (ticket #35): toggle-off byte-identity,
// owner isolation (404, no existence leak), the probe/sync flow, field
// refusals, the SSRF table, the per-user cap and the creation rate limit,
// and the audit trail.
package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// ubUpstream is the fake engine: /health + /v1/models, the shape Probe reads.
func ubUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"9.9.9"}`))
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"model-a"},{"id":"model-b"}]}`))
		default:
			http.NotFound(w, r)
		}
	})
}

func ubSet(t *testing.T, e *testEnv, key, val string) {
	t.Helper()
	if err := store.SetSetting(e.db, key, val); err != nil {
		t.Fatal(err)
	}
}

func ubOn(t *testing.T, e *testEnv) {
	t.Helper()
	ubSet(t, e, "user_backends", "1")
}

// ubUser mints a plain user + JWT (the Auth wrapper re-reads the live row;
// a fresh token with no password-change stamp passes cleanly).
func ubUser(t *testing.T, e *testEnv, name string) (string, int64) {
	t.Helper()
	hash, err := auth.HashPassword("userpass1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(e.db, name, "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := auth.SignToken(e.api.JWTSecret, u.ID, u.Role, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok, u.ID
}

func ubDecode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

// assertSpa404 checks the response is byte-for-byte what the SPA fallback
// (http.NotFound on an /api/ path) returns today — the toggle-off contract.
func assertSpa404(t *testing.T, resp *http.Response, what string) {
	t.Helper()
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 404 {
		t.Fatalf("%s: status = %d, want 404", what, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("%s: content-type = %q", what, ct)
	}
	if string(body) != "404 page not found\n" {
		t.Errorf("%s: body = %q, want the plain NotFound body", what, body)
	}
}

// --- acceptance: toggle off → no user route responds, byte-for-byte today's

func TestUserBackendsToggleOff(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	tok, _ := ubUser(t, e, "alice")
	admin := login(t, e)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/backends"},
		{"POST", "/api/backends"},
		{"GET", "/api/backends/1"},
		{"PATCH", "/api/backends/1"},
		{"DELETE", "/api/backends/1"},
		{"POST", "/api/backends/1/probe"},
		{"POST", "/api/backends/1/models"},
	} {
		resp := e.do(t, tc.method, tc.path, `{}`, tok)
		assertSpa404(t, resp, tc.method+" "+tc.path)
	}
	// Unauthenticated too: today /api/backends is an unknown path — the SPA
	// 404, not a 401 — and the disabled feature must not introduce one.
	resp := e.do(t, "GET", "/api/backends", "", "")
	assertSpa404(t, resp, "unauth GET /api/backends")

	// The settings pair carries the toggle (default off) and the PUT flips
	// it, audited.
	resp = e.do(t, "GET", "/api/admin/settings", "", admin)
	var s struct {
		Currency                 string `json:"currency"`
		UserBackends             bool   `json:"user_backends"`
		UserBackendsAllowPrivate bool   `json:"user_backends_allow_private"`
	}
	ubDecode(t, resp, &s)
	if s.UserBackends || s.UserBackendsAllowPrivate {
		t.Fatalf("defaults must be off: %+v", s)
	}
	resp = e.do(t, "PUT", "/api/admin/settings", `{"currency":"EUR","user_backends":true}`, admin)
	ubDecode(t, resp, &s)
	if !s.UserBackends {
		t.Fatalf("PUT did not flip the toggle: %+v", s)
	}
	// Audited with the acting admin and the new value.
	resp = e.do(t, "GET", "/api/admin/audit?category=settings", "", admin)
	var ap struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	ubDecode(t, resp, &ap)
	found := false
	for _, en := range ap.Entries {
		if strings.Contains(en.Detail, "user_backends=true") && en.Actor == "admin" {
			found = true
		}
	}
	if !found {
		t.Errorf("settings.update audit with user_backends=true not found: %+v", ap.Entries)
	}
	// Now the surface answers (auth required).
	if resp := e.do(t, "GET", "/api/backends", "", tok); resp.StatusCode != 200 {
		t.Fatalf("after toggle on: status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

// --- acceptance: create → owner auto-set; isolation; probe/sync; PATCH fields

func TestUserBackendsSelfService(t *testing.T) {
	up := httptest.NewServer(ubUpstream())
	defer up.Close()
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, aliceID := ubUser(t, e, "alice")
	bob, _ := ubUser(t, e, "bob")
	admin := login(t, e)

	// Create: owner auto-assigned to the caller, key never echoed.
	resp := e.do(t, "POST", "/api/backends", `{"name":"gpu1","base_url":"`+up.URL+`","api_key":"sk-secret"}`, alice)
	if resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("create = %d: %s", resp.StatusCode, b)
	}
	var b store.Backend
	ubDecode(t, resp, &b)
	if b.ID == 0 || b.OwnerUserID == nil || *b.OwnerUserID != aliceID {
		t.Fatalf("owner not auto-set: %+v", b)
	}
	if !b.HasKey || strings.Contains(fmt.Sprint(b), "sk-secret") {
		t.Errorf("has_key must be true and the key never echoed: %+v", b)
	}

	// Visible to its owner and to admins; invisible to another user.
	resp = e.do(t, "GET", "/api/backends", "", alice)
	var list struct {
		Backends []store.Backend `json:"backends"`
	}
	ubDecode(t, resp, &list)
	if len(list.Backends) != 1 || list.Backends[0].ID != b.ID {
		t.Fatalf("alice list = %+v", list.Backends)
	}
	resp = e.do(t, "GET", "/api/backends", "", bob)
	var blist struct {
		Backends []store.Backend `json:"backends"`
	}
	ubDecode(t, resp, &blist)
	if len(blist.Backends) != 0 {
		t.Fatalf("bob must see nothing: %+v", blist.Backends)
	}
	resp = e.do(t, "GET", "/api/admin/backends", "", admin)
	var alist struct {
		Backends []struct {
			ID          int64  `json:"id"`
			OwnerUserID *int64 `json:"owner_user_id"`
			Online      bool   `json:"online"`
		} `json:"backends"`
	}
	ubDecode(t, resp, &alist)
	if len(alist.Backends) != 1 || alist.Backends[0].OwnerUserID == nil || *alist.Backends[0].OwnerUserID != aliceID {
		t.Fatalf("admin view must show the row owned by alice: %+v", alist.Backends)
	}

	// Another user's GET/PATCH/DELETE/probe/models → 404 (no existence leak).
	idPath := pathf("/api/backends/%d", b.ID)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", idPath, ""},
		{"PATCH", idPath, `{"name":"stolen"}`},
		{"DELETE", idPath, ""},
		{"POST", idPath + "/probe", ""},
		{"POST", idPath + "/models", `{"model_ids":["model-a"]}`},
	} {
		resp := e.do(t, tc.method, tc.path, tc.body, bob)
		if resp.StatusCode != 404 {
			resp.Body.Close()
			t.Errorf("bob %s %s = %d, want 404", tc.method, tc.path, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// Unknown id for the owner: same 404 shape.
	if resp := e.do(t, "GET", "/api/backends/99999", "", alice); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("missing id = %d, want 404", resp.StatusCode)
	}

	// PATCH own: name / enabled / api_key round-trip.
	resp = e.do(t, "PATCH", idPath, `{"name":"gpu1-renamed","enabled":false}`, alice)
	var pb store.Backend
	ubDecode(t, resp, &pb)
	if resp.StatusCode != 200 || pb.Name != "gpu1-renamed" || pb.Enabled {
		t.Fatalf("own PATCH = %d %+v", resp.StatusCode, pb)
	}
	// Owner/drain fields are refused outright (mentioned = 400).
	for _, body := range []string{`{"owner_user_id":1}`, `{"draining":true}`, `{"name":"x","draining":false}`} {
		resp := e.do(t, "PATCH", idPath, body, alice)
		if resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("PATCH %s = %d, want 400", body, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}

	// Probe (own): ok, discovery PROPOSES only — the catalog stays empty.
	resp = e.do(t, "POST", idPath+"/probe", "", alice)
	var pr struct {
		OK      bool   `json:"ok"`
		Version string `json:"server_version"`
		Models  []struct {
			ID        string `json:"id"`
			InCatalog bool   `json:"in_catalog"`
		} `json:"models"`
	}
	ubDecode(t, resp, &pr)
	if resp.StatusCode != 200 || !pr.OK || pr.Version != "9.9.9" || len(pr.Models) != 2 {
		t.Fatalf("probe = %d %+v", resp.StatusCode, pr)
	}
	if models, err := store.ListModels(e.db); err != nil || len(models) != 0 {
		t.Fatalf("probe must not auto-add models: %d rows, err %v", len(models), err)
	}

	// Add models (own): the sync completes; a foreign add already 404'd above.
	resp = e.do(t, "POST", idPath+"/models", `{"model_ids":["model-a"]}`, alice)
	var added struct {
		Created []store.Model `json:"created"`
		Skipped []string      `json:"skipped"`
	}
	ubDecode(t, resp, &added)
	if resp.StatusCode != 201 || len(added.Created) != 1 {
		t.Fatalf("add models = %d %+v", resp.StatusCode, added)
	}

	// A foreign DELETE must stay 404 even now that the backend has catalog
	// models: the 409 is only ever the OWNER's answer (the catalog count may
	// never run before the owner guard — it would be an existence oracle).
	if resp := e.do(t, "DELETE", idPath, "", bob); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("bob DELETE with models present = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Delete with catalog models → 409; after the admin removes the model,
	// the owner can delete the backend.
	if resp := e.do(t, "DELETE", idPath, "", alice); resp.StatusCode != 409 {
		resp.Body.Close()
		t.Errorf("delete with models = %d, want 409", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "DELETE", pathf("/api/admin/models/%d", added.Created[0].ID), "", admin); resp.StatusCode != 204 {
		resp.Body.Close()
		t.Fatalf("admin model delete = %d", resp.StatusCode)
	}
	if resp := e.do(t, "DELETE", idPath, "", alice); resp.StatusCode != 204 {
		resp.Body.Close()
		t.Fatalf("own delete = %d, want 204", resp.StatusCode)
	}

	// Every mutation audited with the acting user.
	resp = e.do(t, "GET", "/api/admin/audit?category=backend", "", admin)
	var ap struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	ubDecode(t, resp, &ap)
	want := map[string]bool{"backend.create": false, "backend.update": false, "backend.models.add": false, "backend.delete": false}
	for _, en := range ap.Entries {
		if en.Actor == "alice" {
			want[en.Action] = true
		}
	}
	for action, seen := range want {
		if !seen {
			t.Errorf("audit missing alice's %s: %+v", action, ap.Entries)
		}
	}
}

// --- acceptance: SSRF table

func TestUserBackendsSSRF(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")

	blocked := []struct{ url, why string }{
		{"http://169.254.169.254/latest/meta-data/", "cloud metadata (AWS/GCP)"},
		{"http://169.254.1.1:8080", "link-local v4"},
		{"http://[fe80::1]:8080", "link-local v6"},
		{"http://[::ffff:169.254.169.254]:8080", "v4-mapped metadata"},
		{"http://metadata-not-here.invalid:8080", "unresolvable host"},
	}
	for i, tc := range blocked {
		resp := e.do(t, "POST", "/api/backends", fmt.Sprintf(`{"name":"s%d","base_url":"%s"}`, i, tc.url), alice)
		if resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("%s (%s): create = %d, want 400", tc.url, tc.why, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// Allowed by default: loopback and private ranges (trusted deployments —
	// the user's engine usually IS on localhost or the LAN).
	allowed := []string{"http://127.0.0.1:9/v1", "http://localhost:9", "http://192.168.56.5:8080"}
	for i, u := range allowed {
		resp := e.do(t, "POST", "/api/backends", fmt.Sprintf(`{"name":"ok%d","base_url":"%s"}`, i, u), alice)
		if resp.StatusCode != 201 {
			resp.Body.Close()
			t.Errorf("%s: create = %d, want 201", u, resp.StatusCode)
		} else {
			resp.Body.Close()
		}
	}
	// PATCH of base_url is guarded the same way.
	resp := e.do(t, "POST", "/api/backends", `{"name":"patchme","base_url":"http://127.0.0.1:9"}`, alice)
	var b store.Backend
	ubDecode(t, resp, &b)
	resp = e.do(t, "PATCH", pathf("/api/backends/%d", b.ID), `{"base_url":"http://169.254.169.254"}`, alice)
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("PATCH to metadata = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Admin override honoured: with user_backends_allow_private the same
	// targets are accepted (the flag relaxes exactly this block).
	ubSet(t, e, "user_backends_allow_private", "1")
	resp = e.do(t, "POST", "/api/backends", `{"name":"why","base_url":"http://169.254.169.254"}`, alice)
	if resp.StatusCode != 201 {
		bb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("allow_private create = %d: %s", resp.StatusCode, bb)
	}
	resp.Body.Close()
	resp = e.do(t, "PATCH", pathf("/api/backends/%d", b.ID), `{"base_url":"http://169.254.169.254"}`, alice)
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Errorf("allow_private PATCH = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// --- acceptance: per-user cap + creation rate limit

func TestUserBackendsCapAndRateLimit(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	e.api.UserBackendsMax = 2 // struct-literal override (env USER_BACKENDS_MAX in prod)
	alice, _ := ubUser(t, e, "alice")
	bob, _ := ubUser(t, e, "bob")

	// Cap: two own backends, the third is refused with a clear message;
	// the cap is per user, so bob is unaffected.
	for i := 0; i < 2; i++ {
		resp := e.do(t, "POST", "/api/backends", fmt.Sprintf(`{"name":"c%d","base_url":"http://127.0.0.1:9"}`, i), alice)
		if resp.StatusCode != 201 {
			resp.Body.Close()
			t.Fatalf("create %d = %d", i, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp := e.do(t, "POST", "/api/backends", `{"name":"c3","base_url":"http://127.0.0.1:9"}`, alice)
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("over-cap create = %d, want 400", resp.StatusCode)
	}
	var er struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	ubDecode(t, resp, &er)
	if !strings.Contains(er.Error.Message, "USER_BACKENDS_MAX") {
		t.Errorf("cap message = %q, want it to name USER_BACKENDS_MAX", er.Error.Message)
	}
	if resp := e.do(t, "POST", "/api/backends", `{"name":"b1","base_url":"http://127.0.0.1:9"}`, bob); resp.StatusCode != 201 {
		resp.Body.Close()
		t.Errorf("bob under cap = %d, want 201", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestUserBackendsCreateRateLimit(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	e.api.UserBackendsMax = -1 // unlimited cap: isolate the rate limiter
	alice, _ := ubUser(t, e, "alice")

	// The creation bucket rides the login tier: burst 10. Fire 14 creates —
	// the first 10 pass, the rest get 429 + Retry-After.
	ok, denied := 0, 0
	for i := 0; i < 14; i++ {
		resp := e.do(t, "POST", "/api/backends", fmt.Sprintf(`{"name":"r%d","base_url":"http://127.0.0.1:9"}`, i), alice)
		if resp.StatusCode == 201 {
			ok++
		} else if resp.StatusCode == 429 {
			if resp.Header.Get("Retry-After") == "" {
				t.Errorf("429 without Retry-After")
			}
			denied++
		} else {
			resp.Body.Close()
			t.Fatalf("create %d = %d, want 201 or 429", i, resp.StatusCode)
		}
		resp.Body.Close()
	}
	if ok != 10 || denied != 4 {
		t.Errorf("rate limiter: ok=%d denied=%d, want 10/4 (burst 10)", ok, denied)
	}
}
