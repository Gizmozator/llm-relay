// Admin-set aliases (ticket #52): the alias column is no longer the
// materializer's private property on a federated row — an admin (or the
// backend owner, on their own rows) may claim it as a local second name.
// The wire name the proxy forwards under moved to fed_wire_name, so the
// swap cannot break serving, and the materializer leaves an admin alias
// alone across re-pushes. These tests pin the store half of that contract:
// resolution, the materializer's ownership rule (auto-fill unchanged, admin
// alias stable), the /v1/models silence, and the usage fold for an
// admin-set alias.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// fedRow materializes one federated row the way a spoke frame would: a
// synthetic hub:// backend and a frame whose plain name ("open") differs
// from the namespaced canonical name.

func TestAdminAliasOnFederatedRow(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/aliasfed.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	frame := func(canonical, plain string) store.FedModelInput {
		return store.FedModelInput{
			Name: canonical, UpstreamModel: plain, Alias: plain,
			LegacyName: plain, Owner: "alice", ContextLength: 100,
		}
	}
	// First frame: the #24 auto-fill lands as before — alias = the frame's
	// plain name, and fed_wire_name records the same value as the row's
	// serving name. (#124: the row is born gated — accept so it serves.)
	if err := store.UpsertFedModel(d, b.ID, frame("hub1/alice/open", "open")); err != nil {
		t.Fatal(err)
	}
	acceptBirthGate(t, d, "hub1/alice/open")
	row, _, err := store.ModelByName(d, "hub1/alice/open")
	if err != nil {
		t.Fatal(err)
	}
	if row.Alias != "open" || row.FedWireName != "open" {
		t.Fatalf("auto-fill: alias=%q wire=%q, want open/open", row.Alias, row.FedWireName)
	}

	// Admin claims the alias for a local nickname.
	if _, err := store.UpdateModelPatch(d, row.ID, store.ModelPatch{Alias: ptrStr("fast")}); err != nil {
		t.Fatalf("admin alias: %v", err)
	}
	m, _, err := store.ModelByName(d, "fast")
	if err != nil || m.ID != row.ID {
		t.Fatalf("resolve by admin alias: %v %+v", err, m)
	}

	// Re-push of the SAME frame must not wipe the admin alias (#52 stability)
	// and must not disturb the wire name either.
	if err := store.UpsertFedModel(d, b.ID, frame("hub1/alice/open", "open")); err != nil {
		t.Fatal(err)
	}
	row2, err := store.ModelByID(d, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row2.Alias != "fast" {
		t.Errorf("re-push wiped the admin alias: alias=%q, want fast", row2.Alias)
	}
	if row2.FedWireName != "open" {
		t.Errorf("wire name drifted: %q, want open", row2.FedWireName)
	}

	// The materializer still OWNS the wire name: a hub-side rename follows
	// into fed_wire_name (forwarding) while the admin alias stays put.
	if err := store.UpsertFedModel(d, b.ID, frame("hub1/alice/open", "open2")); err != nil {
		t.Fatal(err)
	}
	row3, err := store.ModelByID(d, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row3.FedWireName != "open2" {
		t.Errorf("wire rename not followed: %q, want open2", row3.FedWireName)
	}
	if row3.Alias != "fast" {
		t.Errorf("admin alias lost on wire rename: %q", row3.Alias)
	}

	// Clearing hands the alias back: the next frame re-auto-fills it.
	if _, err := store.UpdateModelPatch(d, row.ID, store.ModelPatch{Alias: ptrStr("")}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, b.ID, frame("hub1/alice/open", "open2")); err != nil {
		t.Fatal(err)
	}
	row4, err := store.ModelByID(d, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row4.Alias != "open2" {
		t.Errorf("cleared alias not reclaimed by the materializer: %q, want open2", row4.Alias)
	}
}

// Without an admin claim the auto-fill layer behaves EXACTLY as before:
// every frame rewrites the alias to its plain name (that is how a hub-side
// rename migrated rows in #24), and a materializer-owned alias is freely
// overwritten — only an admin's value is sticky.
func TestMaterializerAutoFillUnchanged(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/aliasauto.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, b.ID, store.FedModelInput{
		Name: "hub1/alice/alpha", UpstreamModel: "alpha", Alias: "alpha",
		LegacyName: "alpha", Owner: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	acceptBirthGate(t, d, "alpha") // #124: born gated
	row, _, err := store.ModelByName(d, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	// A frame that renames the plain name follows into the alias (the row
	// is matched by its namespaced canonical name).
	if err := store.UpsertFedModel(d, b.ID, store.FedModelInput{
		Name: "hub1/alice/alpha", UpstreamModel: "alpha2", Alias: "alpha2",
		Owner: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	row2, err := store.ModelByID(d, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row2.Alias != "alpha2" || row2.FedWireName != "alpha2" {
		t.Errorf("auto-fill drift: alias=%q wire=%q, want alpha2/alpha2", row2.Alias, row2.FedWireName)
	}
}

// /v1/models advertises canonical names only: an alias — admin-set or not —
// must never appear in the public catalog (the #24 policy, kept by #52).
func TestAdminAliasNotAdvertised(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/aliascat.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "long-canonical-name")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{Alias: ptrStr("shorty")}); err != nil {
		t.Fatal(err)
	}
	cat, err := store.ListPublicCatalog(d)
	if err != nil {
		t.Fatal(err)
	}
	var sawCanonical bool
	for _, e := range cat {
		if e.Name == "shorty" {
			t.Fatalf("alias advertised in the public catalog: %+v", cat)
		}
		if e.Name == "long-canonical-name" {
			sawCanonical = true
		}
	}
	if !sawCanonical {
		t.Fatalf("canonical name missing from the catalog: %+v", cat)
	}
	// The alias still resolves when requested directly.
	if got, _, err := store.ModelByName(d, "shorty"); err != nil || got.ID != m.ID {
		t.Errorf("alias resolution broken: %v %+v", err, got)
	}
}

// An admin-set alias folds into the canonical usage bucket exactly like the
// materializer's compat alias (the #24 fold is column-driven, so the write
// path must not matter — this pins the admin-set variant).
func TestAdminAliasUsageFold(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "canonical-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{Alias: ptrStr("nick")}); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("x")
	u, err := store.CreateUser(d, "u1", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(requested string) {
		if err := store.InsertUsage(d, &store.UsageEvent{
			TS: "2026-11-29T12:00:00Z", Endpoint: "chat", UserID: u.ID,
			ModelID: m.ID, ModelRequ: requested, ModelUpstream: "up",
			Prompt: 10, Completion: 5, CostTotal: 0, Status: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("canonical-model")
	seed("nick")

	_, groups, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Key != "canonical-model" || groups[0].Requests != 2 {
		t.Fatalf("admin alias did not fold into the canonical bucket: %+v", groups)
	}
	// The filter matches both spellings (History drill-down).
	for _, name := range []string{"canonical-model", "nick"} {
		n, err := store.CountUsageRequests(context.Background(), d,
			&store.UsageFilter{AllUsers: true, Model: name})
		if err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Errorf("filter model=%q matched %d rows, want 2 (alias-folded)", name, n)
		}
	}
}

// The relay's GlobalName-stamp maps (PeerGlobalNames / LinkGlobalNames)
// key the hub's naming map by the frame's WIRE name — the hub stamps
// relayed entries by looking the frame's plain name up. When an admin
// re-claims the alias (#52) the maps must follow the wire name, not the
// nickname: a missed stamp breaks the hub-as-naming-authority invariant
// on the relay path (receiving spokes rebuild names and diverge past a
// uniquify suffix), and a nickname key would mis-stamp any future entry
// sharing that plain name. (#52 review blocker: both maps read the alias.)
func TestGlobalNameMapsKeyWireName(t *testing.T) {
	d := migratedDB(t)

	// spoke side: a peer backend's materialized row
	pb, err := store.EnsureSyntheticBackend(d, "federation: peer 3", store.PeerBackendURL(3))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, pb.ID, store.FedModelInput{
		Name: "ranta/alice/alpha", UpstreamModel: "alpha", Alias: "alpha", Owner: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	var rowID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='ranta/alice/alpha'`).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, rowID, store.ModelPatch{Alias: ptrStr("nick")}); err != nil {
		t.Fatal(err)
	}
	g, err := store.PeerGlobalNames(d, 3)
	if err != nil {
		t.Fatal(err)
	}
	if g["alpha"] != "ranta/alice/alpha" {
		t.Errorf("PeerGlobalNames lost the wire-name key after the admin claim: %+v", g)
	}
	if _, leaked := g["nick"]; leaked {
		t.Errorf("PeerGlobalNames keyed by the admin nickname: %+v", g)
	}

	// peering side: a link backend's materialized row, same rule
	lb, err := store.EnsureSyntheticBackend(d, "peering: link 4", store.PeerBackendURLLink(4))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, lb.ID, store.FedModelInput{
		Name: "ranta/bob/llama", UpstreamModel: "llama", Alias: "llama", Owner: "bob",
	}); err != nil {
		t.Fatal(err)
	}
	var linkRow int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='ranta/bob/llama'`).Scan(&linkRow); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, linkRow, store.ModelPatch{Alias: ptrStr("lnick")}); err != nil {
		t.Fatal(err)
	}
	// A row with NO wire name at all (neither column) stays out of the map
	// — the old `alias != ''` filter semantics, kept.
	if _, err := store.CreateModel(d, lb.ID, "up", "no-wire-row"); err != nil {
		t.Fatal(err)
	}
	l, err := store.LinkGlobalNames(d, 4)
	if err != nil {
		t.Fatal(err)
	}
	if l["llama"] != "ranta/bob/llama" {
		t.Errorf("LinkGlobalNames lost the wire-name key after the admin claim: %+v", l)
	}
	if _, leaked := l["lnick"]; leaked {
		t.Errorf("LinkGlobalNames keyed by the admin nickname: %+v", l)
	}
	if _, in := l["no-wire-row"]; in {
		t.Errorf("rows with no wire name must stay out of the map: %+v", l)
	}
}
