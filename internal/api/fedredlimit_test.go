// API-level tests for the fairness red-limit surface (ticket #26): the
// audited settings pair and the per-user override on the user PATCH.
package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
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

// The exempt override (#58): the explicit fed_red_exempt flag stores the
// negative sentinel, the audit names the state, and every legacy spelling
// of the other two states keeps working unchanged.
func TestUserFedRedExemptAPI(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	resp := e.do(t, "POST", "/api/admin/users",
		`{"username":"carol","password":"carolpass1","role":"user"}`, tok)
	if resp.StatusCode != 201 {
		t.Fatalf("create status %d", resp.StatusCode)
	}
	var u struct {
		ID          int64    `json:"id"`
		FedRedLimit *float64 `json:"fed_red_limit"`
	}
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	id := strconv.FormatInt(u.ID, 10)
	patch := func(body string) *http.Response {
		r := e.do(t, "PATCH", "/api/admin/users/"+id, body, tok)
		u.FedRedLimit = nil
		json.NewDecoder(r.Body).Decode(&u)
		r.Body.Close()
		return r
	}
	// Safe formatting for failure lines: a Fatalf that dereferences the
	// nil it just detected would panic instead of reporting (#58 mutation
	// run proved this is not hypothetical).
	deref := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return strconv.FormatFloat(*p, 'g', -1, 64)
	}

	// Set exempt: the response carries the stored sentinel back.
	if r := patch(`{"fed_red_exempt":true}`); r.StatusCode != 200 {
		t.Fatalf("set exempt → %d, want 200", r.StatusCode)
	}
	if u.FedRedLimit == nil || *u.FedRedLimit != -1 {
		t.Fatalf("override after exempt = %s, want -1 (sentinel)", deref(u.FedRedLimit))
	}
	// The audit line reads the STATE, never the raw sentinel.
	resp = e.do(t, "GET", "/api/admin/audit?q=fed_red_limit%3Dexempt", "", tok)
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Detail string `json:"detail"`
		} `json:"entries"`
		Total int `json:"total"`
	}
	json.NewDecoder(resp.Body).Decode(&audit)
	resp.Body.Close()
	if audit.Total == 0 || audit.Entries[0].Action != "user.update" {
		t.Fatalf("audit entries for exempt = %+v", audit.Entries)
	}
	if !strings.Contains(audit.Entries[0].Detail, "fed_red_limit=exempt") {
		t.Fatalf("audit detail = %q, want fed_red_limit=exempt", audit.Entries[0].Detail)
	}
	if strings.Contains(audit.Entries[0].Detail, "-1") {
		t.Fatalf("audit detail leaks the sentinel: %q", audit.Entries[0].Detail)
	}

	// Exempt and an explicit limit in one PATCH is a contradiction → 400,
	// and the stored exempt survives untouched.
	resp = e.do(t, "PATCH", "/api/admin/users/"+id, `{"fed_red_exempt":true,"fed_red_limit":5}`, tok)
	if resp.StatusCode != 400 {
		t.Errorf("exempt+limit → %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	patch(`{}`)
	if u.FedRedLimit == nil || *u.FedRedLimit != -1 {
		t.Fatalf("rejected PATCH changed the override: %s", deref(u.FedRedLimit))
	}

	// exempt=false clears back to inherit (same landing spot as the legacy
	// negative fed_red_limit), audited as inherit.
	if r := patch(`{"fed_red_exempt":false}`); r.StatusCode != 200 {
		t.Fatalf("clear exempt → %d, want 200", r.StatusCode)
	}
	if u.FedRedLimit != nil {
		t.Fatalf("override after clear = %v, want null (inherit)", *u.FedRedLimit)
	}
	resp = e.do(t, "GET", "/api/admin/audit?q=fed_red_limit%3Dinherit", "", tok)
	json.NewDecoder(resp.Body).Decode(&audit)
	resp.Body.Close()
	if audit.Total == 0 || !strings.Contains(audit.Entries[0].Detail, "fed_red_limit=inherit") {
		t.Fatalf("audit entries for inherit = %+v", audit.Entries)
	}

	// exempt=false over an explicit limit also lands on inherit.
	patch(`{"fed_red_limit":7}`)
	if u.FedRedLimit == nil || *u.FedRedLimit != 7 {
		t.Fatalf("set limit 7 → %s", deref(u.FedRedLimit))
	}
	patch(`{"fed_red_exempt":false}`)
	if u.FedRedLimit != nil {
		t.Fatalf("exempt=false over a limit → %v, want null", *u.FedRedLimit)
	}

	// Invalid values are still rejected (the exempt flag changed nothing).
	for _, bad := range []string{`{"fed_red_limit":1e13}`, `{"fed_red_limit":-3,"fed_red_exempt":true}`} {
		resp := e.do(t, "PATCH", "/api/admin/users/"+id, bad, tok)
		if resp.StatusCode != 400 {
			t.Errorf("PATCH %s → %d, want 400", bad, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

// #292: the admin red-limit handlers await the settings read on the
// request's OWN context — a departed admin must not cost a pooled
// connection. Pre-fix the read took a bare *sql.DB and could not be
// cancelled: with the pool wedged, the handler parked forever (the
// hung-handler wait class this ticket's adjudication covers). Post-fix
// the cancelled request ctx stops the read at once (database/sql honors
// ctx during conn acquisition) and the handler answers its error path.
//
// The second arm is a source needle over BOTH call sites, disclosed as
// shape-by-necessity: the PUT's own write (deliberately untouched — it is
// a tx form outside the sweep's patterns and outside this ticket's
// sanctioned outcomes) would wedge on the same pool before the echo read
// is ever reached, so the echo site cannot be driven behaviourally
// through a wedged pool. The needle fails closed on either site drifting
// back to a bare or Background read.
func TestAdminRedLimitHandlersHonourCancelledRequest(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())

	// Wedge the pool: one connection, held open by a tx — any read that
	// cannot be cancelled parks on it forever.
	e.db.SetMaxOpenConns(1)
	tx, err := e.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tx.Rollback()
		e.db.SetMaxOpenConns(4)
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // departed before the handler began

	// Needle first so BOTH arms fail visibly on a pre-fix tree: the
	// behavioural arm below ends the test when it hangs.
	b, err := os.ReadFile("fedredlimit.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "store.GetFedRedLimitConfig(r.Context(), s.DB)"); n != 2 {
		t.Errorf("red-limit call sites passing the request ctx = %d, want 2 — a site left on a bare or Background read parks a departed admin's connection (#292)", n)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/admin/federation/redlimit", nil)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{}, 1)
	go func() {
		e.api.AdminGetFedRedLimit(w, req, &auth.Claims{})
		done <- struct{}{}
	}()
	select {
	case <-done:
		if resp := w.Result(); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("cancelled GET = %d, want 500 — the read failed on the cancelled ctx and the handler said so", resp.StatusCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AdminGetFedRedLimit hung on a cancelled request with the pool wedged — the settings read ignores the request ctx (#292)")
	}
}
