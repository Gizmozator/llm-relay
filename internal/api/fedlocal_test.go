// The fairness OWN and Local columns on the API surface (ticket #29 as the
// `local` field; #56 renamed it to `own` and gave `local` to the real Local
// — server-owned capacity the ledger exempts). Pins both stats endpoints
// (admin + personal, hub + spoke) and the display-only HARD RULE — the
// served/consumed ledger is byte-identical with and without own-hardware or
// server-owned traffic present.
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
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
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
	// admin hosts a backend alice spends on (ledger traffic), alice hosts
	// one she spends on herself (OWN-column traffic), and the relay itself
	// hosts one with NO owner (Local-column traffic, #56).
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
	serverBE, err := store.CreateBackend(e.db, "relay-gpu", "http://relay-gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mServer, err := store.CreateModel(e.db, serverBE.ID, "relay-model", "srv")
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

	// Now own-hardware traffic: alice self-use on her OWN backend — the set
	// FedUserTotals deliberately excludes from the net.
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mAlice.ID,
		Prompt: 100, Completion: 20, CostTotal: 300})
	// And server-owned traffic: alice on the relay's own unowned backend —
	// free inside the family, the ledger never books it (#47).
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mServer.ID,
		Prompt: 50, Completion: 8, CostTotal: 150})

	var hub struct {
		Role  string          `json:"role"`
		Users json.RawMessage `json:"users"`
		Own   []fedLocalJSON  `json:"own"`
		Local []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &hub); code != 200 {
		t.Fatalf("admin stats hub = %d", code)
	}
	// HARD RULE pin: the ledger is byte-identical with and without the
	// self-use and server-owned traffic — served/consumed (and thus net)
	// never move.
	if usersJSON(t, hub.Users) != usersJSON(t, before.Users) {
		t.Errorf("ledger moved when own/server-owned traffic appeared:\nbefore: %s\nafter:  %s",
			before.Users, hub.Users)
	}
	// The ledger really does carry the cross-user pair (the pin above is
	// not passing on an empty table).
	if usersJSON(t, hub.Users) == "[]" {
		t.Fatalf("hub users empty — seed did not reach the ledger")
	}
	// own carries alice's self-use, admin none.
	if len(hub.Own) != 1 || hub.Own[0].User != "alice" ||
		hub.Own[0].UserID != aliceID || hub.Own[0].Counts.Prompt != 100 ||
		hub.Own[0].Counts.Completion != 20 {
		t.Errorf("hub own = %+v, want alice 100p/20c", hub.Own)
	}
	// local carries alice's server-owned consumption, and NOTHING else —
	// the self-use row must not leak in (the two columns are disjoint).
	if len(hub.Local) != 1 || hub.Local[0].User != "alice" ||
		hub.Local[0].UserID != aliceID || hub.Local[0].Counts.Prompt != 50 ||
		hub.Local[0].Counts.Completion != 8 {
		t.Errorf("hub local = %+v, want alice 50p/8c (server-owned only)", hub.Local)
	}

	// ---- hub personal: scoped to the caller
	var mine struct {
		Totals json.RawMessage `json:"totals"`
		Own    []fedLocalJSON  `json:"own"`
		Local  []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/federation/stats", aliceTok, &mine); code != 200 {
		t.Fatalf("alice stats = %d", code)
	}
	if len(mine.Own) != 1 || mine.Own[0].Counts.Prompt != 100 {
		t.Errorf("alice personal own = %+v, want her self-use entry", mine.Own)
	}
	if len(mine.Local) != 1 || mine.Local[0].Counts.Prompt != 50 {
		t.Errorf("alice personal local = %+v, want her server-owned entry", mine.Local)
	}
	// The admin's personal view must not see alice's own or local usage.
	var adminMine struct {
		Own   []fedLocalJSON `json:"own"`
		Local []fedLocalJSON `json:"local"`
	}
	if code := getJSON(t, e, "/api/federation/stats", tok, &adminMine); code != 200 {
		t.Fatalf("admin personal = %d", code)
	}
	if len(adminMine.Own) != 0 || len(adminMine.Local) != 0 {
		t.Errorf("admin personal own/local = %+v/%+v, want empty (scoped)", adminMine.Own, adminMine.Local)
	}

	// ---- spoke: own = usage on this box's own engines, synthetic excluded;
	// local = the hub's server-owned (family-free) capacity the ledger skips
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
	mHubSrv, err := store.CreateModel(e.db, hubBe.ID, "hub-srv", "srvshared")
	if err != nil {
		t.Fatal(err)
	}
	// The materialized server-owned flag (#47): normally written by
	// materialization from the catalog frame; set it directly here.
	if _, err := e.db.Exec(`UPDATE models SET server_owned=1 WHERE id=?`, mHubSrv.ID); err != nil {
		t.Fatal(err)
	}
	// alice spends on a hub-hosted model: ledger material (consumed), NOT
	// local on a spoke.
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mHub.ID, Prompt: 500})

	var spoke struct {
		Users json.RawMessage `json:"users"`
		Own   []fedLocalJSON  `json:"own"`
		Local []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &spoke); code != 200 {
		t.Fatalf("admin stats spoke = %d", code)
	}
	// alice's spoke own = her usage on this box's own engines: self-use
	// (100p) + her cross-user spend on admin's engine (10p) + the relay's
	// own unowned engine (50p — box capacity either way) = 160p. The
	// hub-model spending (500p + the server-owned row below, synthetic
	// backends) must not enter the column, and admin (no usage of their
	// own) has no entry.
	if len(spoke.Own) != 1 || spoke.Own[0].User != "alice" ||
		spoke.Own[0].Counts.Prompt != 160 {
		t.Errorf("spoke own = %+v, want alice 160p (own engines, synthetic excluded)", spoke.Own)
	}
	// The spoke's Local column is the HUB's server-owned capacity, not the
	// hub:// rows that bill normally: nothing flagged has been consumed yet.
	if len(spoke.Local) != 0 {
		t.Errorf("spoke local = %+v, want empty (no server-owned consumption yet)", spoke.Local)
	}
	// HARD RULE on the spoke shape too: another self-use row must not move
	// the spoke ledger (alice consumed + Federation mirror).
	spokeBefore := usersJSON(t, spoke.Users)
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mAlice.ID, Prompt: 77})
	// And the server-owned hub row must not move it either (#47 exemption)
	// — while the Local column must now see exactly that row.
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mHubSrv.ID, Prompt: 60})
	var spoke2 struct {
		Users json.RawMessage `json:"users"`
		Local []fedLocalJSON  `json:"local"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &spoke2); code != 200 {
		t.Fatalf("admin stats spoke 2 = %d", code)
	}
	if usersJSON(t, spoke2.Users) != spokeBefore {
		t.Errorf("spoke ledger moved when own/server-owned traffic appeared:\nbefore: %s\nafter:  %s",
			spokeBefore, spoke2.Users)
	}
	if len(spoke2.Local) != 1 || spoke2.Local[0].User != "alice" ||
		spoke2.Local[0].Counts.Prompt != 60 {
		t.Errorf("spoke local = %+v, want alice 60p (hub server-owned row)", spoke2.Local)
	}
}
