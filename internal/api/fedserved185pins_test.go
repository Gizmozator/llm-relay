// The spoke admin payload's `served_by_source_truncated` contract (#185),
// end to end: the store's bucket-cap verdict has to arrive on the payload the
// panel reads, and it has to arrive as the store's verdict — not as a copy of
// another column's flag, not as a constant.
//
// The cap is reached for real here (10 001 hub identities, ~0.6 s), which is what
// lets these tests replace the source pin this ticket first shipped with: a pin on
// the handler's text could only ever show that a variable named `servedTruncated`
// sat in the payload literal, and `servedTruncated := spendTruncated` kept it
// green while throwing the verdict away. Everything below is what the endpoint
// answers.
package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

type servedSourceShape struct {
	ServedBySource []struct {
		FedUser string `json:"fed_user"`
		Counts  struct {
			Requests  int64 `json:"requests"`
			CostMicro int64 `json:"cost_micro"`
		} `json:"counts"`
	} `json:"served_by_source"`
	ServedBySourceTruncated *bool `json:"served_by_source_truncated"`
}

// makeSpoke flips the test box to spoke role (the payload shape follows the role).
func makeSpoke(t *testing.T, e *testEnv, tok string) {
	t.Helper()
	if resp := e.do(t, "PUT", "/api/admin/federation",
		`{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-abc"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("spoke PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
}

func servedNames(p *servedSourceShape) []string {
	out := make([]string, 0, len(p.ServedBySource))
	for _, r := range p.ServedBySource {
		out = append(out, r.FedUser)
	}
	return out
}

// A spoke under the cap: the flag is present, says false, and the list is
// actually filled — the flag is only honest if the list is complete when it can
// be (a payload that always said true would be as useless as one without it).
func TestFedStatsServedBySourceFlagPresent(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeSpoke(t, e, tok)

	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-alice", Prompt: 10, CostTotal: 3})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-alice", Prompt: 1})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-bob", Prompt: 4})

	var p servedSourceShape
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &p); code != 200 {
		t.Fatalf("spoke admin stats = %d", code)
	}
	if p.ServedBySourceTruncated == nil {
		t.Fatal("served_by_source_truncated missing from the spoke payload — a capped list would " +
			"be indistinguishable from a complete one (#185)")
	}
	if *p.ServedBySourceTruncated {
		t.Errorf("served_by_source_truncated = true with 2 hub identities")
	}
	if len(p.ServedBySource) != 2 || p.ServedBySource[0].FedUser != "hub-alice" ||
		p.ServedBySource[0].Counts.Requests != 2 || p.ServedBySource[1].FedUser != "hub-bob" {
		t.Errorf("served_by_source = %+v, want hub-alice (2 req) then hub-bob", p.ServedBySource)
	}
}

// A quiet spoke: an EMPTY list must arrive with truncated=false, the same rule
// #146 set for the spend column — an empty list with no honest flag is the
// silent under-report, and here it would tell the operator the box served
// nobody when the read simply hit nothing.
func TestFedStatsServedBySourceEmptyMeansNotTruncated(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeSpoke(t, e, tok)

	var p servedSourceShape
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &p); code != 200 {
		t.Fatalf("spoke admin stats = %d", code)
	}
	if len(p.ServedBySource) != 0 {
		t.Fatalf("fixture wrong: %d hub identities served, want none (the empty list is the case)",
			len(p.ServedBySource))
	}
	if p.ServedBySourceTruncated == nil || *p.ServedBySourceTruncated {
		t.Errorf("served_by_source_truncated = %v, want false — an empty list on a quiet box is "+
			"not a capped list", p.ServedBySourceTruncated)
	}
}

// The cap at its real bound, through the handler (#185). This is the test the
// source pin it replaces could not be: the flag is only worth having if the
// store's verdict survives the wiring, and the only way to show that at a cap of
// 10 000 is to reach 10 000. The api tests are an external package, so they
// cannot shrink store.usageGroupCap the way the store's own tests do — the
// fixture is the honest option.
//
// It pins three things at once: the payload carries exactly the cap's worth of
// rows (not one more, not one less), the flag says true, and the rows that came
// back are the alphabetical prefix with their counts intact — so a handler that
// forwarded `spendTruncated`, hardcoded a verdict, or dropped `until` shows up
// here instead of in a text match.
//
// Cost, measured: 0.5 s plain, ~15 s under -race. internal/api is not in
// `make ci`'s raced set, so a commit pays the first and only the nightly sweep
// pays the second. The 10 001 write transactions dominate, and they go through
// store.InsertUsage on purpose: a hand-rolled bulk INSERT would be faster and
// would quietly drift from the schema the production writer uses.
func TestFedStatsServedBySourceTruncatedAtRealCap(t *testing.T) {
	// store.usageGroupCap's real value: the payload's documented bound. If that
	// constant changes, this fixture changes with it — deliberately, because the
	// number of identities a spoke promises to list is a contract, not an
	// implementation detail.
	const wantRows = 10_000

	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeSpoke(t, e, tok)

	// One row per identity, names in a fixed width so lexicographic order is
	// numeric order: the alphabetical prefix the cap keeps is then exactly
	// hub-user-00001 … hub-user-10000, and hub-user-10001 is the one that must
	// be reported missing.
	for i := 1; i <= wantRows+1; i++ {
		insertFedRow(t, e, &store.UsageEvent{FedDirection: "served",
			FedUser: fmt.Sprintf("hub-user-%05d", i), Prompt: 1})
	}

	var p servedSourceShape
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &p); code != 200 {
		t.Fatalf("spoke admin stats = %d", code)
	}
	if p.ServedBySourceTruncated == nil {
		t.Fatal("served_by_source_truncated missing at the cap — the panel cannot tell a partial " +
			"list from a complete one (#185)")
	}
	if !*p.ServedBySourceTruncated {
		t.Errorf("served_by_source_truncated = false with %d hub identities and a cap of %d — the store's "+
			"verdict did not reach the payload (#185)", wantRows+1, wantRows)
	}
	if len(p.ServedBySource) != wantRows {
		t.Fatalf("served_by_source = %d rows, want exactly the cap (%d): %v",
			len(p.ServedBySource), wantRows, servedNames(&p))
	}
	first, last := p.ServedBySource[0].FedUser, p.ServedBySource[len(p.ServedBySource)-1].FedUser
	if first != "hub-user-00001" || last != fmt.Sprintf("hub-user-%05d", wantRows) {
		t.Errorf("capped list runs %q … %q, want hub-user-00001 … hub-user-%05d — the cap must keep the "+
			"deterministic alphabetical prefix", first, last, wantRows)
	}
	for _, r := range p.ServedBySource {
		if r.Counts.Requests != 1 {
			t.Fatalf("%s requests = %d, want 1 — a listed identity must carry its complete aggregate",
				r.FedUser, r.Counts.Requests)
		}
	}
}

// The served read is bounded by the window the payload echoes (#185): the cap
// counts the identities inside the window the operator asked for, so a handler
// that passed an open-ended window would silently widen what the cap counts and
// show traffic from outside the panel's own date range.
func TestFedStatsServedBySourceHonoursWindow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	makeSpoke(t, e, tok)

	// One identity on each side of November's bounds, one inside: the bounds are
	// [2026-11-01T00:00:00Z, 2026-12-01T00:00:00Z), so the last instant is out.
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-before",
		TS: "2026-10-31T23:59:59Z", Prompt: 1})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-in",
		TS: "2026-11-15T12:00:00Z", Prompt: 1})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedUser: "hub-after",
		TS: "2026-12-01T00:00:00Z", Prompt: 1})

	var p servedSourceShape
	if code := getJSON(t, e, "/api/admin/federation/stats?month=2026-11", tok, &p); code != 200 {
		t.Fatalf("spoke admin stats = %d", code)
	}
	if len(p.ServedBySource) != 1 || p.ServedBySource[0].FedUser != "hub-in" {
		t.Errorf("served_by_source over ?month=2026-11 = %v, want only hub-in — the read must use the "+
			"since/until it echoes, not an open window (#185)", servedNames(&p))
	}
}
