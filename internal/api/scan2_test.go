// Regression tests for the scan-2 Go fix batch (api surface): the red-limit
// PUT presence check (#13), the invite sub-second expiry refusal (#14), the
// user_id=0 export guard (#16), the synthetic-backend PATCH guard (#7) and
// the user PATCH catalog guard (#20).
package api_test

import (
	"net/http"
	"net/http/httptest"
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
