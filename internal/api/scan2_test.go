// Regression tests for the scan-2 Go fix batch (api surface): the red-limit
// PUT presence check (#13), the invite sub-second expiry refusal (#14), the
// user_id=0 export guard (#16), the synthetic-backend PATCH guard (#7) and
// the user PATCH catalog guard (#20).
package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// [13] PUT /api/admin/federation/redlimit is a full replacement: an
// omitted "limit" must NOT decode to 0 — 0 is an ACTIVE (the strictest)
// limit, so a body that forgot the field would silently flip the gate from
// off to "every user in the red". It must 400 like an omitted unit/window.
func TestScan2RedLimitPutRequiresLimit(t *testing.T) {
	e := newTestEnv(t, nil)
	resp := e.do(t, "PUT", "/api/admin/federation/redlimit", `{"unit":"eur","window":"30d"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT without limit = %d, want 400", resp.StatusCode)
	}
	// The gate must be untouched: still the documented default (off).
	resp = e.do(t, "GET", "/api/admin/federation/redlimit", "", login(t, e))
	var cfg struct {
		Limit float64 `json:"limit"`
	}
	ubDecode(t, resp, &cfg)
	if cfg.Limit != -1 {
		t.Fatalf("limit after refused PUT = %v, want -1 (off)", cfg.Limit)
	}
	// Present limit still lands.
	resp = e.do(t, "PUT", "/api/admin/federation/redlimit", `{"limit":25,"unit":"eur","window":"30d"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT with limit = %d, want 200", resp.StatusCode)
	}
}

// [14] An expiry inside the current wall second passes a full-precision
// future check but stores second-truncated — already InviteExpired on the
// next read. The check must truncate first and refuse (the comment's own
// "a past expiry is refused rather than minting an already-dead code").
func TestScan2InviteSubSecondExpiryRefused(t *testing.T) {
	e := newTestEnv(t, nil)
	exp := time.Now().UTC().Add(10 * time.Millisecond).Format(time.RFC3339Nano)
	resp := e.do(t, "POST", "/api/admin/invites", `{"label":"tight","expires_at":"`+exp+`"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invite with sub-second expiry = %d, want 400", resp.StatusCode)
	}
}

// [16] user_id=0 is the store's no-filter sentinel: accepting it silently
// widens an admin export to ALL users while looking filtered. Same rule as
// the key_id=0 rejection (#44): a clean 400.
func TestScan2UsageRequestsRejectsZeroUser(t *testing.T) {
	e := newTestEnv(t, nil)
	resp := e.do(t, "GET", "/api/admin/usage/requests?user_id=0", "", login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("user_id=0 = %d, want 400", resp.StatusCode)
	}
	resp = e.do(t, "GET", "/api/admin/usage/requests?user_id=1", "", login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user_id=1 = %d, want 200", resp.StatusCode)
	}
}

// [7] A synthetic (federated) backend's base_url is the channel key: a real
// change must be refused (rewriting it detaches the live channel and
// orphans the row with its models), while the round-trip echo of the
// peer:// value must keep working (it would otherwise trip the urlRe check
// on a name-only edit).
func TestScan2AdminPatchSyntheticBaseURL(t *testing.T) {
	e := newTestEnv(t, nil)
	b, err := store.EnsureSyntheticBackend(e.db, "federation: spoke1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	idPath := pathf("/api/admin/backends/%d", b.ID)
	resp := e.do(t, "PATCH", idPath, `{"base_url":"https://evil.example"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("synthetic base_url rewrite = %d, want 400", resp.StatusCode)
	}
	resp = e.do(t, "PATCH", idPath, `{"base_url":"`+b.BaseURL+`","name":"renamed"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("synthetic base_url echo = %d, want 200", resp.StatusCode)
	}
}

// [20] The delete refuses 409 while catalog models exist ("must not
// silently take the shared catalog down") — the PATCH must carry the same
// guard: disabling the row or repointing its base_url takes everyone's
// shared models offline or reroutes their traffic with none of that
// friction. Name edits and the round-trip echo stay allowed.
func TestScan2UserPatchCatalogGuard(t *testing.T) {
	up := httptest.NewServer(ubUpstream())
	defer up.Close()
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	resp := e.do(t, "POST", "/api/backends", `{"name":"ub","base_url":"`+up.URL+`","api_key":"k"}`, alice)
	var b store.Backend
	ubDecode(t, resp, &b)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", resp.StatusCode)
	}
	idPath := pathf("/api/backends/%d", b.ID)
	resp = e.do(t, "POST", idPath+"/models", `{"model_ids":["model-a"]}`, alice)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add models = %d", resp.StatusCode)
	}

	for _, body := range []string{`{"enabled":false}`, `{"base_url":"http://127.0.0.1:9"}`} {
		resp = e.do(t, "PATCH", idPath, body, alice)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("PATCH %s with catalog models = %d, want 409", body, resp.StatusCode)
		}
	}
	resp = e.do(t, "PATCH", idPath, `{"name":"renamed"}`, alice)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("name-only PATCH = %d, want 200", resp.StatusCode)
	}
	// Echoing the stored base_url unchanged is not a repoint: allowed.
	resp = e.do(t, "PATCH", idPath, `{"base_url":"`+b.BaseURL+`"}`, alice)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("base_url echo = %d, want 200", resp.StatusCode)
	}
}

// [ocr 2] The audit-before-echo fix records the EFFECTIVE persisted state,
// not the raw body: the store drops fed_name for every non-hub role (the
// UI keeps the name input filled when the role select moves off hub and the
// PUT echoes it back), and hub_url is only persisted for the spoke role.
// The trail must not claim a fed_name that was just cleared.
func TestScan2FederationAuditRecordsEffectiveState(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := login(t, e)
	resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"standalone","fed_name":"My Federation","hub_url":"https://old.example"}`, admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT standalone = %d, want 200", resp.StatusCode)
	}
	entries, n, err := store.QueryAudit(context.Background(), e.db, store.AuditFilter{Q: "federation.update"})
	if err != nil || n == 0 {
		t.Fatalf("audit read: n=%d err=%v", n, err)
	}
	var detail string
	for _, en := range entries {
		if en.Action == "federation.update" {
			detail = en.Detail
			break
		}
	}
	if detail == "" {
		t.Fatal("no federation.update audit entry found")
	}
	if strings.Contains(detail, "My Federation") {
		t.Fatalf("audit claims a fed_name the store dropped for a non-hub role: %q", detail)
	}
	if !strings.Contains(detail, `fed_name=""`) || !strings.Contains(detail, `hub_url=""`) {
		t.Fatalf("audit must show the cleared effective values: %q", detail)
	}
	if !strings.Contains(detail, "role=standalone") {
		t.Fatalf("audit lost the role: %q", detail)
	}
}

// [ocr 5] The user_id sentinel rule is one rule across the whole admin
// surface (summary, detail, live drill-down, requests): 0 is the store's
// no-filter sentinel (silently widens to ALL users while looking filtered)
// and a negative matches nothing — both refused at the boundary, exactly
// like key_id.
func TestScan2UserIDSentinelEverywhere(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := login(t, e)
	for _, route := range []string{
		"/api/admin/usage/summary", "/api/admin/usage/detail", "/api/admin/live",
		"/api/admin/usage/requests",
	} {
		for _, bad := range []string{"0", "-3"} {
			resp := e.do(t, "GET", route+"?user_id="+bad, "", admin)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s user_id=%s = %d, want 400", route, bad, resp.StatusCode)
			}
		}
		resp := e.do(t, "GET", route+"?user_id=1", "", admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s user_id=1 = %d, want 200", route, resp.StatusCode)
		}
	}
}

// [ocr 12] An enabled:false ECHO on an already-disabled row is not a
// disable: the admin path has no catalog guard, so "disabled + catalog
// models" is a reachable state, and a full-object PATCH round-trip (rename
// on a row the admin switched off) must not 409 — same round-trip
// tolerance base_url already has.
func TestScan2UserPatchDisabledEchoAllowed(t *testing.T) {
	up := httptest.NewServer(ubUpstream())
	defer up.Close()
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	resp := e.do(t, "POST", "/api/backends", `{"name":"ub","base_url":"`+up.URL+`","api_key":"k"}`, alice)
	var b store.Backend
	ubDecode(t, resp, &b)
	idPath := pathf("/api/backends/%d", b.ID)
	resp = e.do(t, "POST", idPath+"/models", `{"model_ids":["model-a"]}`, alice)
	resp.Body.Close()

	// Admin disables the row (no catalog guard on the admin path).
	resp = e.do(t, "PATCH", pathf("/api/admin/backends/%d", b.ID), `{"enabled":false}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin disable = %d, want 200", resp.StatusCode)
	}
	// Owner round-trips the whole object back: the enabled:false echo must
	// pass (no transition), the rename included.
	resp = e.do(t, "PATCH", idPath, `{"enabled":false,"name":"renamed"}`, alice)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disabled echo PATCH = %d, want 200", resp.StatusCode)
	}
	// A real re-enable→disable transition still 409s.
	resp = e.do(t, "PATCH", pathf("/api/admin/backends/%d", b.ID), `{"enabled":true}`, login(t, e))
	resp.Body.Close()
	resp = e.do(t, "PATCH", idPath, `{"enabled":false}`, alice)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("real disable = %d, want 409", resp.StatusCode)
	}
}

// [ocr 13] The margin fix must not over-reject: an expiry a couple of
// seconds out survives truncation strictly ahead of the current second.
func TestScan2InviteNextSecondAccepted(t *testing.T) {
	e := newTestEnv(t, nil)
	exp := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339)
	resp := e.do(t, "POST", "/api/admin/invites", `{"label":"soon","expires_at":"`+exp+`"}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("invite expiring in 2s = %d, want 201", resp.StatusCode)
	}
}

// [review follow-up] Server-side pin of the web batch's #58: allow_private
// can never be true while the user_backends master is off — whatever a
// stale Settings page sends (master off in this PUT, or already off in the
// store). Silently coerced, never rejected; a stale armed row is cleared
// even when the field is absent.
func TestScan2AllowPrivatePinnedToMaster(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := login(t, e)
	get := func() (master, priv bool) {
		resp := e.do(t, "GET", "/api/admin/settings", "", admin)
		var v struct {
			UserBackends             bool `json:"user_backends"`
			UserBackendsAllowPrivate bool `json:"user_backends_allow_private"`
		}
		ubDecode(t, resp, &v)
		return v.UserBackends, v.UserBackendsAllowPrivate
	}
	put := func(body string) {
		resp := e.do(t, "PUT", "/api/admin/settings", body, admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s = %d, want 200 (silent coercion)", body, resp.StatusCode)
		}
	}
	// Master off (the default) + allow_private true → stored false.
	put(`{"currency":"eur","user_backends_allow_private":true}`)
	if m, p := get(); m || p {
		t.Fatalf("master=%v priv=%v, want priv forced false while master is off", m, p)
	}
	// The honest pair: master on + allow_private true → stored true.
	put(`{"currency":"eur","user_backends":true,"user_backends_allow_private":true}`)
	if m, p := get(); !m || !p {
		t.Fatalf("master=%v priv=%v, want both true when master is on", m, p)
	}
	// Master turned off IN this PUT: the sent true is coerced.
	put(`{"currency":"eur","user_backends":false,"user_backends_allow_private":true}`)
	if m, p := get(); m || p {
		t.Fatalf("master=%v priv=%v, want priv coerced (master off in this PUT)", m, p)
	}
	// A stale armed row clears even when the field is absent.
	put(`{"currency":"eur","user_backends":true,"user_backends_allow_private":true}`)
	put(`{"currency":"eur","user_backends":false}`)
	if m, p := get(); m || p {
		t.Fatalf("master=%v priv=%v, want the stale armed row cleared", m, p)
	}
	// Master on + field absent → the stored flag is left alone (tri-state
	// of the PUT preserved for the honest shapes).
	put(`{"currency":"eur","user_backends":true,"user_backends_allow_private":true}`)
	put(`{"currency":"eur"}`)
	if m, p := get(); !m || !p {
		t.Fatalf("master=%v priv=%v, want the pair untouched when both fields are absent", m, p)
	}
}
