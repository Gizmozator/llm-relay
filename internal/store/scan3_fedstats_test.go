// Scan-3 store batch (#136), federation rollups: the synthetic-backend
// exclusions the ledger's own conventions imply but three reads left open —
// the spoke OWN join claimed rows it could not prove local, the hub-owner
// serving credit could pay a local owner for remote capacity, and the
// consumed slice double-counted the hub's stamped rows.
package store_test

import (
	"testing"
	"time"

	"llm-relay/internal/store"
)

// #136: a spoke's OWN column must not claim a row whose model/backend was
// hard-deleted. The usual cause of a dangling model_id is exactly a pruned
// materialized row — hub-hosted traffic — and the old LEFT join counted
// every unprovable row as local, inflating Own with the hub's capacity.
func TestFedOwnUsageSpokeDroppedSyntheticRow(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	hubBe, err := store.CreateBackend(d, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mHub, err := store.CreateModel(d, hubBe.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}
	localBe, err := store.CreateBackend(d, "local", "http://local:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mLocal, err := store.CreateModel(d, localBe.ID, "local-up", "mine")
	if err != nil {
		t.Fatal(err)
	}
	// Spoke consumption of a hub-hosted model is an UNSTAMPED row — while
	// the row exists the synthetic exclusion drops it; after the teardown
	// hard-deletes the model and backend it must STAY dropped.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mHub.ID, Prompt: 999})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mLocal.ID, Prompt: 7})
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, mHub.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM backends WHERE id=?`, hubBe.ID); err != nil {
		t.Fatal(err)
	}
	all, err := store.FedOwnUsageSpoke(d, ago(24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].UserID != alice || all[0].Counts.Prompt != 7 {
		t.Fatalf("own = %+v, want alice 7p only (the dangling hub-hosted row is not provable local)", all)
	}
}

// #136: the hub-owner serving credit (fed_peer_id NULL ⇒ "this box's
// hardware served") must never pay a local owner for a SYNTHETIC backend —
// SetBackendOwner allows stamping one, but the traffic ran on the partner's
// engines, and crediting it inflates the owner's Net on remote capacity.
func TestFedUserTotalsOwnerSyntheticServed(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	hubBe, err := store.CreateBackendWithOwner(d, "hub-fed", store.FedHubBaseURL, "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mHub, err := store.CreateModel(d, hubBe.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}
	// A served row with no peer stamp riding a synthetic backend (the
	// shape the old owner pass happily credited).
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mHub.ID,
		FedDirection: "served", FedUser: "hub-alice", Prompt: 50})
	all, err := store.FedUserTotals(d, ago(24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.UserID == host && e.Served.Prompt != 0 {
			t.Fatalf("host credited served %+v for synthetic capacity, want none", e.Served)
		}
	}
}

// #136: FedConsumedSlice is the consumed view of FedUserTotals pass 4,
// which counts only UNSTAMPED rows (the spoke meters its own users
// normally). A hub also has synthetic backends whose consumption IS
// stamped — without the same fed_direction = ” predicate the slice and
// the ledger net disagree on a hub, double-counting those rows.
func TestFedConsumedSliceSkipsStamped(t *testing.T) {
	d := migratedDB(t)
	a := fedUser(t, d, "alice")
	peerBe, err := store.CreateBackend(d, "peer", store.PeerBackendURL(3), "")
	if err != nil {
		t.Fatal(err)
	}
	mPeer, err := store.CreateModel(d, peerBe.ID, "peer-up", "pm")
	if err != nil {
		t.Fatal(err)
	}
	// Unstamped (spoke shape): counted.
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: mPeer.ID, Prompt: 10})
	// Stamped consumed (hub shape): already in the ledger via the stamp —
	// must NOT also land in this view.
	peerID := int64(7)
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: mPeer.ID,
		FedDirection: "consumed", FedPeerID: &peerID, Prompt: 500})
	all, err := store.FedConsumedSlice(d, ago(24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Counts.Prompt != 10 {
		t.Fatalf("slice = %+v, want alice 10p only (stamped row excluded)", all)
	}
}
