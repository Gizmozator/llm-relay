// Cross-namespace slug uniqueness (ticket #96): hub-connection slugs and
// peering-link namespaces mint <slug>/… federated rows into ONE flat
// namespace, and each teardown prune (connRemoved / linkRemoved) sweeps a
// whole <slug>/ prefix — so a create, or a slug-moving PATCH, that would
// put two owners on one namespace must fail honestly instead of arming the
// cross-sweep. Mutation-check anchors: removing the conn-side guard
// (checkConnSlugFree) reddens the conn-direction tests; removing the
// link-side guard (checkLinkSlugFree) reddens the link-direction ones.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// t96NamedHub makes the box a named hub — the precondition every link
// create enforces (role=hub + fed_name).
func t96NamedHub(t *testing.T, d *sql.DB) {
	t.Helper()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
}

// t96Handshake simulates a landed handshake: TouchPeerLink is the ONLY
// writer of partner_name (the admin API never patches it), and partner_name
// is exactly what PeerLinkSlug namespaces the link's rows under.
func t96Handshake(t *testing.T, d *sql.DB, linkID int64, partnerName string) {
	t.Helper()
	if err := store.TouchPeerLink(d, linkID, time.Now().UTC().Format(time.RFC3339), "v1", partnerName); err != nil {
		t.Fatal(err)
	}
}

// Conn direction, named link: a connection whose derived slug equals a
// handshaked partner's namespace is refused, and the error names the slug
// and the link holding it.
func TestSlugConflictConnCreateVsLinkNamespace(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d)
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	t96Handshake(t, d, link.ID, "Alpha Corp") // namespace: alpha-corp

	// Control: a non-colliding connection still creates (the guard is not
	// a blanket ban on connections beside links).
	if _, err := store.CreateHubConnection(d, "Beta Net", "https://b.example.fi", "fed-x", "", true); err != nil {
		t.Fatalf("non-colliding conn create: %v", err)
	}

	_, err = store.CreateHubConnection(d, "Alpha Corp", "https://a.example.fi", "fed-x", "", true)
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("colliding conn create err = %v, want ErrFedConfig", err)
	}
	for _, want := range []string{`"alpha-corp"`, "peering link", "to-b"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must name the colliding slug and the holder (%q missing)", err, want)
		}
	}
}

// Conn direction, unnamed link: a link that never handshaked namespaces
// under the fallback literal "partner" (what linkRemoved sweeps), so a
// connection minting that same slug collides with the unnamed link's
// groups too.
func TestSlugConflictConnCreateVsUnnamedLinkFallback(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d)
	if _, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "", store.PeerDirListener); err != nil {
		t.Fatal(err)
	}
	_, err := store.CreateHubConnection(d, "Partner", "https://p.example.fi", "fed-x", "", true)
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("conn create on the unnamed-link fallback err = %v, want ErrFedConfig", err)
	}
	if !strings.Contains(err.Error(), `"partner"`) || !strings.Contains(err.Error(), "peering link") {
		t.Errorf("error %q must name the fallback slug and the link", err)
	}
}

// Link direction: a fresh link claims the fallback namespace "partner"
// until the handshake names the partner — refuse the create when a hub
// connection already materializes under that slug.
func TestSlugConflictLinkCreateVsConnNamespace(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d) // hub role: connection CRUD has no role gate, so a hub box CAN hold conn rows
	if _, err := store.CreateHubConnection(d, "Partner", "https://p.example.fi", "fed-x", "", true); err != nil {
		t.Fatal(err)
	}
	_, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("link create on a conn-held namespace err = %v, want ErrPeerLinkConfig", err)
	}
	for _, want := range []string{`"partner"`, "hub connection", "Partner"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must name the colliding slug and the holder (%q missing)", err, want)
		}
	}
}

// Conn direction, PATCH: renaming a connection INTO a link's namespace
// re-derives the slug and must be refused (row untouched); PATCHes that do
// not move the namespace stay allowed — a pre-existing collision (the
// handshake residual) must stay repairable, never lock the operator out.
func TestSlugConflictConnUpdateReDerive(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d)
	conn, err := store.CreateHubConnection(d, "Beta", "https://b.example.fi", "fed-x", "", true)
	if err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	t96Handshake(t, d, link.ID, "Alpha Corp")

	rename := "Alpha Corp"
	_, err = store.UpdateHubConnection(d, conn.ID, store.HubConnectionPatch{Label: &rename})
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("slug-moving rename into the link namespace err = %v, want ErrFedConfig", err)
	}
	if !strings.Contains(err.Error(), `"alpha-corp"`) {
		t.Errorf("error %q must name the colliding slug", err)
	}
	// The refused PATCH committed nothing: label and slug untouched.
	live, err := store.HubConnectionByID(context.Background(), d, conn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if live.Label != "Beta" || live.Slug != "beta" {
		t.Fatalf("refused PATCH mutated the row: label=%q slug=%q", live.Label, live.Slug)
	}

	// Slug-staying PATCHes pass even while the row's own base would be
	// free: disabling a row is never a namespace move.
	off := false
	if _, err := store.UpdateHubConnection(d, conn.ID, store.HubConnectionPatch{Enabled: &off}); err != nil {
		t.Fatalf("enabled-only PATCH must not be blocked: %v", err)
	}
}

// The legacy settings door (spoke PUT upserts the "Primary hub" row) mints
// slugs too — it must hit the same guard, and the rollback must leave the
// role untouched.
func TestSlugConflictLegacyPrimaryUpsert(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d)
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	t96Handshake(t, d, link.ID, "Primary hub") // the legacy primary row's exact slug

	err = store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://h.example.fi", HubToken: "fed-x",
	})
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("legacy primary upsert into the link namespace err = %v, want ErrFedConfig", err)
	}
	if !strings.Contains(err.Error(), `"primary-hub"`) {
		t.Errorf("error %q must name the colliding slug", err)
	}
	// Rolled back whole: the role never flipped (the settings keys and the
	// primary row commit as one block).
	role, err := store.GetSetting(d, store.SettingFedRole)
	if err != nil {
		t.Fatal(err)
	}
	if role != store.FedRoleHub {
		t.Fatalf("role after refused settings PUT = %q, want hub (tx must roll back)", role)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM hub_connections`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("refused settings PUT left %d hub_connections rows, want 0", n)
	}
}

// The fourth mint door (#96 review): the legacy spoke PUT re-deriving an
// EXISTING primary row's slug — here after the hub reported a new name via
// hello_ack (SetHubConnectionName), so the row's own base moved onto the
// namespace a handshaked link already owns. Before the fix this landed the
// primary onto "primary-hub" with err==nil. Refused now, row untouched,
// settings tx rolled back whole.
func TestSlugConflictLegacyPrimaryReDeriveExistingRow(t *testing.T) {
	d := migratedDB(t)
	t96NamedHub(t, d)
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	t96Handshake(t, d, link.ID, "Primary hub") // link namespaces under primary-hub

	conn, err := store.CreateHubConnection(d, "Zeta", "https://z.example.fi", "fed-x", "", true)
	if err != nil {
		t.Fatal(err)
	}
	// The hub reports a federation name (hello_ack path): the row's base
	// moves to primary-hub, so the next legacy PUT re-derives its slug.
	if err := store.SetHubConnectionName(d, conn.ID, "Primary hub"); err != nil {
		t.Fatal(err)
	}

	err = store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://z.example.fi", HubToken: "fed-y",
	})
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("legacy PUT re-derivation into the link namespace err = %v, want ErrFedConfig", err)
	}
	if !strings.Contains(err.Error(), `"primary-hub"`) {
		t.Errorf("error %q must name the colliding slug", err)
	}
	// Row unchanged: the refused re-derivation wrote neither the slug nor
	// the dial triple, and the settings tx rolled back whole (role hub).
	live, err := store.HubConnectionByID(context.Background(), d, conn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if live.Slug != "zeta" || live.HubURL != "https://z.example.fi" {
		t.Fatalf("refused legacy PUT mutated the row: slug=%q hub_url=%q", live.Slug, live.HubURL)
	}
	role, err := store.GetSetting(d, store.SettingFedRole)
	if err != nil {
		t.Fatal(err)
	}
	if role != store.FedRoleHub {
		t.Fatalf("role after refused legacy PUT = %q, want hub (tx must roll back)", role)
	}
}
