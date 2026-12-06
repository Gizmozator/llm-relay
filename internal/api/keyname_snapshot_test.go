// API-level pin for #152/#153: once the key row is gone (purged, or deleted with
// its account), every surface that names a key — the History/requests rows, the
// by-key rollup and the CSV export — must still name the key it was metered
// under, and all three must agree with each other.
package api_test

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

type snapGroupPage struct {
	Groups []struct {
		Key      string `json:"key"`
		Requests int64  `json:"requests"`
	} `json:"groups"`
}

func decodeSnapGroups(t *testing.T, resp *http.Response) map[string]int64 {
	t.Helper()
	defer resp.Body.Close()
	var d snapGroupPage
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	out := map[string]int64{}
	for _, g := range d.Groups {
		out[g.Key] = g.Requests
	}
	return out
}

// snapKeyGone: alice with two keys and rows on both, then every api_keys row
// removed underneath the ledger — the end state of both a key purge (#152) and
// an account delete (#153).
func snapKeyGone(t *testing.T, e *testEnv, admin string) (aliceID int64, aliceTok string) {
	t.Helper()
	aliceID = seedHistoryUser(t, e, admin, "alice")
	laptop, err := store.CreateKey(e.db, aliceID, "laptop", "hash-l", "sk-lap")
	if err != nil {
		t.Fatal(err)
	}
	phone, err := store.CreateKey(e.db, aliceID, "phone", "hash-p", "sk-pho")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(ts string, keyID int64, keyName, model string) {
		insertReq(t, e, &store.UsageEvent{TS: ts, UserID: aliceID, KeyID: keyID, KeyName: keyName,
			Endpoint: "chat", ModelRequ: model, Prompt: 1, CostTotal: 1, Status: 200})
	}
	seed("2026-11-20T10:00:00Z", laptop.ID, "laptop", "m1")
	seed("2026-11-21T10:00:00Z", laptop.ID, "laptop", "m1")
	seed("2026-11-22T10:00:00Z", phone.ID, "phone", "m2")
	if _, err := e.db.Exec(`DELETE FROM api_keys WHERE user_id=?`, aliceID); err != nil {
		t.Fatal(err)
	}
	return aliceID, loginAs(t, e, "alice", "pass123456")
}

func TestUsageKeyNameSurvivesKeyRemoval(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	_, alice := snapKeyGone(t, e, admin)

	// 1. The row list (History feed): every row still names its key.
	page := decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+histRange, "", alice))
	if page.Total != 3 || len(page.Rows) != 3 {
		t.Fatalf("requests = %d/%d, want 3/3", page.Total, len(page.Rows))
	}
	fromRows := map[string]int64{}
	for _, r := range page.Rows {
		if r.KeyName == "" {
			t.Errorf("row %s lost its key name (key_local=%v)", r.TS, r.KeyLocal)
		}
		if r.KeyName == "(deleted key)" {
			t.Errorf("row %s renders the deleted-key marker", r.TS)
		}
		fromRows[r.KeyName]++
	}
	want := map[string]int64{"laptop": 2, "phone": 1}
	for name, n := range want {
		if fromRows[name] != n {
			t.Errorf("requests rows naming %q = %d, want %d (all: %v)", name, fromRows[name], n, fromRows)
		}
	}

	// 2. The by-key rollup agrees with the row list (same names, same counts).
	if got := decodeSnapGroups(t, e.do(t, "GET", "/api/usage/summary?"+histRange+"&group_by=key", "", alice)); len(got) != 2 ||
		got["laptop"] != 2 || got["phone"] != 1 {
		t.Errorf("by-key groups = %v, want laptop 2 / phone 1", got)
	}

	// 3. The CSV export agrees too (it shares the row SELECT, so a drift here
	// would mean the export grew its own name lookup).
	resp := e.do(t, "GET", "/api/usage/requests/export?"+histRange, "", alice)
	defer resp.Body.Close()
	records, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil {
		t.Fatalf("csv parse: %v", err)
	}
	if len(records) != 4 {
		t.Fatalf("csv rows = %d, want header + 3", len(records))
	}
	fromCsv := map[string]int64{}
	for _, rec := range records[1:] {
		fromCsv[rec[2]]++
	}
	for name, n := range want {
		if fromCsv[name] != n {
			t.Errorf("csv key_name cell %q = %d, want %d (all: %v)", name, fromCsv[name], n, fromCsv)
		}
	}
}
