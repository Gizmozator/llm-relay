// API-level tests for the per-request History endpoints (ticket #27):
// scoping matrix, filters, paging, CSV export content and the 50k cap.
package api_test

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// seedHistoryUser creates a user and returns its id.
func seedHistoryUser(t *testing.T, e *testEnv, admin, name string) int64 {
	t.Helper()
	resp := e.do(t, "POST", "/api/admin/users",
		fmt.Sprintf(`{"username":%q,"password":"pass123456","role":"user"}`, name), admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create %s = %d, want 201", name, resp.StatusCode)
	}
	var users struct {
		Users []store.User `json:"users"`
	}
	resp = e.do(t, "GET", "/api/admin/users", "", admin)
	json.NewDecoder(resp.Body).Decode(&users)
	resp.Body.Close()
	for _, u := range users.Users {
		if u.Username == name {
			return u.ID
		}
	}
	t.Fatalf("user %s not found after create", name)
	return 0
}

func insertReq(t *testing.T, e *testEnv, ev *store.UsageEvent) {
	t.Helper()
	if err := store.InsertUsage(e.db, ev); err != nil {
		t.Fatal(err)
	}
}

type reqPage struct {
	Total int              `json:"total"`
	Rows  []store.UsageRow `json:"rows"`
}

func decodeReqPage(t *testing.T, resp *http.Response) reqPage {
	t.Helper()
	defer resp.Body.Close()
	var d reqPage
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return d
}

// The window the seeded rows live in; passed explicitly so the tests never
// depend on the wall clock (the endpoint's default is "last 30 days").
const histRange = "from=2026-11-01&to=2026-12-31"

// seedTwoUsers: alice has two rows (keys 11/12, models m1/m2, sessions
// sess-a1/sess-a2), bob has one (key 21, model m1, session sess-b1).
func seedTwoUsers(t *testing.T, e *testEnv, admin string) (aliceID, bobID int64, aliceTok string) {
	t.Helper()
	aliceID = seedHistoryUser(t, e, admin, "alice")
	bobID = seedHistoryUser(t, e, admin, "bob")
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-20T10:00:00Z", UserID: aliceID, KeyID: 11,
		Endpoint: "chat", ModelRequ: "m1", SessionID: "sess-a1", Prompt: 10, Completion: 5,
		CostTotal: 7, Status: 200, LatencyMS: 120})
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-21T10:00:00Z", UserID: aliceID, KeyID: 12,
		Endpoint: "completions", ModelRequ: "m2", SessionID: "sess-a2", Prompt: 1,
		CostTotal: 3, Status: 500, Error: "upstream exploded", LatencyMS: 9})
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-22T10:00:00Z", UserID: bobID, KeyID: 21,
		Endpoint: "chat", ModelRequ: "m1", SessionID: "sess-b1", Prompt: 8,
		CostTotal: 5, Status: 200, Estimated: true})
	aliceTok = loginAs(t, e, "alice", "pass123456")
	return aliceID, bobID, aliceTok
}

// The scoping matrix: a user sees ONLY their own rows on the personal
// route (even when asking for someone else), an admin sees everything on
// the admin route and can filter by user — and is still scoped to self on
// the personal route.
func TestUsageRequestsScoping(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	_, bobID, alice := seedTwoUsers(t, e, admin)

	// alice: exactly her two rows, newest first.
	d := decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+histRange, "", alice))
	if d.Total != 2 || len(d.Rows) != 2 {
		t.Fatalf("alice = %d/%d, want 2/2", d.Total, len(d.Rows))
	}
	for _, r := range d.Rows {
		if r.Username != "alice" {
			t.Errorf("alice sees row of user %q", r.Username)
		}
	}
	if d.Rows[0].TS != "2026-11-21T10:00:00Z" {
		t.Errorf("newest-first broken: first row ts = %s", d.Rows[0].TS)
	}

	// alice asking for bob's rows: the user_id param is ignored on the
	// personal route — she still sees only her own.
	d = decodeReqPage(t, e.do(t, "GET",
		fmt.Sprintf("/api/usage/requests?%s&user_id=%d", histRange, bobID), "", alice))
	if d.Total != 2 {
		t.Errorf("alice with user_id=bob = %d rows, want 2 (her own only)", d.Total)
	}
	for _, r := range d.Rows {
		if r.Username != "alice" {
			t.Errorf("leak: alice sees user %q", r.Username)
		}
	}

	// alice cannot reach the admin route at all.
	if resp := e.do(t, "GET", "/api/admin/usage/requests?"+histRange, "", alice); resp.StatusCode != http.StatusForbidden {
		t.Errorf("user on admin requests route = %d, want 403", resp.StatusCode)
	}
	if resp := e.do(t, "GET", "/api/admin/usage/requests/export?"+histRange, "", alice); resp.StatusCode != http.StatusForbidden {
		t.Errorf("user on admin export route = %d, want 403", resp.StatusCode)
	}

	// admin route: all three rows; user_id narrows to one.
	d = decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+histRange, "", admin))
	if d.Total != 3 {
		t.Errorf("admin total = %d, want 3", d.Total)
	}
	d = decodeReqPage(t, e.do(t, "GET",
		fmt.Sprintf("/api/admin/usage/requests?%s&user_id=%d", histRange, bobID), "", admin))
	if d.Total != 1 || len(d.Rows) != 1 || d.Rows[0].Username != "bob" {
		t.Errorf("admin user_id=bob = %+v, want only bob's row", d.Rows)
	}
	if resp := e.do(t, "GET", "/api/admin/usage/requests?"+histRange+"&user_id=abc", "", admin); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad user_id = %d, want 400", resp.StatusCode)
	}

	// The admin's personal route stays scoped to the admin (no rows here).
	d = decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+histRange, "", admin))
	if d.Total != 0 {
		t.Errorf("admin personal total = %d, want 0", d.Total)
	}
}

func TestUsageRequestsFilters(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	seedTwoUsers(t, e, admin)

	cases := []struct {
		q    string
		want int
	}{
		{"key_id=11&" + histRange, 1},
		{"key_id=21&" + histRange, 1},
		{"model=m1&" + histRange, 2},
		{"model=nope&" + histRange, 0},
		{"session=sess-a1&" + histRange, 1},
		{"session=sess-b1&" + histRange, 1},
		{"session=nope&" + histRange, 0},
		{"from=2026-11-21&to=2026-12-31", 2},
		{"from=2026-11-01&to=2026-11-20", 1},
		{"key_id=11&model=m2&" + histRange, 0}, // AND-composed: contradiction
	}
	for _, tc := range cases {
		resp := e.do(t, "GET", "/api/admin/usage/requests?"+tc.q, "", admin)
		if resp.StatusCode != 200 {
			t.Fatalf("query %q status %d", tc.q, resp.StatusCode)
		}
		d := decodeReqPage(t, resp)
		if d.Total != tc.want {
			t.Errorf("admin query %q = %d, want %d", tc.q, d.Total, tc.want)
		}
	}
	// user_id=0 is the store's no-filter sentinel: an explicit 0 must not
	// ride a filtered-looking query that silently widens to ALL users —
	// the key_id=0 rule (#44) now applied to user_id (#scan2 #16).
	if resp := e.do(t, "GET", "/api/admin/usage/requests?model=m1&user_id=0&"+histRange, "", admin); resp.StatusCode != 400 {
		t.Errorf("user_id=0 = %d, want 400", resp.StatusCode)
	}
	// Personal scope composes with the filters too — and a foreign key is
	// rejected outright (#44): bob's key id is not alice's to filter by,
	// so she gets the standard bad-filter 400 instead of a silent empty
	// result that would double as an existence probe.
	alice := loginAs(t, e, "alice", "pass123456")
	if resp := e.do(t, "GET", "/api/usage/requests?"+histRange+"&key_id=21", "", alice); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("alice key_id=21 = %d, want 400 (foreign key)", resp.StatusCode)
		resp.Body.Close()
	}

	// Validation: bad window and bad paging are 400s, not silent defaults.
	for _, bad := range []string{"from=not-a-date", "to=2026-13-01", "from=2026-12-01&to=2026-11-01",
		"page=abc", "page_size=abc", "page=99999999999"} {
		if resp := e.do(t, "GET", "/api/usage/requests?"+bad, "", admin); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("bad query %q = %d, want 400", bad, resp.StatusCode)
		}
	}
}

func TestUsageRequestsPaging(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	seedTwoUsers(t, e, admin)

	d := decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+histRange+"&page_size=1", "", admin))
	if d.Total != 3 || len(d.Rows) != 1 {
		t.Fatalf("page_size=1 = %d/%d, want 3/1", d.Total, len(d.Rows))
	}
	if d.Rows[0].TS != "2026-11-22T10:00:00Z" {
		t.Errorf("first page row = %s, want newest", d.Rows[0].TS)
	}
	d = decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+histRange+"&page_size=1&page=4", "", admin))
	if d.Total != 3 || len(d.Rows) != 0 {
		t.Errorf("page past end = %d/%d, want 3/0", d.Total, len(d.Rows))
	}
	// Default page size is 100: all three rows arrive without page_size.
	d = decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+histRange, "", admin))
	if len(d.Rows) != 3 {
		t.Errorf("default page = %d rows, want 3", len(d.Rows))
	}
}

// Personal views must not leak internal wiring: model_upstream is zeroed
// server-side (same rule as the detail route).
func TestUsageRequestsUpstreamAdminOnly(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	aliceID, _, alice := seedTwoUsers(t, e, admin)
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-23T10:00:00Z", UserID: aliceID, KeyID: 11,
		Endpoint: "chat", ModelRequ: "pool", ModelUpstream: "engine-x", Prompt: 1, Status: 200})

	d := decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+histRange, "", alice))
	for _, r := range d.Rows {
		if r.ModelUpstream != nil {
			t.Errorf("personal row leaks model_upstream = %q", *r.ModelUpstream)
		}
	}
	d = decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+histRange, "", admin))
	var found bool
	for _, r := range d.Rows {
		if r.ModelUpstream != nil && *r.ModelUpstream == "engine-x" {
			found = true
		}
	}
	if !found {
		t.Error("admin view lost model_upstream")
	}
}

func TestUsageRequestsCsvExport(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	seedTwoUsers(t, e, admin)

	resp := e.do(t, "GET", "/api/usage/requests/export?"+histRange, "", loginAs(t, e, "alice", "pass123456"))
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("export status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("content-type = %q, want text/csv", ct)
	}
	cd := resp.Header.Get("Content-Disposition")
	if !strings.Contains(cd, `filename="usage-requests-2026-11-01_2026-12-31.csv"`) {
		t.Errorf("content-disposition = %q", cd)
	}
	if trunc := resp.Header.Get("X-Export-Truncated"); trunc != "false" {
		t.Errorf("X-Export-Truncated = %q, want false", trunc)
	}
	if total := resp.Header.Get("X-Total-Count"); total != "2" {
		t.Errorf("X-Total-Count = %q, want 2", total)
	}

	records, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil {
		t.Fatalf("csv parse: %v", err)
	}
	if len(records) != 3 { // header + alice's two rows
		t.Fatalf("csv rows = %d, want 3: %v", len(records), records)
	}
	wantHeader := []string{"ts", "username", "key_name", "endpoint", "model_requested",
		"session_id", "client_ip", "prompt_tokens", "completion_tokens", "cached_tokens",
		"cache_write_tokens", "cost_micro", "streamed", "usage_estimated",
		"status_code", "latency_ms", "error"}
	if strings.Join(records[0], ",") != strings.Join(wantHeader, ",") {
		t.Errorf("csv header = %v", records[0])
	}
	// Newest first: alice's 21st row (the 500 + error one) leads.
	first := records[1]
	want := map[string]string{"ts": "2026-11-21T10:00:00Z", "username": "alice",
		"endpoint": "completions", "model_requested": "m2", "session_id": "sess-a2",
		"cost_micro": "3", "usage_estimated": "false", "status_code": "500",
		"latency_ms": "9", "error": "upstream exploded"}
	for i, name := range wantHeader {
		if w, ok := want[name]; ok && first[i] != w {
			t.Errorf("csv field %s = %q, want %q", name, first[i], w)
		}
	}
	// Bob's row must not be in alice's export; bob's estimated flag shows
	// in the admin export instead.
	body := recordsToString(records)
	if strings.Contains(body, "bob") {
		t.Errorf("alice export leaked bob: %s", body)
	}
	resp2 := e.do(t, "GET", "/api/admin/usage/requests/export?"+histRange, "", admin)
	defer resp2.Body.Close()
	records2, err := csv.NewReader(resp2.Body).ReadAll()
	if err != nil {
		t.Fatalf("admin csv parse: %v", err)
	}
	if len(records2) != 4 {
		t.Fatalf("admin csv rows = %d, want 4", len(records2))
	}
	if !strings.Contains(recordsToString(records2), "true") {
		t.Error("admin export lost the usage_estimated flag")
	}
}

// Spreadsheet formula injection (CWE-1236): session_id is the raw
// client-sent X-Session-Id, key names are user-chosen and error text can
// carry upstream content — a planted "=…" cell must never reach the export
// as an executable formula. The guard prefixes every cell starting with
// = + - @ tab or CR with an apostrophe; the JSON feed stays raw (the guard
// is a CSV concern only).
func TestUsageRequestsCsvFormulaGuard(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	aliceID := seedHistoryUser(t, e, admin, "alice")
	key, err := store.CreateKey(e.db, aliceID, "+planted-key", "hash", "sk-planted")
	if err != nil {
		t.Fatal(err)
	}
	plant := `=SUM(1,1)*HYPERLINK("http://evil.example","x")`
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-20T10:00:00Z", UserID: aliceID, KeyID: key.ID,
		KeyName: "+planted-key", Endpoint: "chat", ModelRequ: "m1", SessionID: plant,
		Error: "-danger", Prompt: 1, Status: 200})

	resp := e.do(t, "GET", "/api/usage/requests/export?"+histRange, "", loginAs(t, e, "alice", "pass123456"))
	defer resp.Body.Close()
	records, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil {
		t.Fatalf("csv parse: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("csv rows = %d, want header + planted row", len(records))
	}
	row := records[1]
	// Every planted cell is literal text now (leading apostrophe guard).
	if row[2] != "'+planted-key" {
		t.Errorf("key_name cell = %q, want guarded", row[2])
	}
	if row[5] != "'"+plant {
		t.Errorf("session_id cell = %q, want guarded", row[5])
	}
	if row[16] != "'-danger" {
		t.Errorf("error cell = %q, want guarded", row[16])
	}
	// Ordinary cells are untouched (no spurious guards).
	if row[0] != "2026-11-20T10:00:00Z" || row[4] != "m1" || row[14] != "200" {
		t.Errorf("clean cells gained guards: ts=%q model=%q status=%q", row[0], row[4], row[14])
	}

	// The JSON feed is NOT guarded: the guard belongs to the spreadsheet
	// surface only; the API keeps the stored value verbatim.
	d := decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+histRange, "", loginAs(t, e, "alice", "pass123456")))
	if len(d.Rows) != 1 || d.Rows[0].SessionID == nil || *d.Rows[0].SessionID != plant {
		t.Errorf("JSON feed lost or altered the stored session_id: %+v", d.Rows)
	}
}

func recordsToString(records [][]string) string {
	var sb strings.Builder
	for _, rec := range records {
		sb.WriteString(strings.Join(rec, "\x00"))
		sb.WriteString("\n")
	}
	return sb.String()
}

// The 50 000-row export cap: bulk-insert 50 001 rows (one recursive-CTE
// statement), export, and pin that exactly the cap worth of data rows came
// back, the truncation header fired, and the file carries the honest note.
func TestUsageRequestsExportCap(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	aliceID, _, alice := seedTwoUsers(t, e, admin)

	const bulk = store.RequestsExportCap + 1
	// NOTE: these bulk rows carry a raw key id and no key_name, so their CSV
	// key_name cell is empty and the JSON feed reads "(deleted key)" (0041). This
	// test measures the cap and the truncation note only — do NOT reuse these rows
	// for a key-name assertion; seed a named row via insertReq instead.
	res, err := e.db.Exec(`INSERT INTO usage_log (ts, user_id, api_key_id, endpoint, model_requested, status_code)
		WITH RECURSIVE cnt(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM cnt WHERE x < ?)
		SELECT '2026-11-19T10:00:00Z', ?, 11, 'chat', 'bulk', 200 FROM cnt`, bulk, aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != bulk {
		t.Fatalf("bulk insert = %d, want %d", n, bulk)
	}

	resp := e.do(t, "GET", "/api/usage/requests/export?"+histRange, "", alice)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("export status %d", resp.StatusCode)
	}
	if trunc := resp.Header.Get("X-Export-Truncated"); trunc != "true" {
		t.Errorf("X-Export-Truncated = %q, want true", trunc)
	}
	wantTotal := strconv.Itoa(bulk + 2) // bulk rows + alice's two seeded rows
	if total := resp.Header.Get("X-Total-Count"); total != wantTotal {
		t.Errorf("X-Total-Count = %q, want %s", total, wantTotal)
	}

	lines := 0
	var lastLine string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines++
		lastLine = sc.Text()
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read body: %v", err)
	}
	// header + exactly RequestsExportCap data rows + the note line.
	wantLines := store.RequestsExportCap + 2
	if lines != wantLines {
		t.Errorf("export lines = %d, want %d (cap %d + header + note)", lines, wantLines, store.RequestsExportCap)
	}
	if !strings.HasPrefix(lastLine, "# truncated:") {
		t.Errorf("last line = %q, want the truncation note", lastLine)
	}
	if !strings.Contains(lastLine, strconv.Itoa(store.RequestsExportCap)) ||
		!strings.Contains(lastLine, wantTotal) {
		t.Errorf("note lacks the honest counts: %q", lastLine)
	}
}
