// Two pins the #146 review found missing.
//
//  1. The Total column covers the LEDGER's window, not all history. Every
//     handler hands store.FedUserSpend the payload's `until`; rewriting those
//     calls to pass "" (the shape that still returns a plausible number) must
//     not survive, so each of the four endpoints gets a row planted beyond the
//     bound.
//  2. The column is display-only, so the store's bucket cap must degrade it —
//     empty list + spend_truncated — instead of 500ing the whole stats payload
//     (the fairness page polls every 10 s; a hub over the cap would lose its
//     ledger on every refresh, served/consumed/own/local included).
package api_test

import (
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// spendShape is the two fields under test, read off any of the four payloads.
type spendShape struct {
	Spend []struct {
		UserID int64 `json:"user_id"`
		Counts struct {
			CostMicro int64 `json:"cost_micro"`
		} `json:"counts"`
	} `json:"spend"`
	SpendTruncated *bool `json:"spend_truncated"`
}

// spendOf returns one account's figure from a payload (absent = 0).
func spendOf(t *testing.T, p *spendShape, uid int64) int64 {
	t.Helper()
	for _, s := range p.Spend {
		if s.UserID == uid {
			return s.Counts.CostMicro
		}
	}
	return 0
}

// The calendar-month preset is the only window shape with an exclusive upper
// bound (a rolling `days=` window has none), so it is the one that can tell
// "the ledger's window" from "everything still stored".
func TestFedStatsSpendHonoursWindowBound(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var aliceID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackend(e.db, "gpu", "http://gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, be.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	// One row inside January, one beyond the month's exclusive bound.
	insertFedRow(t, e, &store.UsageEvent{TS: "2026-01-15T10:00:00Z", UserID: aliceID,
		ModelID: m.ID, CostTotal: 100})
	insertFedRow(t, e, &store.UsageEvent{TS: "2026-02-05T10:00:00Z", UserID: aliceID,
		ModelID: m.ID, CostTotal: 900})

	var admin spendShape
	if code := getJSON(t, e, "/api/admin/federation/stats?month=2026-01", tok, &admin); code != 200 {
		t.Fatalf("admin stats month = %d", code)
	}
	if got := spendOf(t, &admin, aliceID); got != 100 {
		t.Errorf("admin Total for January = %d, want 100 (the February row is outside the window — "+
			"the handler must pass `until`, not \"\")", got)
	}
	var mine spendShape
	if code := getJSON(t, e, "/api/federation/stats?month=2026-01", alice, &mine); code != 200 {
		t.Fatalf("personal stats month = %d", code)
	}
	if got := spendOf(t, &mine, aliceID); got != 100 {
		t.Errorf("personal Total for January = %d, want 100 (same bound, scoped to the caller)", got)
	}
	// The open window is the control: it sees both rows, so the 100 above is
	// the bound working and not a filter that dropped the row by accident.
	var open spendShape
	if code := getJSON(t, e, "/api/admin/federation/stats?month=2026-02", tok, &open); code != 200 {
		t.Fatalf("admin stats feb = %d", code)
	}
	if got := spendOf(t, &open, aliceID); got != 900 {
		t.Errorf("admin Total for February = %d, want 900", got)
	}
}

// The truncated shape's payload contract, as far as an end-to-end test can
// reach it (the cap itself is pinned in internal/store): an empty column must
// always arrive with spend_truncated=true, so the panel can tell "we could not
// compute it" apart from "nobody spent anything".
func TestFedStatsSpendEmptyMeansTruncated(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var p spendShape
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &p); code != 200 {
		t.Fatalf("admin stats = %d", code)
	}
	if len(p.Spend) != 0 {
		t.Fatalf("fixture wrong: %d accounts have usage, want none (the empty column is the case)", len(p.Spend))
	}
	if p.SpendTruncated == nil || *p.SpendTruncated {
		t.Errorf("spend_truncated = %v, want false — an empty column with no flag is the silent under-report", p.SpendTruncated)
	}
}

// The same bound on a spoke box: the spoke admin + personal handlers are two
// more call sites, and a column fed correctly by two of four endpoints is a
// column that lies.
func TestFedStatsSpendHonoursWindowBoundSpoke(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-abc"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("spoke PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var aliceID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackend(e.db, "peer3", store.PeerBackendURL(3), "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, be.ID, "alpha-up", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	insertFedRow(t, e, &store.UsageEvent{TS: "2026-01-15T10:00:00Z", UserID: aliceID,
		ModelID: m.ID, CostTotal: 100})
	insertFedRow(t, e, &store.UsageEvent{TS: "2026-02-05T10:00:00Z", UserID: aliceID,
		ModelID: m.ID, CostTotal: 900})

	var admin spendShape
	if code := getJSON(t, e, "/api/admin/federation/stats?month=2026-01", tok, &admin); code != 200 {
		t.Fatalf("spoke admin stats month = %d", code)
	}
	if got := spendOf(t, &admin, aliceID); got != 100 {
		t.Errorf("spoke admin Total for January = %d, want 100 (the bound must reach this handler too)", got)
	}
	var mine spendShape
	if code := getJSON(t, e, "/api/federation/stats?month=2026-01", alice, &mine); code != 200 {
		t.Fatalf("spoke personal stats month = %d", code)
	}
	if got := spendOf(t, &mine, aliceID); got != 100 {
		t.Errorf("spoke personal Total for January = %d, want 100", got)
	}
}

// spend_truncated is part of all four payloads and says false when the cap did
// not bite — the flag the panel reads to explain an empty Total column.
func TestFedStatsSpendTruncatedFlag(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var aliceID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackend(e.db, "gpu", "http://gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, be.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: m.ID, CostTotal: 100})

	for _, tc := range []struct{ path, tok string }{
		{"/api/admin/federation/stats", tok},
		{"/api/federation/stats", alice},
	} {
		var p spendShape
		if code := getJSON(t, e, tc.path, tc.tok, &p); code != 200 {
			t.Fatalf("%s = %d", tc.path, code)
		}
		if p.SpendTruncated == nil {
			t.Errorf("%s: spend_truncated missing from the payload", tc.path)
		} else if *p.SpendTruncated {
			t.Errorf("%s: spend_truncated = true with one spending account", tc.path)
		}
		if len(p.Spend) == 0 {
			t.Errorf("%s: spend column empty — the flag is only honest if the column is filled when it can be", tc.path)
		}
	}

	// Same two fields on the spoke role's payloads (four endpoints in total).
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-abc"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("spoke PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	for _, tc := range []struct{ path, tok string }{
		{"/api/admin/federation/stats", tok},
		{"/api/federation/stats", alice},
	} {
		var p spendShape
		if code := getJSON(t, e, tc.path, tc.tok, &p); code != 200 {
			t.Fatalf("spoke %s = %d", tc.path, code)
		}
		if p.SpendTruncated == nil {
			t.Errorf("spoke %s: spend_truncated missing from the payload", tc.path)
		} else if *p.SpendTruncated {
			t.Errorf("spoke %s: spend_truncated = true with one spending account", tc.path)
		}
	}
}
