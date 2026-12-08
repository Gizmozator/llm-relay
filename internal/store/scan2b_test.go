// Regression tests for the scan-2 Go fix batch (store): the hub-owner
// self-use exclusion (#69) and the userinfo hub_url rejection (#71).
package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// [69 + ocr] A fed consumed row with fed_peer_id NULL (hub hardware served)
// whose serving backend is owned by the CONSUMING user (same account owns
// the peer AND the hub backend) is SELF-USE and must be invisible on both
// sides of the double entry: crediting served inflated both gross columns
// (the original finding), but excluding only the served half left the
// consumed half alone and drove Net negative — FedRedCheck cuts users off
// on that Net, so self-hosting alone could land an account in the red.
// Both passes now carry the same guard.
func TestScan2FedTotalsHubOwnerSelfUse(t *testing.T) {
	d := migratedDB(t)
	solo := fedUser(t, d, "solo")
	owner := solo
	be, err := store.CreateBackendWithOwner(d, "hub-gpu", "http://hub-gpu:8080", "", &owner)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up", "hub-model")
	if err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: solo, ModelID: m.ID,
		FedDirection: "consumed", Prompt: 10, Completion: 5, CostTotal: 100})

	all, err := store.FedUserTotals(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]store.FedUserTotal{}
	for _, e := range all {
		byName[e.User] = e
	}
	s := byName["solo"]
	// Self-use is invisible on BOTH sides (pass 3's convention): the row
	// moves neither gross column, so Net stays 0 — FedRedCheck computes
	// its cutoff from that Net, and a one-sided exclusion would push the
	// self-hosting account into the red for serving itself (ocr round).
	if s.Served.Requests != 0 || s.Served.Prompt != 0 {
		t.Fatalf("self-use row must not credit served: %+v", s)
	}
	if s.Consumed.Requests != 0 || s.Consumed.Prompt != 0 {
		t.Fatalf("self-use row must not charge consumed either (net must stay 0): %+v", s)
	}
	// Control: a DIFFERENT user consuming the owned backend still books
	// the double entry (consumed on the spender, served on the owner).
	stranger := fedUser(t, d, "stranger")
	insertFed(t, d, &store.UsageEvent{UserID: stranger, ModelID: m.ID,
		FedDirection: "consumed", Prompt: 10, Completion: 5, CostTotal: 100})
	all, err = store.FedUserTotals(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byName = map[string]store.FedUserTotal{}
	for _, e := range all {
		byName[e.User] = e
	}
	st := byName["stranger"]
	if st.Consumed.Requests != 1 {
		t.Fatalf("cross-user consumed lost: %+v", st)
	}
	so := byName["solo"]
	if so.Served.Requests != 1 || so.Served.Prompt != 10 {
		t.Fatalf("cross-user served credit lost: %+v", so)
	}
}

// [71] `https://legithub.example@attacker.tld/` parses as a valid https
// URL whose HOST is attacker.tld: the dialer would dial the attacker and
// present the fed- token there while the UI/audit echo the friendly front.
// Userinfo must be refused.
func TestScan2HubDialRejectsUserinfo(t *testing.T) {
	d := migratedDB(t)
	_, err := store.CreateHubConnection(d, "sneaky",
		"https://legithub.example@attacker.tld/", "tok", "", true)
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("userinfo hub_url = %v, want ErrFedConfig", err)
	}
	// The honest shapes still pass.
	if _, err := store.CreateHubConnection(d, "ok", "https://hub.example:8443/", "tok", "", true); err != nil {
		t.Fatalf("plain https hub_url refused: %v", err)
	}
}
