// #227 C.112: the admin and self-service backend doors accepted
// user:pass@host base_urls — urlRe matches them, checkUserBackendURL looks at
// Hostname() only — so the credential persisted verbatim and echoed into the
// admin list view AND the audit trail (backend.create/update detail = the
// raw URL). The chosen posture is REJECT (matching the hub-dial rule #71 and
// peering's userinfo pin), never strip-and-persist, and the refusal must not
// echo the credential back.
package api_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	urlvalUser = "probeuser"
	urlvalPass = "probeSecret1"
	urlvalHost = "gpu.example.invalid"
)

// assertNoLeak fails if the raw body carries the credential anywhere.
func assertNoLeak(t *testing.T, what string, resp *http.Response) {
	t.Helper()
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), urlvalUser) || strings.Contains(string(body), urlvalPass) {
		t.Fatalf("%s: credential echoed in response body: %s", what, body)
	}
}

func urlvalUserinfoURL() string {
	return "http://" + urlvalUser + ":" + urlvalPass + "@" + urlvalHost + ":8080/v1"
}

func TestAdminBackendURLRejectsUserinfo(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	admin := login(t, e)

	// Create door: pre-fix this returned 201 and stored the credential.
	resp := e.do(t, "POST", "/api/admin/backends",
		`{"name":"gpu","base_url":"`+urlvalUserinfoURL()+`"}`, admin)
	if resp.StatusCode != http.StatusBadRequest {
		assertNoLeak(t, "create refused-status", resp)
		t.Fatalf("create with userinfo base_url: status = %d, want 400", resp.StatusCode)
	}
	assertNoLeak(t, "create refusal", resp)

	// Update door: an honest backend first, then the credential re-point.
	// The id comes from the create response, not a guess (the refused create
	// above must not have consumed one — but why assume).
	resp = e.do(t, "POST", "/api/admin/backends",
		`{"name":"gpu-ok","base_url":"http://`+urlvalHost+`:8080"}`, admin)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("control create: status = %d, want 201", resp.StatusCode)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	ubDecode(t, resp, &created)
	if created.ID == 0 {
		t.Fatal("control create returned no id")
	}
	resp = e.do(t, "PATCH", fmt.Sprintf("/api/admin/backends/%d", created.ID),
		`{"base_url":"`+urlvalUserinfoURL()+`"}`, admin)
	if resp.StatusCode != http.StatusBadRequest {
		assertNoLeak(t, "update refused-status", resp)
		t.Fatalf("update with userinfo base_url: status = %d, want 400", resp.StatusCode)
	}
	assertNoLeak(t, "update refusal", resp)

	// Nothing carrying the credential landed in the list view or the audit.
	resp = e.do(t, "GET", "/api/admin/backends", "", admin)
	assertNoLeak(t, "backend list", resp)
	resp = e.do(t, "GET", "/api/admin/audit", "", admin)
	assertNoLeak(t, "audit log", resp)
}

func TestUserBackendSelfServiceRejectsUserinfo(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	// allow-private ON skips the SSRF resolver check entirely — pre-fix that
	// was the only door left open for a credential URL to persist through.
	ubSet(t, e, "user_backends_allow_private", "1")
	tok, _ := ubUser(t, e, "alice")

	resp := e.do(t, "POST", "/api/backends",
		`{"name":"mine","base_url":"`+urlvalUserinfoURL()+`"}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		assertNoLeak(t, "self-service refused-status", resp)
		t.Fatalf("self-service create with userinfo base_url: status = %d, want 400", resp.StatusCode)
	}
	assertNoLeak(t, "self-service refusal", resp)

	resp = e.do(t, "GET", "/api/backends", "", tok)
	assertNoLeak(t, "self-service list", resp)
	admin := login(t, e)
	resp = e.do(t, "GET", "/api/admin/audit", "", admin)
	assertNoLeak(t, "audit log", resp)
}
