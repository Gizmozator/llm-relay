// Whole-repo scan fix round (store layer): the cross-owner alias guard in
// UpsertFedModel, the alias assertion on the group SERVING transition, the
// legacy single-hub PUT re-enabling the primary connection, and the
// context_length merge honoring the "0 never wins" contract.
package store_test

import (
	"context"
	"errors"
	"testing"

	"llm-relay/internal/store"
)

// Two frame entries sharing one alias with DIFFERENT owners must not let
// the second upsert rename the first's row through the alias arm
// (rename-hijack: owner A's model silently loses its row). The cross-owner
// alias MATCH is refused; the honest slug-change rename must keep working.
//
// #209 changed what refusing the match costs: the refused entry used to be
// dropped (its insert died on the per-backend alias index, so the model was
// lost), and this test pinned that. Now the refused entry materializes as its
// own row and gives up the alias — the guard's promise (nobody else's row is
// renamed) is unchanged, the model loss was never part of it.
func TestUpsertFedModelAliasCrossOwnerGuard(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: spoke", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	// Distinct upstreams: models(backend_id, upstream_model) is unique, so two
	// entries sharing one upstream collide on THAT index and the test would
	// never reach the alias path it exists to pin.
	in := func(name, owner, up string) store.FedModelInput {
		return store.FedModelInput{Name: name, Alias: "gamma", Owner: owner,
			UpstreamModel: up, PriceIn: 1, PriceOut: 2}
	}
	if err := store.UpsertFedModel(d, b.ID, in("hub/alice/gamma", "alice", "g1")); err != nil {
		t.Fatal(err)
	}
	// Same alias, different owner: the alias-arm match is refused (it would
	// rename alice's row); the entry lands its own row instead of being lost.
	if err := store.UpsertFedModel(d, b.ID, in("hub/bob/gamma", "bob", "g2")); err != nil {
		t.Fatalf("the cross-owner entry must materialize as its own row: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/alice/gamma'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("alice's row was renamed/stolen (rows named hub/alice/gamma: %d)", n)
	}
	// Bob's row exists but holds no alias: alice's row owns the plain name.
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/bob/gamma'
		AND alias IS NULL AND fed_wire_name='gamma'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("bob's row is missing or claimed the alias (matches %d)", n)
	}
	// Legit same-owner rename (slug change): matched via alias, moved in
	// place — the id must survive.
	var idBefore int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/gamma'`).Scan(&idBefore); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, b.ID, store.FedModelInput{
		Name: "other/alice/gamma", Alias: "gamma", Owner: "alice", UpstreamModel: "g1",
	}); err != nil {
		t.Fatalf("same-owner slug-change rename must succeed: %v", err)
	}
	var idAfter int64
	var name string
	if err := d.QueryRow(`SELECT id, name FROM models WHERE alias='gamma'`).Scan(&idAfter, &name); err != nil {
		t.Fatal(err)
	}
	if idAfter != idBefore || name != "other/alice/gamma" {
		t.Errorf("slug-change rename: id %d→%d name %q", idBefore, idAfter, name)
	}
}

// A group taking a model's ALIAS silently kills it (the group resolves
// first). An EMPTY group may carry an aliased name, so the claim must be
// re-checked on the transition that makes the group SERVING.
func TestGroupServingTransitionRejectsAliasName(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	member, err := store.CreateModel(d, b.ID, "member-up", "member")
	if err != nil {
		t.Fatal(err)
	}
	// Empty group first (no alias yet): allowed. The alias landing on the
	// EMPTY group's name is also allowed (assertAliasFree only guards
	// non-empty groups) — the group cannot serve yet, so it shadows nothing.
	g, err := store.CreateGroup(d, "poolx")
	if err != nil {
		t.Fatalf("empty group create: %v", err)
	}
	holder, err := store.CreateModel(d, b.ID, "holder-up", "holder")
	if err != nil {
		t.Fatal(err)
	}
	alias := "poolx"
	if _, err := store.UpdateModelPatch(d, holder.ID, store.ModelPatch{Alias: &alias}); err != nil {
		t.Fatal(err)
	}
	// Enabling with its first member makes the group SERVING: the alias
	// claim must block it (the member is not the alias holder).
	yes := true
	_, err = store.UpdateGroup(d, g.ID, nil, &yes,
		[]store.GroupMemberInput{{ModelID: member.ID, Position: 0}})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("SERVING transition onto an aliased name = %v, want ErrConflict", err)
	}
	// The reviewer's exact repro: the member IS the alias holder. The
	// except exemption must NOT apply — an alias is an independent public
	// name, not the group's own business; enabling would silently kill the
	// holder's own alias arm.
	_, err = store.UpdateGroup(d, g.ID, nil, &yes,
		[]store.GroupMemberInput{{ModelID: holder.ID, Position: 0}})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("SERVING transition with the alias HOLDER as member = %v, want ErrConflict", err)
	}
}

// The legacy single-hub PUT expresses intent to be connected: after a
// PATCH disabled the primary, the PUT must re-enable it (create
// semantics) — a disabled primary means Reload never dials while the
// legacy form still reports "spoke configured".
func TestLegacyHubPutReEnablesPrimary(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi", HubToken: "fed-a",
	}); err != nil {
		t.Fatal(err)
	}
	conns, err := store.ListHubConnections(context.Background(), d)
	if err != nil || len(conns) != 1 {
		t.Fatalf("conns = %+v err = %v", conns, err)
	}
	off := false
	if _, err := store.UpdateHubConnection(d, conns[0].ID,
		store.HubConnectionPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example.fi", HubToken: "fed-b",
	}); err != nil {
		t.Fatal(err)
	}
	conns, err = store.ListHubConnections(context.Background(), d)
	if err != nil || len(conns) != 1 {
		t.Fatalf("conns = %+v err = %v", conns, err)
	}
	if !conns[0].Enabled {
		t.Error("legacy PUT left the primary connection disabled: Reload would silently never dial")
	}
}

// The rename path carries the same rule as the SERVING transition: an alias
// is an independent public name, so the member `except` exemption must not
// apply. A SERVING group renamed onto one of its own members' aliases would
// otherwise silently shadow that alias (the group resolves first).
func TestGroupRenameOntoMemberAliasRejected(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "m-up", "member")
	if err != nil {
		t.Fatal(err)
	}
	alias := "target"
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{Alias: &alias}); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "g1")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(d, g.ID, nil, &yes,
		[]store.GroupMemberInput{{ModelID: m.ID, Position: 0}}); err != nil {
		t.Fatal(err)
	}
	// Rename the SERVING group onto its own member's alias: rejected — the
	// member is NOT an exemption for the alias arm.
	newName := "target"
	_, err = store.UpdateGroup(d, g.ID, &newName, nil, nil)
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rename SERVING group onto member's alias = %v, want ErrConflict", err)
	}
	var got string
	if err := d.QueryRow(`SELECT alias FROM models WHERE id=?`, m.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "target" {
		t.Errorf("alias = %q, want it to survive the rejected rename", got)
	}
	cur, err := store.GroupByID(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Name != "g1" {
		t.Errorf("group name = %q, want the rejected rename to leave g1", cur.Name)
	}
}

// A materialized (federated) group is born enabled WITH members — a SERVING
// transition that never runs UpdateGroup's post-condition — so the alias
// gate must run at creation too: a frame group whose name collides with a
// local model's alias is rejected and the alias survives.
func TestUpsertFederatedGroupRejectsAliasName(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	holder, err := store.CreateModel(d, b.ID, "holder-up", "holder")
	if err != nil {
		t.Fatal(err)
	}
	alias := "fedpool"
	if _, err := store.UpdateModelPatch(d, holder.ID, store.ModelPatch{Alias: &alias}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFederatedGroup(d, "fedpool", []int64{holder.ID}, []float64{1}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("frame group on an aliased name = %v, want ErrConflict", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_groups WHERE name='fedpool'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("the rejected frame group still created its row")
	}
	var got string
	if err := d.QueryRow(`SELECT alias FROM models WHERE id=?`, holder.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "fedpool" {
		t.Errorf("alias = %q, want it to survive the rejected frame group", got)
	}
}

// merged number class — an UNSET (0) member must never defeat a stated
// value, in either member order, and all-unset stays 0.
func TestSpokePublishSetContextMerge(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) *store.Model {
		m, err := store.CreateModel(d, b1.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		return m
	}
	stated := mk("ctx-stated")
	unset := mk("ctx-unset")
	ctx := int64(8192)
	if err := store.UpdateModelMeta(d, stated.ID, &ctx, nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Stated member FIRST (the order that hid the bug): the unset member's
	// 0 must not overwrite it.
	newGroup(t, d, "ctxpool", stated.ID, unset.ID)
	models, _ := publishSet(t, d)
	if len(models) != 1 || models[0].Name != "ctxpool" || models[0].ContextLength != 8192 {
		t.Fatalf("merged = %+v, want ctxpool with context 8192 (unset must not win)", models)
	}

	// Both stated: the minimum is the conservative claim.
	ctx2 := int64(4096)
	if err := store.UpdateModelMeta(d, unset.ID, &ctx2, nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	models, _ = publishSet(t, d)
	if models[0].ContextLength != 4096 {
		t.Fatalf("merged context = %d, want 4096 (min of stated values)", models[0].ContextLength)
	}

	// All members unset: 0 stays 0.
	c1, c2 := mk("ctx-zero-a"), mk("ctx-zero-b")
	newGroup(t, d, "ctxzeropool", c1.ID, c2.ID)
	models, _ = publishSet(t, d)
	for _, m := range models {
		if m.Name == "ctxzeropool" && m.ContextLength != 0 {
			t.Errorf("all-unset merged context = %d, want 0", m.ContextLength)
		}
	}
}

// #40 (finding 18): setModelFedVisibilityTx must refuse a fed_visibility
// the sharing logic has no case for, no matter which caller reached it —
// UpdateModelPatch passes the admin string straight through today.
func TestUpdateModelPatchRejectsBadFedVisibility(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "vis-backend", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "vis-model", "vis-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FedVisibility: "sideways"}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("bad fed_visibility = %v, want ErrFedConfig", err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "off" {
		t.Errorf("fed_visibility = %q after refused patch, want unchanged (off)", got.FedVisibility)
	}
	// The valid values still pass (the guard is not a block).
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FedVisibility: "owner"}); err != nil {
		t.Errorf("valid fed_visibility rejected: %v", err)
	}
}
