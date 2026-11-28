// Regression tests for the scan-2 Go fix batch (store): the hub-owner
// self-use exclusion (#69) and the userinfo hub_url rejection (#71).
package store_test

import (
	"errors"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// [69] A fed consumed row with fed_peer_id NULL (hub hardware served) whose
// serving backend is owned by the CONSUMING user (same account owns the
// peer AND the hub backend) was folded served by the hub-owner pass AND
// consumed by the consumer pass — gross Served/Consumed inflated for pure
// self-use, exactly what pass 4's self-use guard prevents for local rows.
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

	all, err := store.FedUserTotals(d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]store.FedUserTotal{}
	for _, e := range all {
		byName[e.User] = e
	}
	s := byName["solo"]
	if s.Consumed.Requests != 1 {
		t.Fatalf("self-use row must still count consumed once: %+v", s)
	}
	if s.Served.Requests != 0 || s.Served.Prompt != 0 {
		t.Fatalf("self-use row must not credit served (serving yourself is neither contribution nor consumption): %+v", s)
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
