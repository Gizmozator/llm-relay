// API-level tests for the fairness red-limit surface (ticket #26): the
// audited settings pair and the per-user override on the user PATCH.
package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

type redLimitView struct {
	Limit  float64 `json:"limit"`
	Unit   string  `json:"unit"`
	Window string  `json:"window"`
}

func TestFedRedLimitSettingsAPI(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// Defaults before anything is stored: off, EUR, rolling 30 days.
	resp := e.do(t, "GET", "/api/admin/federation/redlimit", "", tok)
	if resp.StatusCode != 200 {
		t.Fatalf("GET status %d", resp.StatusCode)
	}
	var got redLimitView
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Limit != -1 || got.Unit != "eur" || got.Window != "30d" {
		t.Fatalf("defaults = %+v, want -1/eur/30d", got)
	}

	// PUT is a full replacement and echoes the stored block back.
	resp = e.do(t, "PUT", "/api/admin/federation/redlimit",
		`{"limit":25,"unit":"tokens","window":"week"}`, tok)
	if resp.StatusCode != 200 {
		t.Fatalf("PUT status %d", resp.StatusCode)
	}
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Limit != 25 || got.Unit != "tokens" || got.Window != "week" {
		t.Fatalf("PUT echo = %+v", got)
	}
	resp = e.do(t, "GET", "/api/admin/federation/redlimit", "", tok)
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Limit != 25 || got.Unit != "tokens" || got.Window != "week" {
		t.Fatalf("GET after PUT = %+v", got)
	}

	// Every write is audited (the settings pair's rule).
	resp = e.do(t, "GET", "/api/admin/audit?q=federation.redlimit", "", tok)
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Detail string `json:"detail"`
		} `json:"entries"`
		Total int `json:"total"`
	}
	json.NewDecoder(resp.Body).Decode(&audit)
	resp.Body.Close()
	if audit.Total == 0 || audit.Entries[0].Action != "federation.redlimit" {
		t.Fatalf("audit entries = %+v", audit.Entries)
	}

	// Validation: each bad field is a 400 with a fixed phrase, and the
	// stored block survives untouched.
	for _, bad := range []string{
		`{"limit":-2,"unit":"eur","window":"30d"}`,
		`{"limit":1,"unit":"usd","window":"30d"}`,
		`{"limit":1,"unit":"eur","window":"14d"}`,
		`{"limit":1,"unit":"eur"}`, // PUT = full replacement: unit+window required
	} {
		resp := e.do(t, "PUT", "/api/admin/federation/redlimit", bad, tok)
		if resp.StatusCode != 400 {
			t.Errorf("PUT %s → %d, want 400", bad, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp = e.do(t, "GET", "/api/admin/federation/redlimit", "", tok)
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Limit != 25 || got.Unit != "tokens" || got.Window != "week" {
		t.Fatalf("stored block changed after rejected PUTs: %+v", got)
	}
}

func TestUserFedRedLimitOverrideAPI(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	resp := e.do(t, "POST", "/api/admin/users",
		`{"username":"alice","password":"alicepass1","role":"user"}`, tok)
	if resp.StatusCode != 201 {
		t.Fatalf("create status %d", resp.StatusCode)
	}
	var u struct {
		ID          int64    `json:"id"`
		FedRedLimit *float64 `json:"fed_red_limit"`
	}
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.FedRedLimit != nil {
		t.Fatalf("new user override = %v, want null (inherit)", *u.FedRedLimit)
	}

	// Set the override; the PATCH response carries it back.
	resp = e.do(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(u.ID, 10), `{"fed_red_limit":5}`, tok)
	if resp.StatusCode != 200 {
		t.Fatalf("patch status %d", resp.StatusCode)
	}
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.FedRedLimit == nil || *u.FedRedLimit != 5 {
		t.Fatalf("override after set = %v, want 5", u.FedRedLimit)
	}
	// Absent field leaves it alone (PATCH semantics).
	resp = e.do(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(u.ID, 10), `{"display_name":"Alice"}`, tok)
	resp.Body.Close()
	resp = e.do(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(u.ID, 10), `{}`, tok)
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.FedRedLimit == nil || *u.FedRedLimit != 5 {
		t.Fatalf("override after unrelated PATCH = %v, want 5", u.FedRedLimit)
	}
	// A negative value clears it back to inherit.
	resp = e.do(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(u.ID, 10), `{"fed_red_limit":-1}`, tok)
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.FedRedLimit != nil {
		t.Fatalf("override after clear = %v, want null", *u.FedRedLimit)
	}
	// Out of range is a 400.
	resp = e.do(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(u.ID, 10), `{"fed_red_limit":1e13}`, tok)
	if resp.StatusCode != 400 {
		t.Errorf("override 1e13 → %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}
