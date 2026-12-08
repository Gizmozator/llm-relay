// The spoke admin payload's `served_by_source_truncated` contract (#185), as
// far as an end-to-end test can reach it: the cap itself is 10 000 hub
// identities and is pinned in internal/store, so what is pinned here is that
// the field EXISTS on the payload the panel reads and reports the honest verdict
// when the cap did not bite. A missing field would leave the UI unable to tell a
// capped list from a complete one, and a list that is empty for a quiet box must
// not be reported as truncated.
package api_test

import (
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
