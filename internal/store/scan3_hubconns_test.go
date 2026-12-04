// Scan-3 store batch (#136), hubconns: the re-point test must compare the
// CANONICAL URL forms. A row migrated verbatim from the legacy hub_url
// settings key (0022) can hold a non-canonical URL — trailing slash,
// uppercase scheme — and comparing it raw against the freshly validated one
// made a token/pin-only PATCH look like a re-point: hub_name silently
// cleared, and because hub_name is a slugSource, the whole namespace
// re-derived from the wrong base (the #40 churn).
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

func TestUpdateHubConnectionCosmeticURLKeepsName(t *testing.T) {
	d := migratedDB(t)
	c, err := store.CreateHubConnection(d, "main", "https://a.example.fi", "fed-a", "", true)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the legacy-migrated shape: same hub, cosmetically different
	// spelling of the stored URL.
	if _, err := d.Exec(`UPDATE hub_connections SET hub_url='HTTPS://a.example.fi/' WHERE id=?`, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetHubConnectionName(d, c.ID, "old-hub"); err != nil {
		t.Fatal(err)
	}
	// A token-only PATCH canonicalizes the URL on the way through
	// validateHubDial — the re-point test must still see the SAME hub.
	newTok := "fed-b"
	after, err := store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{FedToken: &newTok})
	if err != nil {
		t.Fatal(err)
	}
	if after.HubName != "old-hub" {
		t.Fatalf("hub_name after cosmetic-URL PATCH = %q, want old-hub kept (no re-point happened)", after.HubName)
	}
	// Control: a REAL re-point still clears the name.
	newURL := "https://b.example.fi"
	after, err = store.UpdateHubConnection(d, c.ID, store.HubConnectionPatch{HubURL: &newURL})
	if err != nil {
		t.Fatal(err)
	}
	if after.HubName != "" {
		t.Fatalf("hub_name after real re-point = %q, want cleared", after.HubName)
	}
}
