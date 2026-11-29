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
	// serving name.
	if err := store.UpsertFedModel(d, b.ID, frame("hub1/alice/open", "open")); err != nil {
		t.Fatal(err)
	}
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
