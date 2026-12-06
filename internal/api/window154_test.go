// #154 — the Federation and Usage pages both said "last 30 days" and bounded
// different instants (rolling UTC vs local calendar days). The decision is to
// make the difference VISIBLE, so every windowed payload must carry the
// interval it actually resolved, and the two defaults must stay demonstrably
// different.
//
// Three things are pinned here:
//
//  1. Each preset shape echoes the resolved since/until (fed: default, days=,
//     week=, month=, all=1; Usage: default, from/to, tz_offset), on both the
//     admin and the personal endpoint.
//  2. The echoed bounds are the bounds the QUERY used — proven by seeding rows
//     on each side of both bounds and counting what the ledger summed, not by
//     re-running the helper the handler calls.
//  3. The two pages' defaults are NOT the same interval. Unifying them is an
//     open owner decision; this test is what makes a silent unification fail
//     loudly instead of becoming an accident.
//
// Rolling windows are pinned with rows placed relative to now(), calendar
// presets with absolute dates, so no case depends on the day the suite runs.
package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// windowEcho is the resolved interval every windowed payload carries.
type windowEcho struct {
	Anchor string `json:"anchor"`
	Since  string `json:"since"`
	Until  string `json:"until"`
}

// usageWindowEcho adds the local calendar dates those instants came from and
// the offset they were read at — the Usage summary's full answer.
type usageWindowEcho struct {
	windowEcho
	From     string `json:"from"`
	To       string `json:"to"`
	TZOffset int    `json:"tz_offset"`
}

func getJSONStatus(t *testing.T, e *testEnv, path, tok string, out any) int {
	t.Helper()
	resp := e.do(t, "GET", path, "", tok)
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode
}

// insertRowAt stamps one plain (non-federation) usage row at an exact instant,
// so a boundary test says what it means: the row is inside the window or it is
// not. ts is UTC RFC3339 text, the shape every writer produces.
func insertRowAt(t *testing.T, e *testEnv, userID int64, ts string) {
	t.Helper()
	err := store.InsertUsage(e.db, &store.UsageEvent{
		TS: ts, UserID: userID, Endpoint: "chat", Prompt: 1, Completion: 1, CostTotal: 5,
	})
	if err != nil {
		t.Fatalf("insert row at %s: %v", ts, err)
	}
}

// mustUserID reads a user's id by name (a boundary row has to belong to the
// account the personal routes scope to).
func mustUserID(t *testing.T, e *testEnv, name string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// makeHub switches the box to hub role — the shape that answers the ledger
// with per-account rows.
func makeHub(t *testing.T, e *testEnv, tok string) {
	t.Helper()
	resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("hub PUT = %d", resp.StatusCode)
	}
}

// bothEndpoints is the pair every fed case runs through: the admin ledger and
// the caller's own ledger. Both must echo the same window, and both must have
// summed exactly that window — alice has no federation rows, so she appears in
// local_only carrying the in-window count and nothing else.
func bothEndpoints(t *testing.T, e *testEnv, adminTok, aliceTok string, alice int64) []struct {
	path string
	tok  string
} {
	return []struct {
		path string
		tok  string
	}{
		{"/api/admin/federation/stats", adminTok},
		{"/api/federation/stats", aliceTok},
	}
}

func aliceLedgerRows(t *testing.T, e *testEnv, path, tok string, alice int64) (int64, windowEcho) {
	t.Helper()
	var out struct {
		windowEcho
		LocalOnly []fedLocalJSON `json:"local_only"`
	}
	if code := getJSONStatus(t, e, path, tok, &out); code != 200 {
		t.Fatalf("%s = %d, want 200", path, code)
	}
	var rows int64
	for _, l := range out.LocalOnly {
		if l.UserID == alice {
			rows = l.Counts.Requests
		}
	}
	return rows, out.windowEcho
}

// ------------------------------------------------------- fed: calendar presets

// TestFedStatsEchoesCalendarWindows: the week/month/all presets echo the exact
// UTC interval they bounded, and the ledger summed exactly that — a row on
// each side of both bounds is not counted, the ones inside are.
func TestFedStatsEchoesCalendarWindows(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeHub(t, e, tok)
	aliceTok := userToken(t, e, "alice")
	alice := mustUserID(t, e, "alice")

	// Rows on each side of both bounds of both calendar presets:
	//   month=2026-11  → [1 Nov 00:00Z, 1 Dec 00:00)
	//   week=2026-W49  → [30 Nov 00:00Z, 7 Dec 00:00)
	insertRowAt(t, e, alice, "2026-10-31T23:59:59Z") // before November
	insertRowAt(t, e, alice, "2026-11-01T00:00:00Z") // November's first instant
	insertRowAt(t, e, alice, "2026-11-30T23:59:59Z") // November's last instant
	insertRowAt(t, e, alice, "2026-12-01T00:00:00Z") // November's exclusive bound
	insertRowAt(t, e, alice, "2026-12-06T23:59:59Z") // W49's last instant
	insertRowAt(t, e, alice, "2026-12-07T00:00:00Z") // W49's exclusive bound

	cases := []struct {
		name      string
		query     string
		wantSince string
		wantUntil string
		wantRows  int64
	}{
		{"month=2026-11", "?month=2026-11", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z", 2},
		{"week=2026-W49", "?week=2026-W49", "2026-11-30T00:00:00Z", "2026-12-07T00:00:00Z", 3},
		{"all=1 (retained ledger)", "?all=1", store.FedRedAllSince, "", 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ep := range bothEndpoints(t, e, tok, aliceTok, alice) {
				path := ep.path + tc.query
				rows, w := aliceLedgerRows(t, e, path, ep.tok, alice)
				if w.Anchor != "utc" {
					t.Errorf("%s: anchor = %q, want \"utc\" — the ledger is UTC-anchored by design", path, w.Anchor)
				}
				if w.Since != tc.wantSince {
					t.Errorf("%s: since = %q, want %q", path, w.Since, tc.wantSince)
				}
				if w.Until != tc.wantUntil {
					t.Errorf("%s: until = %q, want %q", path, w.Until, tc.wantUntil)
				}
				if rows != tc.wantRows {
					t.Errorf("%s: ledger summed %d of alice’s rows, want %d — the echoed window is not the window the query used",
						path, rows, tc.wantRows)
				}
			}
		})
	}
}

// ---------------------------------------------------------- fed: rolling shape

// TestFedStatsEchoesRollingWindow: the default and days=N windows are rolling
// now−N×24h with an OPEN upper bound, and the echo is the instant the query
// actually used — not the requested day count, and not a calendar bound.
func TestFedStatsEchoesRollingWindow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeHub(t, e, tok)
	aliceTok := userToken(t, e, "alice")
	alice := mustUserID(t, e, "alice")
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

	insertRowAt(t, e, alice, at(29*24*time.Hour)) // inside the 30-day default
	insertRowAt(t, e, alice, at(6*24*time.Hour))  // inside the 30-day default
	insertRowAt(t, e, alice, at(31*24*time.Hour)) // outside the 30-day default
	insertRowAt(t, e, alice, at(25*time.Hour))    // outside days=1
	insertRowAt(t, e, alice, at(12*time.Hour))    // inside days=1

	cases := []struct {
		name     string
		query    string
		rolling  time.Duration
		wantRows int64
	}{
		{"default (rolling 30 days)", "", 30 * 24 * time.Hour, 4},
		{"days=1", "?days=1", 24 * time.Hour, 1},
		{"days=90", "?days=90", 90 * 24 * time.Hour, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ep := range bothEndpoints(t, e, tok, aliceTok, alice) {
				path := ep.path + tc.query
				rows, w := aliceLedgerRows(t, e, path, ep.tok, alice)
				if w.Anchor != "utc" {
					t.Errorf("%s: anchor = %q, want \"utc\"", path, w.Anchor)
				}
				if w.Until != "" {
					t.Errorf("%s: until = %q, want \"\" — a rolling window has no upper bound", path, w.Until)
				}
				want := time.Now().UTC().Add(-tc.rolling)
				got, err := time.Parse(time.RFC3339, w.Since)
				if err != nil {
					t.Fatalf("%s: since %q unparseable: %v", path, w.Since, err)
				}
				if d := want.Sub(got); d > 2*time.Minute || d < -2*time.Minute {
					t.Errorf("%s: since = %q, want ≈ %s (rolling now−%s) — echoing the requested day count instead of the resolved instant is the bug",
						path, w.Since, want.Format(time.RFC3339), tc.rolling)
				}
				if rows != tc.wantRows {
					t.Errorf("%s: ledger summed %d of alice’s rows, want %d — the echoed window is not the window the query used",
						path, rows, tc.wantRows)
				}
			}
		})
	}
}

// ---------------------------------------------------------------- usage side

// TestUsageSummaryEchoesResolvedWindow: the usage summary hands back the
// interval it summed — the viewer's local calendar days compiled to UTC
// instants — for the default range and for explicit ranges at several offsets.
func TestUsageSummaryEchoesResolvedWindow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// The default range at the viewer's offset, derived independently of the
	// handler: local today, minus 29 days, both dates inclusive.
	const offset = 780 // UTC+13
	zone := time.FixedZone("viewer", offset*60)
	localNow := time.Now().In(zone)
	from := localNow.AddDate(0, 0, -29)
	wantSince := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, zone).UTC()
	wantUntil := wantSince.AddDate(0, 0, 30)

	var def usageWindowEcho
	if code := getJSONStatus(t, e, "/api/usage/summary?tz_offset=780", tok, &def); code != 200 {
		t.Fatalf("summary = %d", code)
	}
	if def.Anchor != "local" {
		t.Errorf("anchor = %q, want \"local\" — the Usage page is local-day anchored", def.Anchor)
	}
	if def.From != from.Format("2006-01-02") || def.To != localNow.Format("2006-01-02") {
		t.Errorf("from/to = %q/%q, want %q/%q", def.From, def.To, from.Format("2006-01-02"), localNow.Format("2006-01-02"))
	}
	if def.TZOffset != offset {
		t.Errorf("tz_offset = %d, want %d", def.TZOffset, offset)
	}
	if def.Since != wantSince.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q (local midnight of %s at UTC+13)", def.Since, wantSince.Format(time.RFC3339), from.Format("2006-01-02"))
	}
	if def.Until != wantUntil.Format(time.RFC3339) {
		t.Errorf("until = %q, want %q (exclusive)", def.Until, wantUntil.Format(time.RFC3339))
	}

	// The echoed bounds are the query's bounds: one row on each side of each.
	// (The caller's own rows: the personal route scopes to the caller.)
	admin := mustUserID(t, e, "admin")
	insertRowAt(t, e, admin, "2026-11-05T21:59:59Z") // before the UTC+2 start
	insertRowAt(t, e, admin, "2026-11-05T22:00:00Z") // 6 Nov 00:00 at UTC+2
	insertRowAt(t, e, admin, "2026-12-06T21:59:59Z") // last instant inside UTC+2
	insertRowAt(t, e, admin, "2026-12-06T22:00:00Z") // 7 Dec 00:00 at UTC+2
	// The tz=0 case's own boundaries. Without these, the exclusive upper bound at
	// offset 0 — the exact SQL branch #154 deleted — is unpinned: flipping `ts < ?`
	// to `<=` then fails only the tz_offset=120 subtest, so the offset-0 form
	// could regress silently. One row ON each bound, so both comparisons bite.
	insertRowAt(t, e, admin, "2026-11-06T00:00:00Z") // 6 Nov 00:00 at UTC+0 = inclusive start
	insertRowAt(t, e, admin, "2026-12-07T00:00:00Z") // 7 Dec 00:00 at UTC+0 = EXCLUSIVE end

	cases := []struct {
		query     string
		wantSince string
		wantUntil string
		wantRows  int64
	}{
		// UTC+2: the local days 6 Nov .. 6 Dec are the UTC instants below.
		{"?from=2026-11-06&to=2026-12-06&tz_offset=120", "2026-11-05T22:00:00Z", "2026-12-06T22:00:00Z", 3},
		// No offset: the dates ARE the bounds, and the anchor is still stated.
		{"?from=2026-11-06&to=2026-12-06", "2026-11-06T00:00:00Z", "2026-12-07T00:00:00Z", 3},
		// West of UTC: local midnight lands AFTER UTC midnight that date.
		{"?from=2026-11-06&to=2026-12-06&tz_offset=-300", "2026-11-06T05:00:00Z", "2026-12-07T05:00:00Z", 3},
	}
	for _, tc := range cases {
		var got struct {
			usageWindowEcho
			Totals store.UsageGroup `json:"totals"`
		}
		q := "/api/usage/summary" + tc.query
		if code := getJSONStatus(t, e, q, tok, &got); code != 200 {
			t.Fatalf("%s = %d", q, code)
		}
		if got.Anchor != "local" {
			t.Errorf("%s: anchor = %q, want \"local\"", q, got.Anchor)
		}
		if got.Since != tc.wantSince || got.Until != tc.wantUntil {
			t.Errorf("%s: since/until = %q/%q, want %q/%q", q, got.Since, got.Until, tc.wantSince, tc.wantUntil)
		}
		if got.Totals.Requests != tc.wantRows {
			t.Errorf("%s: totals.requests = %d, want %d — the echoed window is not the window the query used",
				q, got.Totals.Requests, tc.wantRows)
		}
	}
}

// ------------------------------------------------------- the two stay apart

// TestFedAndUsageDefaultsAreDifferentWindows is the anti-unification pin.
//
// Both pages say "last 30 days"; the ledger bounds a rolling UTC window and
// the Usage page bounds local calendar days, and that split is a decision (an
// accounting artifact must not read differently per viewer). If someone later
// "tidies" the two into one window, this test fails and the decision gets
// re-litigated on purpose instead of by accident.
func TestFedAndUsageDefaultsAreDifferentWindows(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeHub(t, e, tok)
	const offset = 780 // UTC+13 — the viewer for whom the skew is worst

	var fed windowEcho
	if code := getJSONStatus(t, e, "/api/admin/federation/stats", tok, &fed); code != 200 {
		t.Fatalf("fed stats = %d", code)
	}
	var use usageWindowEcho
	if code := getJSONStatus(t, e, "/api/usage/summary?tz_offset=780", tok, &use); code != 200 {
		t.Fatalf("usage summary = %d", code)
	}

	if fed.Anchor == use.Anchor {
		t.Errorf("both pages claim the anchor %q — the windows were unified; that is an owner decision (#154)", fed.Anchor)
	}
	if fed.Anchor != "utc" || use.Anchor != "local" {
		t.Errorf("anchors = %q/%q, want utc/local", fed.Anchor, use.Anchor)
	}
	if fed.Since == use.Since {
		t.Errorf("both windows start at the same instant %q — the windows were unified (#154)", fed.Since)
	}
	// Shape, not just values: the ledger's default is a rolling instant with an
	// OPEN upper bound; Usage's is a closed local-day range.
	if fed.Until != "" {
		t.Errorf("fed default until = %q, want \"\" (rolling windows are open-ended)", fed.Until)
	}
	if use.Until == "" {
		t.Error("usage default until is empty — the local-day window must be closed")
	}
	fedSince, err := time.Parse(time.RFC3339, fed.Since)
	if err != nil {
		t.Fatalf("fed since %q: %v", fed.Since, err)
	}
	if d := time.Now().UTC().Add(-30 * 24 * time.Hour).Sub(fedSince); d > 2*time.Minute || d < -2*time.Minute {
		t.Errorf("fed since = %q, want the rolling now−30d (UTC), not a calendar-anchored bound", fed.Since)
	}
	useSince, err := time.Parse(time.RFC3339, use.Since)
	if err != nil {
		t.Fatalf("usage since %q: %v", use.Since, err)
	}
	if local := useSince.Add(time.Duration(offset) * time.Minute); local.Hour() != 0 || local.Minute() != 0 || local.Second() != 0 {
		t.Errorf("usage since = %q, want local midnight at UTC+13 (the viewer’s day boundary)", use.Since)
	}
}
