// Federation store layer: settings validation, peer token lifecycle and the
// per-model sharing switch with allowlist (plan 2026-11-22-relay-federation,
// task 1). Reuses migratedDB/ptr from groups_test.go (same package).
package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func TestFederationSettingsDefaults(t *testing.T) {
	d := migratedDB(t)
	f, err := store.GetFederationSettings(d)
	if err != nil {
		t.Fatal(err)
	}
	if f.Role != "standalone" || f.HubURL != "" || f.HubToken != "" || f.FedName != "" {
		t.Errorf("fresh DB = %+v, want standalone/empty", f)
	}
}

func TestFederationSettingsPut(t *testing.T) {
	d := migratedDB(t)

	// #90 standby spoke: role=spoke with NO hub_url and ZERO connections
	// saves — the operator sets the role first and adds hubs afterwards.
	// (The old "spoke requires a hub_url" rule is gone.)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: "spoke"}); err != nil {
		t.Errorf("standby spoke (no hub, no connections) = %v, want accepted", err)
	}
	if f, _ := store.GetFederationSettings(d); f.Role != "spoke" || f.HubURL != "" {
		t.Errorf("standby spoke readback = %+v, want spoke with empty dial config", f)
	}
	if n, _ := store.HubConnectionCount(d); n != 0 {
		t.Errorf("standby spoke created %d connections, want 0", n)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "ftp://hub.example", HubToken: "fed-x",
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("non-http hub_url = %v, want ErrFedConfig", err)
	}
	// Hard TLS rule (plan 2026-11-24-remote-tls-v1): http is a valid URL
	// scheme but no longer an acceptable hub_url.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "http://hub.example.fi", HubToken: "fed-x",
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("http hub_url = %v, want ErrFedConfig", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: "nonsense"}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("bad role = %v, want ErrFedConfig", err)
	}

	// Valid spoke config round-trips; trailing slash is normalized away.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi/", HubToken: " fed-secret ",
	}); err != nil {
		t.Fatal(err)
	}
	f, err := store.GetFederationSettings(d)
	if err != nil {
		t.Fatal(err)
	}
	if f.Role != "spoke" || f.HubURL != "https://hub.example.fi" || f.HubToken != "fed-secret" {
		t.Errorf("round-trip = %+v", f)
	}

	// An uppercase scheme passes validation (url.Parse lowercases the scheme
	// for the check) and is canonicalized to lowercase https on store, so the
	// spoke dialer's case-sensitive https:// prefix check accepts it (ocr
	// finding: a stored "HTTPS://…" would otherwise never connect).
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "HTTPS://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatalf("uppercase scheme = %v, want accepted", err)
	}
	f, err = store.GetFederationSettings(d)
	if err != nil {
		t.Fatal(err)
	}
	if f.HubURL != "https://hub.example.fi" {
		t.Errorf("uppercase scheme stored as %q, want canonical https://", f.HubURL)
	}

	// hub_pin: malformed refused, formatted normalized to bare lowercase
	// hex (the dialer parses the stored value directly).
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi", HubToken: "fed-x", HubPin: "sha256:zz",
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("malformed hub_pin = %v, want ErrFedConfig", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi", HubToken: "fed-x",
		HubPin: "SHA256:" + strings.Repeat("AB", 32),
	}); err != nil {
		t.Fatal(err)
	}
	if f, _ = store.GetFederationSettings(d); f.HubPin != strings.Repeat("ab", 32) {
		t.Errorf("hub_pin = %q, want normalized lowercase hex", f.HubPin)
	}

	// A failed Put is all-or-nothing (one tx): a rejected write must leave
	// the previous values intact, never a half-written block.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "ftp://nope", HubToken: "fed-secret",
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("bad hub_url after valid config = %v, want ErrFedConfig", err)
	}
	if f2, _ := store.GetFederationSettings(d); f2 != f {
		t.Errorf("failed put mutated the settings: %+v, want %+v", f2, f)
	}

	// Leaving spoke mode clears the dial-in config.
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: "hub", FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	f, _ = store.GetFederationSettings(d)
	if f.Role != "hub" || f.HubURL != "" || f.HubToken != "" {
		t.Errorf("after role change = %+v, want hub with cleared spoke config", f)
	}
}

// Ticket #22 + #90: the federation name is a REQUIRED hub-side label —
// trimmed, bounded at 64 characters, mandatory for role=hub (empty or
// whitespace-only is ErrFedConfig), and cleared whenever the role stops
// being hub (the same stale-config rule the spoke dial-in fields follow).
func TestFederationName(t *testing.T) {
	d := migratedDB(t)

	// #90: role=hub without a name is refused — empty and whitespace-only
	// alike (the trim happens before the check, so "   " is empty).
	for _, name := range []string{"", "   ", "\t\n "} {
		if err := store.PutFederationSettings(d, store.FederationSettings{Role: "hub", FedName: name}); !errors.Is(err, store.ErrFedConfig) {
			t.Errorf("hub with name %q = %v, want ErrFedConfig", name, err)
		}
	}
	// The rejection is save-only: a role save that is not hub never pays
	// for the name (standalone and spoke accept without one).
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: "standalone"}); err != nil {
		t.Errorf("standalone without name = %v, want accepted", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: "spoke"}); err != nil {
		t.Errorf("spoke without name = %v, want accepted", err)
	}

	// Required AND trimmed: surrounding space never survives a round-trip.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "hub", FedName: "  My Federation  ",
	}); err != nil {
		t.Fatal(err)
	}
	f, err := store.GetFederationSettings(d)
	if err != nil {
		t.Fatal(err)
	}
	if f.FedName != "My Federation" {
		t.Errorf("name = %q, want the trimmed value", f.FedName)
	}

	// Exactly 64 characters is fine, 65 is not — and the bound counts
	// runes, so a multi-byte label gets the same honest limit as ASCII.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "hub", FedName: strings.Repeat("é", 64),
	}); err != nil {
		t.Errorf("64-rune name = %v, want accepted", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "hub", FedName: strings.Repeat("x", 65),
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("65-char name = %v, want ErrFedConfig", err)
	}
	// The rejected write left the previous name intact (one tx, like the
	// rest of the block).
	if f2, _ := store.GetFederationSettings(d); f2.FedName != strings.Repeat("é", 64) {
		t.Errorf("rejected put mutated the name: %q", f2.FedName)
	}

	// The bound is hub-only: a non-hub role DROPS the name instead of
	// rejecting it — a client round-tripping a GET payload while switching
	// role away from hub must not get a 400 over a value being discarded.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "standalone", FedName: strings.Repeat("x", 65),
	}); err != nil {
		t.Errorf("over-long name on standalone = %v, want silent drop", err)
	}
	if f2, _ := store.GetFederationSettings(d); f2.FedName != "" {
		t.Errorf("non-hub put stored a name: %q", f2.FedName)
	}

	// Leaving hub mode clears the name — for standalone AND spoke, the
	// same rule that drops hub_url/hub_token when leaving spoke mode.
	for _, role := range []string{"standalone", "spoke"} {
		in := store.FederationSettings{Role: role, FedName: "My Federation"}
		if role == "spoke" {
			in.HubURL, in.HubToken = "https://hub.example.fi", "fed-x"
		}
		if err := store.PutFederationSettings(d, in); err != nil {
			t.Fatalf("put role=%s = %v", role, err)
		}
		if f, _ := store.GetFederationSettings(d); f.FedName != "" {
			t.Errorf("role %s kept a stale name: %q", role, f.FedName)
		}
	}
}

// TestHubFedNameSpokeState covers the spoke's last-known hub federation
// name (ticket #23, per connection since #24): dialer-owned state —
// SetHubConnectionName persists it (empty clears, over-bound truncates),
// re-saving spoke settings must not touch it, and leaving spoke mode drops it
// with the dial-in list.
func TestHubFedNameSpokeState(t *testing.T) {
	d := migratedDB(t)
	// setName writes the PRIMARY connection's name the way the dialer does.
	setName := func(name string) {
		t.Helper()
		id, ok := store.PrimaryHubConnectionID(d)
		if !ok {
			t.Fatal("no hub connection to name")
		}
		if err := store.SetHubConnectionName(d, id, name); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.GetHubFedName(context.Background(), d); got != "" {
		t.Errorf("fresh DB = %q, want empty", got)
	}
	if _, err := store.CreateHubConnection(d, "Home", "https://hub.example.fi", "fed-x", "", true); err != nil {
		t.Fatal(err)
	}
	setName("Home Federation")
	if got := store.GetHubFedName(context.Background(), d); got != "Home Federation" {
		t.Errorf("stored = %q, want the set value", got)
	}
	// An over-bound name is truncated to the same 64-rune bound the hub
	// enforces on its own writes — a hostile hub must not stuff the
	// settings table through the handshake.
	setName(strings.Repeat("x", 65))
	if got := store.GetHubFedName(context.Background(), d); got != strings.Repeat("x", 64) {
		t.Errorf("over-bound name stored verbatim: %q", got)
	}
	// Re-saving spoke settings must not wipe the name: while the role
	// STAYS spoke the dialer owns this key, not the settings form.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.GetHubFedName(context.Background(), d); got != strings.Repeat("x", 64) {
		t.Errorf("spoke re-save wiped the last-known hub name: %q", got)
	}
	// Re-pointing at a DIFFERENT hub invalidates the last-known name:
	// the previous hub's label must not decorate the new hub's row
	// before its first handshake reports the truth.
	setName("Other Federation")
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub2.example.fi", HubToken: "fed-y",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.GetHubFedName(context.Background(), d); got != "" {
		t.Errorf("re-point kept the old hub's name: %q", got)
	}
	// Same URL with a fresh token (a re-pair, not a re-point) keeps it.
	setName("Second Hub")
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub2.example.fi", HubToken: "fed-z",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.GetHubFedName(context.Background(), d); got != "Second Hub" {
		t.Errorf("token re-pair wiped the name: %q", got)
	}
	// Leaving spoke mode drops the whole dial-in list, names included.
	for _, role := range []string{"standalone", "hub"} {
		in := store.FederationSettings{Role: role}
		if role == "hub" {
			in.FedName = "Test Federation" // #90: a hub save requires the name
		}
		if err := store.PutFederationSettings(d, in); err != nil {
			t.Fatal(err)
		}
		if got := store.GetHubFedName(context.Background(), d); got != "" {
			t.Errorf("role %s left a stale hub name: %q", role, got)
		}
		if n, err := store.HubConnectionCount(d); err != nil {
			t.Fatal(err)
		} else if n != 0 {
			t.Errorf("role %s left %d hub connections behind", role, n)
		}
		if _, err := store.CreateHubConnection(d, "Home", "https://hub.example.fi", "fed-x", "", true); err != nil {
			t.Fatal(err)
		}
		setName("Home Federation")
	}
	// Empty clears (the hub reported no name on the last handshake).
	setName("")
	if got := store.GetHubFedName(context.Background(), d); got != "" {
		t.Errorf("empty set did not clear: %q", got)
	}
}

func TestPeerLifecycle(t *testing.T) {
	d := migratedDB(t)
	hash, _ := auth.HashPassword("x")
	alice, err := store.CreateUser(d, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}

	p, plain, err := store.CreatePeer(d, "home-server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "fed-") {
		t.Errorf("token %q, want fed- prefix", plain)
	}
	if p.Name != "home-server" || p.OwnerUserID != alice.ID || p.OwnerName != "alice" || !p.Enabled {
		t.Errorf("peer = %+v", p)
	}

	// Auth lookup by hash finds it; a wrong hash does not.
	got, err := store.GetPeerByKeyHash(d, auth.HashKey(plain))
	if err != nil || got.ID != p.ID {
		t.Fatalf("GetPeerByKeyHash = %v, %v", got, err)
	}
	if _, err := store.GetPeerByKeyHash(d, auth.HashKey("fed-nope")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown hash = %v, want ErrNotFound", err)
	}

	// Rotate: the new token resolves, the OLD hash is dead.
	fresh, plain2, err := store.CreatePeer(d, "other", bob.ID)
	_ = fresh
	newPlain, err := store.RotatePeer(d, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetPeerByKeyHash(d, auth.HashKey(plain)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old token still resolves after rotate: %v", err)
	}
	if g, err := store.GetPeerByKeyHash(d, auth.HashKey(newPlain)); err != nil || g.ID != p.ID {
		t.Errorf("new token does not resolve: %v %v", g, err)
	}
	if plain2 == "" {
		t.Fatal("second peer token empty")
	}

	// Disable / enable.
	if err := store.SetPeerEnabled(d, p.ID, false); err != nil {
		t.Fatal(err)
	}
	g, err := store.GetPeerByKeyHash(d, auth.HashKey(newPlain))
	if err != nil || g.Enabled {
		t.Errorf("disabled peer = %+v, %v", g, err)
	}
	if err := store.SetPeerEnabled(d, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerEnabled(d, 9999, true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("enable unknown peer = %v, want ErrNotFound", err)
	}

	// TouchPeer records liveness bookkeeping (task 2 writes it).
	if err := store.TouchPeer(d, p.ID, "2026-11-23T00:00:00Z", "0.4.2"); err != nil {
		t.Fatal(err)
	}
	g, _ = store.PeerByID(d, p.ID)
	if g.LastSeen != "2026-11-23T00:00:00Z" || g.Version != "0.4.2" {
		t.Errorf("after touch = %+v", g)
	}

	// Owner-scoped listing: alice sees only her peer, with the owner name.
	mine, err := store.ListPeersByOwner(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].ID != p.ID || mine[0].OwnerName != "alice" {
		t.Errorf("alice's peers = %+v", mine)
	}
	all, err := store.ListPeers(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Errorf("admin list = %d peers, want 2", len(all))
	}

	// Delete drops it. Allowlist rows name users (ticket #21), so nothing
	// cascades here anymore — see the sharing test.
	if err := store.DeletePeer(d, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeletePeer(d, p.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("double delete = %v, want ErrNotFound", err)
	}
}

func TestModelFedVisibility(t *testing.T) {
	d := migratedDB(t)
	hash, _ := auth.HashPassword("x")
	owner, err := store.CreateUser(d, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "qwen")
	if err != nil {
		t.Fatal(err)
	}
	p1, _, err := store.CreatePeer(d, "one", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	p2, _, err := store.CreatePeer(d, "two", bob.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Fresh model rows: off, empty allowlist.
	if m.FedVisibility != "off" || len(m.FedUserIDs) != 0 {
		t.Errorf("fresh model = %q/%v, want off/[]", m.FedVisibility, m.FedUserIDs)
	}

	// Invalid visibility rejected.
	if err := store.SetModelFedVisibility(d, m.ID, "sometimes", nil); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("bad visibility = %v, want ErrFedConfig", err)
	}
	// Unknown model.
	if err := store.SetModelFedVisibility(d, 9999, "all", nil); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown model = %v, want ErrNotFound", err)
	}

	// Allowlist round-trip (dupes collapse), surfaced on the model row.
	// The list names USERS (ticket #21): a spoke passes it through its owner.
	if err := store.SetModelFedVisibility(d, m.ID, "allowlist", []int64{bob.ID, owner.ID, owner.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "allowlist" || len(got.FedUserIDs) != 2 {
		t.Errorf("model = %q/%v, want allowlist/2 users", got.FedVisibility, got.FedUserIDs)
	}
	ids, err := store.ModelFedAllowlist(d, m.ID)
	if err != nil || len(ids) != 2 {
		t.Errorf("allowlist = %v, %v", ids, err)
	}

	// Allowlist must reference existing users.
	if err := store.SetModelFedVisibility(d, m.ID, "allowlist", []int64{9999}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown user = %v, want ErrNotFound", err)
	}
	// The failed call left the previous list intact (one tx).
	if ids, _ := store.ModelFedAllowlist(d, m.ID); len(ids) != 2 {
		t.Errorf("failed call mutated the list: %v", ids)
	}

	// SharedWithPeer matrix (ticket #21): the allowlist names users and a
	// peer passes it through its OWNER — p1 is alice's, p2 is bob's.
	for _, tc := range []struct {
		vis  string
		peer int64
		want bool
	}{
		{"all", p1.ID, true}, {"all", p2.ID, true},
		{"off", p1.ID, false},
		{"allowlist", p1.ID, true}, {"allowlist", p2.ID, false},
	} {
		if err := store.SetModelFedVisibility(d, m.ID, tc.vis, nil); err != nil {
			t.Fatal(err)
		}
		if tc.vis == "allowlist" {
			if err := store.SetModelFedVisibility(d, m.ID, "allowlist", []int64{owner.ID}); err != nil {
				t.Fatal(err)
			}
		}
		ok, err := store.SharedWithPeer(d, m.ID, tc.peer)
		if err != nil || ok != tc.want {
			t.Errorf("vis=%s peer=%d: %v %v, want %v", tc.vis, tc.peer, ok, err, tc.want)
		}
	}
	// 'owner' mode follows the backend's fairness owner: unowned shares
	// with nobody (fail-closed, same direction as 'off'), owned shares with
	// that user's peers only.
	if err := store.SetModelFedVisibility(d, m.ID, "owner", nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.SharedWithPeer(d, m.ID, p1.ID); ok {
		t.Error("'owner' on an unowned backend shares with someone")
	}
	if _, err := store.SetBackendOwner(d, b.ID, &owner.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.SharedWithPeer(d, m.ID, p1.ID); !ok {
		t.Error("'owner' hides the model from the owner's own peer")
	}
	if ok, _ := store.SharedWithPeer(d, m.ID, p2.ID); ok {
		t.Error("'owner' shares with a foreign peer")
	}
	// The spoke-side LocalOnly gate reuses this call with peer id 0 (no
	// peers row exists for 0): both list modes and 'owner' are false there.
	if ok, _ := store.SharedWithPeer(d, m.ID, 0); ok {
		t.Error("peer 0 passed the sharing gate")
	}
	// allowlist with an empty list shares with nobody.
	if err := store.SetModelFedVisibility(d, m.ID, "allowlist", nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.SharedWithPeer(d, m.ID, p1.ID); ok {
		t.Error("empty allowlist shares with someone")
	}

	// SharedModels count on the peer list: 'all' models + the user-allowlist
	// rows the peer's owner is on + 'owner' rows its owner's backends carry.
	if err := store.SetModelFedVisibility(d, m.ID, "all", nil); err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b.ID, "up2", "llama")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(d, m2.ID, "allowlist", []int64{owner.ID}); err != nil {
		t.Fatal(err)
	}
	// m3: 'owner' on backend b, which alice owns (set above) — counts for
	// her peer only.
	m3, err := store.CreateModel(d, b.ID, "up3", "mistral")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(d, m3.ID, "owner", nil); err != nil {
		t.Fatal(err)
	}
	peers, err := store.ListPeers(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		want := 1 // only the 'all' model
		if p.ID == p1.ID {
			want = 3 // + alice's allowlist row + her owned 'owner' row
		}
		if p.SharedModels != want {
			t.Errorf("peer %d shared_models = %d, want %d", p.ID, p.SharedModels, want)
		}
	}

	// Deleting the model cascades its allowlist rows.
	if err := store.DeleteModel(d, m2.ID); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.ModelFedAllowlist(d, m2.ID); err != nil || len(ids) != 0 {
		t.Errorf("after model delete = %v, %v", ids, err)
	}
	// Deleting a peer does NOT prune the allowlist: rows name users, so a
	// share survives deleting and re-adding the spoke (ticket #21).
	if err := store.SetModelFedVisibility(d, m.ID, "allowlist", []int64{owner.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeletePeer(d, p1.ID); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.ModelFedAllowlist(d, m.ID); err != nil || len(ids) != 1 || ids[0] != owner.ID {
		t.Errorf("peer delete pruned the user allowlist: %v, %v", ids, err)
	}
}

// shared_models must only count servable models (model AND backend
// enabled, the ListPublicModels filter): a disabled model is not shareable.
func TestSharedModelsEnabledFilter(t *testing.T) {
	d := migratedDB(t)
	hash, _ := auth.HashPassword("x")
	owner, err := store.CreateUser(d, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "qwen")
	if err != nil {
		t.Fatal(err)
	}
	// The peer row itself is what count() reads (shared_models rides the
	// peer list); its id no longer appears in the allowlist (ticket #21).
	if _, _, err := store.CreatePeer(d, "spoke", owner.ID); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		peers, err := store.ListPeers(d)
		if err != nil {
			t.Fatal(err)
		}
		if len(peers) != 1 {
			t.Fatalf("peers = %d, want 1", len(peers))
		}
		return peers[0].SharedModels
	}

	// Allowlist term: disable drops, enable restores.
	if err := store.SetModelFedVisibility(d, m.ID, "allowlist", []int64{owner.ID}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("allowlisted model = %d, want 1", n)
	}
	if _, err := store.UpdateModel(d, m.ID, nil, ptr(false), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Errorf("disabled model still counted: %d, want 0", n)
	}
	if _, err := store.UpdateModel(d, m.ID, nil, ptr(true), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Errorf("re-enabled model = %d, want 1", n)
	}

	// 'all' term: same filter.
	if err := store.SetModelFedVisibility(d, m.ID, "all", nil); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("'all' model = %d, want 1", n)
	}
	if _, err := store.UpdateModel(d, m.ID, nil, ptr(false), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Errorf("disabled 'all' model still counted: %d, want 0", n)
	}
}

// PutFederationSettings is one logical block: the role key and the
// hub_connections mutation must commit together (repo rule, cf.
// PutFedRedLimitConfig). Before the fold, the connection delete/upsert ran
// autocommit OUTSIDE the settings tx, so a failed settings write left the
// connection list dropped while the role still said spoke — a spoke with
// nothing to dial, and no error the operator could retry past. This pins the
// all-or-nothing: a settings write that aborts mid-tx must roll the
// connection change back too.
func TestPutFederationSettingsAtomicWithConnections(t *testing.T) {
	d := migratedDB(t)
	// A spoke with one connection: the primary row the legacy triple made.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.HubConnectionCount(d); n != 1 {
		t.Fatalf("seed connections = %d, want 1", n)
	}
	// Abort any write of the role key: the settings half of the tx now fails,
	// so the whole Put must fail. A BEFORE INSERT trigger fires even for an
	// INSERT...ON CONFLICT UPSERT (it runs before the conflict resolution),
	// so this kills the role write whether it lands as insert or update.
	if _, err := d.Exec(`CREATE TRIGGER abort_role BEFORE INSERT ON settings
		WHEN new.key='federation_role'
		BEGIN SELECT RAISE(ABORT, 'boom: role write blocked'); END`); err != nil {
		t.Fatal(err)
	}
	// spoke → standalone: this would DeleteHubConnections + write role.
	err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleStandalone})
	if err == nil {
		t.Fatal("Put succeeded despite the blocked role write, want error")
	}
	// The rollback must have kept BOTH: the connection list intact and the
	// role still spoke. A partial apply (list dropped, role spoke) is the
	// exact inconsistency this guards.
	if n, _ := store.HubConnectionCount(d); n != 1 {
		t.Errorf("connections after failed Put = %d, want 1 (delete must roll back with the role write)", n)
	}
	f, err := store.GetFederationSettings(d)
	if err != nil {
		t.Fatal(err)
	}
	if f.Role != store.FedRoleSpoke {
		t.Errorf("role after failed Put = %q, want spoke (unchanged)", f.Role)
	}
}

// scan2 #12: the settings view never echoes the stored hub token (#24), so
// a GET→edit→PUT round-trip always carries an empty token. A PUT that
// re-sends the URL with an empty token means "same credential" — the token
// must be patched from the stored primary (mirroring UpdateHubConnection),
// not wiped and not rejected. With NO connection at all the honest config
// error still stands.
func TestPutFederationSettingsTokenPatch(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-x",
	}); err != nil {
		t.Fatal(err)
	}
	// Round-trip PUT: URL re-sent, token empty (what the dashboard always
	// sends). Must succeed and keep the stored credential.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi",
	}); err != nil {
		t.Fatalf("token-empty PUT over an existing primary: %v, want success keeping the token", err)
	}
	var tok string
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections ORDER BY id LIMIT 1`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-x" {
		t.Errorf("stored token = %q, want fed-x (empty payload token must patch, not wipe)", tok)
	}
	// A fresh token in the payload still replaces (patch only on empty).
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi", HubToken: "fed-y",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections ORDER BY id LIMIT 1`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-y" {
		t.Errorf("stored token = %q, want fed-y (explicit token must replace)", tok)
	}
	// Cosmetic edit of the SAME url (trailing slash): still the same
	// credential — the patch must apply (ocr round).
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi/",
	}); err != nil {
		t.Fatalf("trailing-slash re-save: %v, want success keeping the token", err)
	}
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections ORDER BY id LIMIT 1`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "fed-y" {
		t.Errorf("stored token after cosmetic edit = %q, want fed-y", tok)
	}
	// Re-point at a DIFFERENT url with an empty token: the stored token
	// belongs to the OLD hub — it must not ride to a new endpoint (ocr
	// round: the pre-#49 patch was unconditional on identity). Honest 400
	// (ErrFedConfig), and the stored row stays exactly as it was.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://other-hub.example.fi",
	}); !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("re-point with empty token = %v, want ErrFedConfig (old credential must not follow the URL)", err)
	}
	var url2 string
	if err := d.QueryRow(`SELECT hub_url, fed_token FROM hub_connections ORDER BY id LIMIT 1`).Scan(&url2, &tok); err != nil {
		t.Fatal(err)
	}
	if url2 != "https://hub.example.fi" || tok != "fed-y" {
		t.Errorf("row after refused re-point = %q/%q, want the untouched hub.example.fi/fed-y", url2, tok)
	}
	// No connection at all + empty token: nothing to patch — honest refusal.
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleStandalone}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub.example.fi",
	}); err == nil {
		t.Fatal("spoke PUT with no stored token and empty payload must be refused")
	}
}

// scan2 #64: the legacy settings PUT re-derived the primary's slug on
// every write. A primary whose slug is a uniquified variant of its own
// base (a sibling once held the bare base) could be re-minted back onto
// the base the moment the sibling was deleted — every materialized model
// name under it changes with no operator action on that row. The same
// stability rule as UpdateHubConnection/EnsureConnectionSlugs: a slug that
// is still a variant of its own base is left alone.
func TestPutFederationSettingsSlugStability(t *testing.T) {
	d := migratedDB(t)
	a, err := store.CreateHubConnection(d, "beta", "https://hub-a.example.fi", "t", "", true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateHubConnection(d, "beta", "https://hub-b.example.fi", "t", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "beta" || b.Slug != "beta-2" {
		t.Fatalf("seed slugs = %q/%q, want beta/beta-2", a.Slug, b.Slug)
	}
	// The bare-base holder goes: b is now the primary (lowest id) and its
	// slug is a variant of a base that just came free.
	if err := store.DeleteHubConnection(d, a.ID); err != nil {
		t.Fatal(err)
	}
	// Legacy token-rotation PUT against b's own URL: dial fields update,
	// the slug must NOT chase the freed base.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://hub-b.example.fi", HubToken: "rotated",
	}); err != nil {
		t.Fatal(err)
	}
	conns, err := store.ListHubConnections(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 {
		t.Fatalf("connections = %d, want 1", len(conns))
	}
	if conns[0].Slug != "beta-2" {
		t.Errorf("primary slug = %q, want beta-2 — token rotation must not re-mint materialized names", conns[0].Slug)
	}
	var tok string
	if err := d.QueryRow(`SELECT fed_token FROM hub_connections WHERE id=?`, b.ID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != "rotated" {
		t.Errorf("token = %q, want rotated (stability must not skip the dial update)", tok)
	}
}
