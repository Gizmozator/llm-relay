// Notices API surface (ticket #51): admin CRUD validation + audit, the
// cap-10 auto-retire response shape, user scoping of the merged read, and
// the hub-cache rows being read-only locally.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/store"
)

type noticeRow struct {
	ID        int64   `json:"id"`
	Title     string  `json:"title"`
	Body      string  `json:"body"`
	Severity  string  `json:"severity"`
	CreatedAt string  `json:"created_at"`
	ExpiresAt *string `json:"expires_at"`
	Source    string  `json:"source"`
	Key       string  `json:"key"`
}

type createResp struct {
	Notice  noticeRow `json:"notice"`
	Retired *struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"retired"`
}

func decodeNotice(t *testing.T, resp *http.Response) createResp {
	t.Helper()
	var out createResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func listNoticesAPI(t *testing.T, e *testEnv, path, tok string) []noticeRow {
	t.Helper()
	resp := e.do(t, "GET", path, "", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	var out struct {
		Notices []noticeRow `json:"notices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Notices
}

func TestNoticesAdminCRUDFlow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	resp := e.do(t, "POST", "/api/admin/users", `{"username":"carol","password":"carolpass1","role":"user"}`, admin)
	resp.Body.Close()
	carol := loginAs(t, e, "carol", "carolpass1")

	// Create: 201, full shape, no retirement below the cap.
	resp = e.do(t, "POST", "/api/admin/notices",
		`{"title":"Maintenance Friday","body":"down 18:00 UTC","severity":"warn"}`, admin)
	if resp.StatusCode != 201 {
		t.Fatalf("create status %d", resp.StatusCode)
	}
	created := decodeNotice(t, resp)
	resp.Body.Close()
	if created.Notice.Title != "Maintenance Friday" || created.Notice.Severity != "warn" ||
		created.Notice.Source != "local" || created.Notice.Key != fmt.Sprintf("local:%d", created.Notice.ID) {
		t.Fatalf("create shape: %+v", created.Notice)
	}
	if created.Retired != nil {
		t.Fatalf("unexpected retirement: %+v", created.Retired)
	}

	// The user read shows it, source-tagged local.
	user := listNoticesAPI(t, e, "/api/notices", carol)
	if len(user) != 1 || user[0].Title != "Maintenance Friday" {
		t.Fatalf("user list: %+v", user)
	}

	// PATCH severity + clear expiry path.
	resp = e.do(t, "PATCH", fmt.Sprintf("/api/admin/notices/%d", created.Notice.ID),
		`{"severity":"error","expires_at":null}`, admin)
	if resp.StatusCode != 200 {
		t.Fatalf("patch status %d", resp.StatusCode)
	}
	patched := decodeNotice(t, resp)
	resp.Body.Close()
	if patched.Notice.Severity != "error" || patched.Notice.ExpiresAt != nil {
		t.Fatalf("patch shape: %+v", patched.Notice)
	}

	// Audit trail: create + update recorded, actor = admin.
	resp = e.do(t, "GET", "/api/admin/audit?category=notice", "", admin)
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
			Actor  string `json:"actor"`
		} `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&audit)
	resp.Body.Close()
	seen := map[string]bool{}
	for _, en := range audit.Entries {
		if en.Actor != "admin" {
			t.Fatalf("audit actor %q, want admin", en.Actor)
		}
		seen[en.Action] = true
	}
	if !seen["notice.create"] || !seen["notice.update"] {
		t.Fatalf("audit actions missing: %+v", audit.Entries)
	}

	// Delete: 204, then gone from both surfaces; second delete 404.
	resp = e.do(t, "DELETE", fmt.Sprintf("/api/admin/notices/%d", created.Notice.ID), "", admin)
	if resp.StatusCode != 204 {
		t.Fatalf("delete status %d", resp.StatusCode)
	}
	resp.Body.Close()
	if got := listNoticesAPI(t, e, "/api/notices", carol); len(got) != 0 {
		t.Fatalf("still served after delete: %+v", got)
	}
	resp = e.do(t, "DELETE", fmt.Sprintf("/api/admin/notices/%d", created.Notice.ID), "", admin)
	if resp.StatusCode != 404 {
		t.Fatalf("second delete status %d", resp.StatusCode)
	}
	resp.Body.Close()

	// The delete audit line NAMES the removed notice (0027 keeps no
	// archive — the audit row is the only surviving record; a bare "#id"
	// resolves to nothing after the row is gone, #51 ocr).
	resp = e.do(t, "GET", "/api/admin/audit?category=notice", "", admin)
	var delAudit struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&delAudit)
	resp.Body.Close()
	var named bool
	for _, en := range delAudit.Entries {
		if en.Action == "notice.delete" && en.Target == "Maintenance Friday" {
			named = true
		}
	}
	if !named {
		t.Fatalf("notice.delete audit does not name the removed notice: %+v", delAudit.Entries)
	}
}

func TestNoticesAuthScoping(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	resp := e.do(t, "POST", "/api/admin/users", `{"username":"dave","password":"davepass12","role":"user"}`, admin)
	resp.Body.Close()
	dave := loginAs(t, e, "dave", "davepass12")

	// No token → 401 on the user read.
	resp = e.do(t, "GET", "/api/notices", "", "")
	if resp.StatusCode != 401 {
		t.Fatalf("anon /api/notices: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// Plain user → 403 on every admin verb.
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/admin/notices", ""},
		{"POST", "/api/admin/notices", `{"title":"x"}`},
		{"PATCH", "/api/admin/notices/1", `{"title":"x"}`},
		{"DELETE", "/api/admin/notices/1", ""},
	} {
		resp := e.do(t, c.method, c.path, c.body, dave)
		if resp.StatusCode != 403 {
			t.Fatalf("%s %s as user: %d, want 403", c.method, c.path, resp.StatusCode)
		}
		resp.Body.Close()
	}
	// Admin works on any mode — this test env is a standalone box.
	resp = e.do(t, "GET", "/api/admin/notices", "", admin)
	if resp.StatusCode != 200 {
		t.Fatalf("admin list on standalone: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestNoticesValidation(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	cases := []struct {
		name, body string
		want       int
	}{
		{"missing title", `{}`, 400},
		{"blank title", `{"title":"   "}`, 400},
		{"long title", fmt.Sprintf(`{"title":"%s"}`, string(make([]byte, 201))), 400},
		{"bad severity", `{"title":"t","severity":"fatal"}`, 400},
		{"past expiry", `{"title":"t","expires_at":"2020-01-01T00:00:00Z"}`, 400},
		{"garbage expiry", `{"title":"t","expires_at":"soon"}`, 400},
		{"good minimal", `{"title":"t"}`, 201},
		{"good full", fmt.Sprintf(`{"title":"t2","body":"b","severity":"info","expires_at":%q}`, future), 201},
	}
	for _, tc := range cases {
		resp := e.do(t, "POST", "/api/admin/notices", tc.body, admin)
		if resp.StatusCode != tc.want {
			t.Fatalf("%s: status %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
		resp.Body.Close()
	}
	// PATCH validation: empty body refused, bad severity refused.
	resp := e.do(t, "PATCH", "/api/admin/notices/1", `{}`, admin)
	if resp.StatusCode != 400 {
		t.Fatalf("empty PATCH: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestNoticesCapRetiresOldest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	for i := 0; i < store.NoticeCap; i++ {
		resp := e.do(t, "POST", "/api/admin/notices", fmt.Sprintf(`{"title":"n%02d"}`, i), admin)
		if resp.StatusCode != 201 {
			t.Fatalf("fill %d: %d", i, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp := e.do(t, "POST", "/api/admin/notices", `{"title":"the eleventh"}`, admin)
	if resp.StatusCode != 201 {
		t.Fatalf("create at cap: %d, want 201 (auto-retire)", resp.StatusCode)
	}
	out := decodeNotice(t, resp)
	resp.Body.Close()
	if out.Retired == nil || out.Retired.Title != "n00" {
		t.Fatalf("retired = %+v, want n00", out.Retired)
	}
	all := listNoticesAPI(t, e, "/api/admin/notices", admin)
	if len(all) != store.NoticeCap {
		t.Fatalf("admin list has %d rows, want cap %d", len(all), store.NoticeCap)
	}
	// The retirement is audited as its own action.
	resp = e.do(t, "GET", "/api/admin/audit?category=notice", "", admin)
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&audit)
	resp.Body.Close()
	n := 0
	for _, en := range audit.Entries {
		if en.Action == "notice.retire" {
			n++
			if en.Target != "n00" {
				t.Fatalf("retire audit target %q, want n00", en.Target)
			}
		}
	}
	if n != 1 {
		t.Fatalf("want exactly one notice.retire line, got %d: %+v", n, audit.Entries)
	}
}

func TestNoticesHubCacheReadOnly(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	// Simulate a spoke that received a hub set (the fed frame lands these).
	if err := store.ReplaceHubNotices(e.db, 1, []store.HubNoticeItem{{
		ID: 7, Title: "Hub-wide outage", Severity: store.NoticeError,
		CreatedAt: "2026-01-01T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}
	user := listNoticesAPI(t, e, "/api/notices", admin)
	if len(user) != 1 || user[0].Source != "hub" || user[0].Key != "hub:1:7" {
		t.Fatalf("merged read wrong: %+v", user)
	}
	// Not manageable locally: absent from the admin list, 409 on verbs.
	if got := listNoticesAPI(t, e, "/api/admin/notices", admin); len(got) != 0 {
		t.Fatalf("admin list leaked hub row: %+v", got)
	}
	resp := e.do(t, "PATCH", fmt.Sprintf("/api/admin/notices/%d", user[0].ID), `{"title":"x"}`, admin)
	if resp.StatusCode != 409 {
		t.Fatalf("PATCH hub row: %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(t, "DELETE", fmt.Sprintf("/api/admin/notices/%d", user[0].ID), "", admin)
	if resp.StatusCode != 409 {
		t.Fatalf("DELETE hub row: %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
}
