// #257 B.35: upsertPrimaryConnection's re-point detection compared the RAW
// stored hub_url against the NORMALIZED incoming URL (`oldURL != hubURL`),
// while the token-patch check two doors up deliberately normalizes BOTH
// sides — precisely because migration-era cosmetic differences exist
// (trailing slash / uppercase scheme left by 0022, the class the
// UpdateHubConnection comment documents). #136 fixed this exact bug in
// UpdateHubConnection (compare the CANONICAL forms); the legacy settings
// PUT kept the raw compare. Harm pinned here: a cosmetic re-PUT of the same
// hub is treated as a re-point — the last-known hub name is wiped, the
// #151 hub_owner_name is NULLed, and the slug stability rule re-mints —
// hub-state destruction from an edit that re-pointed at nothing.
//
// Uses only pre-existing API (PutFederationSettings / GetHubFedName /
// SetHubConnectionName-shaped direct SQL), so it is RED on pristine main by
// assertion, never by link error. The final arm is a control that is GREEN
// by design in both worlds: a REAL re-point must still wipe the name — the
// canonical-compare fix must not neuter the documented #151 rule.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/store"
)

func TestCosmeticStoredURLIsNotARepoint(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatal(err)
	}
	id, ok := store.PrimaryHubConnectionID(d)
	if !ok {
		t.Fatal("no primary connection after the spoke PUT")
	}
	// stamp writes the migration-0022 residue shape directly: the dialer-owned
	// name/owner columns the handshake filled, plus a cosmetically different
	// STORED url.
	stamp := func(url string) {
		t.Helper()
		if _, err := d.Exec(`UPDATE hub_connections SET hub_url=?, hub_name='Home Federation', hub_owner_name='home-owner' WHERE id=?`, url, id); err != nil {
			t.Fatal(err)
		}
	}
	// Both cosmetic variants normHubDialURL erases: the trailing slash and the
	// uppercase scheme are the two the hubconns.go #136 comment names.
	for _, stored := range []string{"https://hub.example.fi/", "HTTPS://hub.example.fi"} {
		stamp(stored)
		if err := store.PutFederationSettings(d, store.FederationSettings{
			Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-x",
		}); err != nil {
			t.Fatalf("cosmetic re-PUT over stored %q: %v", stored, err)
		}
		if got := store.GetHubFedName(context.Background(), d); got != "Home Federation" {
			t.Errorf("stored %q: cosmetic edit wiped the last-known hub name (%q) — the raw-vs-normalized compare treated it as a re-point (#257 B.35)", stored, got)
		}
		var owner string
		if err := d.QueryRow(`SELECT COALESCE(hub_owner_name,'') FROM hub_connections WHERE id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		if owner != "home-owner" {
			t.Errorf("stored %q: cosmetic edit NULLed hub_owner_name — the #151 drop fired on a non-re-point", stored)
		}
	}
	// Control (green by design in both worlds): a REAL re-point at a different
	// host still invalidates the last-known name.
	stamp("https://hub.example.fi/")
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://other.example.fi", HubToken: "fed-y",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.GetHubFedName(context.Background(), d); got != "" {
		t.Errorf("real re-point kept the old hub's name %q — the canonical-compare fix must not neuter the wipe", got)
	}
}
