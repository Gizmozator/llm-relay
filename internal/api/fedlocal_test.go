// The fairness Local column on the API surface (ticket #29): the new `local`
// field on both stats endpoints (admin + personal, hub + spoke), and the
// display-only HARD RULE — the served/consumed ledger is byte-identical
// with and without local traffic present.
package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// usersJSON re-marshals a decoded raw JSON array so two captures compare
// byte-for-byte after key-order normalisation (both come from the same
// encoder, but decoding through `any` keeps the pin honest against any
// field-order drift in the handler).
func usersJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("raw = %s: %v", raw, err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFedStatsLocalColumn(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	aliceTok := userToken(t, e, "alice")
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var aliceID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	var adminID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	// admin hosts a backend alice spends on (ledger traffic), and alice
	// hosts one she spends on herself (Local-column traffic).
	adminBE, err := store.CreateBackendWithOwner(e.db, "admin-gpu", "http://admin-gpu:8080", "", &adminID)
	if err != nil {
		t.Fatal(err)
	}
	mAdmin, err := store.CreateModel(e.db, adminBE.ID, "admin-model", "am")
	if err != nil {
		t.Fatal(err)
	}
	aliceBE, err := store.CreateBackendWithOwner(e.db, "alice-gpu", "http://alice-gpu:8080", "", &aliceID)
	if err != nil {
		t.Fatal(err)
	}
	mAlice, err := store.CreateModel(e.db, aliceBE.ID, "alice-model", "al")
	if err != nil {
		t.Fatal(err)
	}

	// Ledger traffic first: alice on admin's hardware (cross-user).
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mAdmin.ID,
		Prompt: 10, Completion: 5, CostTotal: 100})
	var before struct {
		Users json.RawMessage `json:"users"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &before); code != 200 {
		t.Fatalf("admin stats hub = %d", code)
	}

	// Now local traffic appears: alice self-use on her OWN backend — the
	// set FedUserTotals deliberately excludes from the net.
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mAlice.ID,
		Prompt: 100, Completion: 20, CostTotal: 300})

	var hub struct {
		Role  string          `json:"role"`
		Users json.RawMessage `json:"users"`
		Local []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &hub); code != 200 {
		t.Fatalf("admin stats hub = %d", code)
	}
	// HARD RULE pin: the ledger is byte-identical with and without the
	// self-use traffic — served/consumed (and thus net) never move.
	if usersJSON(t, hub.Users) != usersJSON(t, before.Users) {
		t.Errorf("ledger moved when local traffic appeared:\nbefore: %s\nafter:  %s",
			before.Users, hub.Users)
	}
	// The ledger really does carry the cross-user pair (the pin above is
	// not passing on an empty table).
	if usersJSON(t, hub.Users) == "[]" {
		t.Fatalf("hub users empty — seed did not reach the ledger")
	}
	// local carries alice's self-use, admin none.
	if len(hub.Local) != 1 || hub.Local[0].User != "alice" ||
		hub.Local[0].UserID != aliceID || hub.Local[0].Counts.Prompt != 100 ||
		hub.Local[0].Counts.Completion != 20 {
		t.Errorf("hub local = %+v, want alice 100p/20c", hub.Local)
	}

	// ---- hub personal: scoped to the caller
	var mine struct {
		Totals json.RawMessage `json:"totals"`
		Local  []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/federation/stats", aliceTok, &mine); code != 200 {
		t.Fatalf("alice stats = %d", code)
	}
	if len(mine.Local) != 1 || mine.Local[0].Counts.Prompt != 100 {
		t.Errorf("alice personal local = %+v, want her self-use entry", mine.Local)
	}
	// The admin's personal view must not see alice's local usage.
	var adminMine struct {
		Local []fedLocalJSON `json:"local"`
	}
	if code := getJSON(t, e, "/api/federation/stats", tok, &adminMine); code != 200 {
		t.Fatalf("admin personal = %d", code)
	}
	if len(adminMine.Local) != 0 {
		t.Errorf("admin personal local = %+v, want empty (scoped)", adminMine.Local)
	}

	// ---- spoke: local = usage on this box's own engines, synthetic excluded
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-abc"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("spoke PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	hubBe, err := store.CreateBackend(e.db, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mHub, err := store.CreateModel(e.db, hubBe.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}
	// alice spends on a hub-hosted model: ledger material (consumed), NOT
	// local on a spoke.
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mHub.ID, Prompt: 500})

	var spoke struct {
		Users json.RawMessage `json:"users"`
		Local []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &spoke); code != 200 {
		t.Fatalf("admin stats spoke = %d", code)
	}
	// alice's spoke local = her usage on this box's own engines: self-use
	// (100p) + her cross-user spend on admin's engine (10p) = 110p. The
	// hub-model spending (500p, synthetic backend) must not enter the
	// column, and admin (no usage of their own) has no entry.
	if len(spoke.Local) != 1 || spoke.Local[0].User != "alice" ||
		spoke.Local[0].Counts.Prompt != 110 {
		t.Errorf("spoke local = %+v, want alice 110p (own engines, synthetic excluded)", spoke.Local)
	}
	// HARD RULE on the spoke shape too: another self-use row must not move
	// the spoke ledger (alice consumed + Federation mirror).
	spokeBefore := usersJSON(t, spoke.Users)
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mAlice.ID, Prompt: 77})
	var spoke2 struct {
		Users json.RawMessage `json:"users"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &spoke2); code != 200 {
		t.Fatalf("admin stats spoke 2 = %d", code)
	}
	if usersJSON(t, spoke2.Users) != spokeBefore {
		t.Errorf("spoke ledger moved when local traffic appeared:\nbefore: %s\nafter:  %s",
			spokeBefore, spoke2.Users)
	}
}
