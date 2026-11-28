// Server-owned backends (ticket #47): the catalog frame's server-owned flag
// (derived from backends.owner_user_id IS NULL), its persistence on
// materialized rows (models.server_owned), the spoke group fold, and the
// fairness-ledger exemption — a hub-owned server model is free for every
// member of the hub's federation family, while every boundary crossing
// (another spoke's model, even a server-owned one) stays billed.
package store_test

import (
	"testing"
	"time"

	"llm-relay/internal/store"
)

// TestUpsertFedModelServerOwned proves the flag persists through BOTH arms
// of the materialization upsert: a fresh insert lands it, a re-push flips it
// (the hub moved the model to/from an owned backend), and a frame without
// the claim (old peer) clears it back to billed.
func TestUpsertFedModelServerOwned(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "hub-fed", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/srvmodel", UpstreamModel: "srv", ServerOwned: true}
	if err := store.UpsertFedModel(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var so int
	if err := d.QueryRow(`SELECT server_owned FROM models WHERE name='hub/srvmodel'`).Scan(&so); err != nil {
		t.Fatal(err)
	}
	if so != 1 {
		t.Fatalf("server_owned = %d after insert, want 1", so)
	}
	// Re-push with the claim dropped (owner set on the hub, or an old hub
	// that never sends the flag): the row flips back to billed.
	in.ServerOwned = false
	if err := store.UpsertFedModel(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT server_owned FROM models WHERE name='hub/srvmodel'`).Scan(&so); err != nil {
		t.Fatal(err)
	}
	if so != 0 {
		t.Fatalf("server_owned = %d after re-push without the claim, want 0", so)
	}
	// Local rows never carry the flag: CreateModel leaves the default 0.
	lb, err := store.CreateBackend(d, "local", "http://local:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(d, lb.ID, "up", "localmodel")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT server_owned FROM models WHERE id=?`, lm.ID).Scan(&so); err != nil {
		t.Fatal(err)
	}
	if so != 0 {
		t.Fatalf("local row server_owned = %d, want 0 (local truth is owner_user_id)", so)
	}
}

// TestCatalogShareableServerOwned proves the flag is DERIVED from the
// backend owner on both publish paths: unowned backend → server-owned,
// owned backend → not, on the spoke push and the hub push alike.
func TestCatalogShareableServerOwned(t *testing.T) {
	d := migratedDB(t)
	owner := fedUser(t, d, "gpuowner")
	freeBe, err := store.CreateBackend(d, "server-box", "http://free:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mFree, err := store.CreateModel(d, freeBe.ID, "up", "freesrv")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, mFree.ID)
	ownedBe, err := store.CreateBackendWithOwner(d, "gpu-box", "http://gpu:8080", "", &owner)
	if err != nil {
		t.Fatal(err)
	}
	mOwned, err := store.CreateModel(d, ownedBe.ID, "up", "ownedmodel")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, mOwned.ID)

	spoke, err := store.ListSpokeShareable(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(spoke) != 2 {
		t.Fatalf("spoke shareable = %d, want 2", len(spoke))
	}
	for _, m := range spoke {
		want := m.Name == "freesrv"
		if m.ServerOwned != want {
			t.Errorf("spoke shareable %s: ServerOwned=%v, want %v", m.Name, m.ServerOwned, want)
		}
	}

	// Hub push to a peer: same derivation through ListHubShareable.
	peer, _, err := store.CreatePeer(d, "spoke-a", owner)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := store.ListHubShareable(d, peer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hub) != 2 {
		t.Fatalf("hub shareable = %d, want 2", len(hub))
	}
	for _, m := range hub {
		want := m.Name == "freesrv"
		if m.ServerOwned != want {
			t.Errorf("hub shareable %s: ServerOwned=%v, want %v", m.Name, m.ServerOwned, want)
		}
	}
}

// TestSpokePublishGroupServerOwnedFold pins the merged-group honesty rule:
// the pool claims server-owned only when EVERY shareable member is
// unowned — one owned member would bill the hub's consumer for capacity
// whose owner earns nothing.
func TestSpokePublishGroupServerOwnedFold(t *testing.T) {
	d := migratedDB(t)
	owner := fedUser(t, d, "gpuowner")
	freeA, err := store.CreateBackend(d, "free-a", "http://a:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	freeB, err := store.CreateBackend(d, "free-b", "http://b:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	gpu, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &owner)
	if err != nil {
		t.Fatal(err)
	}
	mA, err := store.CreateModel(d, freeA.ID, "upa", "pool-a")
	if err != nil {
		t.Fatal(err)
	}
	mB, err := store.CreateModel(d, freeB.ID, "upb", "pool-b")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{mA.ID, mB.ID} {
		fedAll(t, d, id)
	}

	// All-unowned pool → the merged entry is server-owned.
	newGroup(t, d, "free-pool", mA.ID, mB.ID)
	set, _, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) != 1 || set[0].Name != "free-pool" {
		t.Fatalf("publish set = %+v, want the single merged free-pool entry", set)
	}
	if !set[0].ServerOwned {
		t.Error("all-unowned group entry not flagged server-owned")
	}

	// A mixed pool (one owned member, one unowned): the claim dies
	// (AND-fold). A model may sit in only one group, so these are fresh
	// rows, not the free-pool members.
	mC, err := store.CreateModel(d, gpu.ID, "upc", "pool-c")
	if err != nil {
		t.Fatal(err)
	}
	// A second unowned model for the mixed pool.
	mD, err := store.CreateModel(d, freeB.ID, "upd", "pool-d")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{mC.ID, mD.ID} {
		fedAll(t, d, id)
	}
	newGroup(t, d, "mixed-pool", mD.ID, mC.ID)
	set, _, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	var mixed *store.CatalogShareableModel
	for i := range set {
		if set[i].Name == "mixed-pool" {
			mixed = &set[i]
		}
	}
	if mixed == nil {
		t.Fatal("mixed-pool entry missing from publish set")
	}
	if mixed.ServerOwned {
		t.Error("group with an owned member must NOT claim server-owned")
	}
}

// TestFedUserTotalsServerOwnedExemption is the spoke-side charge-zeroing
// matrix over the fairness ledger (pass 4): a local user spending on
//
//   - hub:// server-owned row  → FREE (hub family: nobody pays, nobody earns)
//   - hub:// user-owned row    → consumed (as today)
//   - peer:// server-owned row → consumed (crossing to another spoke is a
//     boundary crossing: metered normally)
//   - local unowned backend    → invisible (free for the box's own users)
//
// and the usage rows themselves keep their nominal cost (the rows exist —
// the exemption is a ledger fold, not a metering change).
func TestFedUserTotalsServerOwnedExemption(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	hubBe, err := store.EnsureSyntheticBackend(d, "hub-fed", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	freeIn := store.FedModelInput{Name: "hub/free", UpstreamModel: "free", ServerOwned: true}
	paidIn := store.FedModelInput{Name: "hub/paid", UpstreamModel: "paid", ServerOwned: false}
	if err := store.UpsertFedModel(d, hubBe.ID, freeIn); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, hubBe.ID, paidIn); err != nil {
		t.Fatal(err)
	}
	var mFree, mPaid int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/free'`).Scan(&mFree); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/paid'`).Scan(&mPaid); err != nil {
		t.Fatal(err)
	}
	// Another spoke's server-owned model, relayed via the hub: flagged, but
	// on a peer://c1.<p> backend — the boundary rule keeps it billed.
	peerBe, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURLVia(1, 7))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, peerBe.ID,
		store.FedModelInput{Name: "hub-slug/bob/pool", UpstreamModel: "pool", ServerOwned: true}); err != nil {
		t.Fatal(err)
	}
	var mPeer int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub-slug/bob/pool'`).Scan(&mPeer); err != nil {
		t.Fatal(err)
	}
	// Local unowned backend (server-owned on THIS box): free for its users.
	plain, err := store.CreateBackend(d, "local", "http://local:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mLocal, err := store.CreateModel(d, plain.ID, "up", "localmodel")
	if err != nil {
		t.Fatal(err)
	}

	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mFree, Prompt: 100, Completion: 50, CostTotal: 900})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mPaid, Prompt: 10, Completion: 5, CostTotal: 90})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mPeer, Prompt: 7, Completion: 3, CostTotal: 70})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mLocal.ID, Prompt: 5, Completion: 2, CostTotal: 50})

	since := ago(30 * 24 * time.Hour)
	all, err := store.FedUserTotals(d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]store.FedUserTotal{}
	for _, e := range all {
		byName[e.User] = e
	}
	a := byName["alice"]
	// Only the paid hub row and the relayed peer row charge alice.
	if a.Consumed.Prompt != 17 || a.Consumed.Completion != 8 || a.Consumed.CostMicro != 160 {
		t.Errorf("alice consumed = %+v, want prompt 17 / completion 8 / cost 160 (paid + peer only)", a.Consumed)
	}
	if a.Served.Prompt != 0 {
		t.Errorf("alice served = %+v, want 0", a.Served)
	}
	f := byName[store.FedVirtualUser+" - hub 1"]
	// The virtual federation account carries the served half of BOTH
	// charged rows (paid hub + relayed peer): the double entry stays
	// balanced, the free hub row moved neither side.
	if f.Served.Prompt != 17 || f.Served.Completion != 8 {
		t.Errorf("Federation served = %+v, want prompt 17 / completion 8 (paid + peer)", f.Served)
	}
	// The usage rows survive with their nominal costs (info, not ledger).
	var n int
	var cost int64
	if err := d.QueryRow(`SELECT COUNT(*), COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE model_id=?`, mFree).Scan(&n, &cost); err != nil {
		t.Fatal(err)
	}
	if n != 1 || cost != 900 {
		t.Errorf("free-model usage rows = %d cost %d, want 1 row keeping its 900 nominal cost", n, cost)
	}

	// The consumed slice (the fairness page's consumed view) agrees with the
	// ledger: the free hub row is out, the paid hub row and the peer row stay.
	slice, err := store.FedConsumedSlice(d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(slice) != 1 || slice[0].Counts.Prompt != 17 {
		t.Errorf("FedConsumedSlice = %+v, want one entry (alice, prompt 17)", slice)
	}
}

// TestFedRedCheckServerOwnedFree proves the bite: with a red limit that the
// paid traffic alone would NOT trip but paid+free WOULD, the free
// server-owned consumption never pushes the account red (the ledger is
// silent on the consume side, so the red gate cannot see it).
func TestFedRedCheckServerOwnedFree(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	hubBe, err := store.EnsureSyntheticBackend(d, "hub-fed", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, hubBe.ID,
		store.FedModelInput{Name: "hub/free", UpstreamModel: "free", ServerOwned: true}); err != nil {
		t.Fatal(err)
	}
	var mFree int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/free'`).Scan(&mFree); err != nil {
		t.Fatal(err)
	}
	// 1000 micro-units of free consumption: over a 500-unit red limit it
	// must not trip, because the ledger never sees it.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mFree, Prompt: 100, CostTotal: 1000})
	cfg := store.FedRedLimitConfig{Limit: 0.0005, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	blocked, _, err := store.FedRedCheck(d, cfg, alice, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if blocked {
		t.Error("free server-owned consumption tripped the red limit; the ledger must stay silent on it")
	}
}
