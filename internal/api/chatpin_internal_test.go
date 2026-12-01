// Internal (package api) tests for the dashboard chat pin eligibility
// predicate (night scan): the plain-model arms of backendServes and the pin
// list must apply the SAME rule as the group-member arms — model enabled,
// backend enabled, not price-gated — not just match the backend id.
package api

import (
	"testing"

	"llm-relay/internal/store"
)

func chatTestPair() (*store.Model, *store.Backend) {
	return &store.Model{Enabled: true}, &store.Backend{ID: 7, Enabled: true}
}

func TestBackendServesPlainEligibility(t *testing.T) {
	model, backend := chatTestPair()
	ok := func() *store.Target {
		return &store.Target{Kind: store.TargetModel, Model: model, Backend: backend}
	}
	if !backendServes(ok(), 7) {
		t.Fatal("healthy plain target refuses its own backend")
	}
	if backendServes(ok(), 8) {
		t.Error("plain target serves a backend it does not live on")
	}
	// The plain arms must apply the member predicate, not just the id match.
	m, b := chatTestPair()
	m.Enabled = false
	if backendServes(&store.Target{Kind: store.TargetModel, Model: m, Backend: b}, 7) {
		t.Error("disabled model row passes pin validation")
	}
	m, b = chatTestPair()
	m.PricePending = true
	if backendServes(&store.Target{Kind: store.TargetModel, Model: m, Backend: b}, 7) {
		t.Error("price-pending model row passes pin validation")
	}
	m, b = chatTestPair()
	b.Enabled = false
	if backendServes(&store.Target{Kind: store.TargetModel, Model: m, Backend: b}, 7) {
		t.Error("disabled backend passes pin validation")
	}
	// Group members keep the same rule (regression pin for the shared
	// predicate): a member whose pair fails eligibility never serves.
	mOK, bOK := chatTestPair()
	m2, b2 := chatTestPair()
	b2.Enabled = false
	gt := &store.Target{Kind: store.TargetGroup, Members: []store.GroupMember{
		{Model: mOK, Backend: bOK}, {Model: m2, Backend: b2},
	}}
	if !backendServes(gt, 7) {
		t.Error("eligible group member's backend rejected")
	}
	if backendServes(gt, 8) {
		t.Error("ineligible group member's backend accepted as pin")
	}
}
