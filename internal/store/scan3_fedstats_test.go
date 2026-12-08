// Scan-3 store batch (#136), federation rollups: the synthetic-backend
// exclusions the ledger's own conventions imply but three reads left open —
// the spoke OWN join claimed rows it could not prove local, the hub-owner
// serving credit could pay a local owner for remote capacity, and the
// consumed slice double-counted the hub's stamped rows.
package store_test

import (
	"context"
	"errors"
	"strings"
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
	all, err := store.FedOwnUsageSpoke(context.Background(), d, ago(24*time.Hour), "", 0)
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
	all, err := store.FedUserTotals(context.Background(), d, ago(24*time.Hour), "", 0)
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
	all, err := store.FedConsumedSlice(context.Background(), d, ago(24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Counts.Prompt != 10 {
		t.Fatalf("slice = %+v, want alice 10p only (stamped row excluded)", all)
	}
}

// #136: the relay-filter map keys rows by BOTH the canonical name and the
// provider-derived wire name, and those can collide across rows of one
// origin (row A's wire name = row B's canonical name). The old unconditional
// last-row-wins let the later row silently overwrite the earlier one's admin
// state — a price-gated row could be re-advertised by a stranger key. The
// merge now keeps the more restrictive entry.
func TestFedBorrowedAdminCollisionKeepsRestrictive(t *testing.T) {
	d := migratedDB(t)
	be, err := store.CreateBackend(d, "peer-fed", store.PeerBackendURL(7), "")
	if err != nil {
		t.Fatal(err)
	}
	// Row A (lower id): canonical "beta", price-gated.
	gated, err := store.CreateModel(d, be.ID, "u-g", "beta")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET price_pending=1, fed_visibility='all' WHERE id=?`, gated.ID); err != nil {
		t.Fatal(err)
	}
	// Row B (higher id): canonical "alpha", wire name "beta" — its wire key
	// collides with A's canonical key.
	wire, err := store.CreateModel(d, be.ID, "u-w", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET fed_wire_name='beta', fed_visibility='all' WHERE id=?`, wire.ID); err != nil {
		t.Fatal(err)
	}
	flags, err := store.FedBorrowedAdmin(d)
	if err != nil {
		t.Fatal(err)
	}
	f := flags[7]["beta"]
	if f == nil {
		t.Fatal("collision key missing")
	}
	if !f.WithheldFor(9) {
		t.Fatal("the gated row must win the collision (WithheldFor true), not the enabled wire-keyed row")
	}
	// The non-colliding keys still resolve to their own rows.
	if flags[7]["alpha"] == nil || flags[7]["alpha"].WithheldFor(9) {
		t.Error(`"alpha" must map to the enabled row`)
	}
}

// #136: the store re-validates the peer name (trim, non-empty, rune cap)
// like every other user label in federation.go — the handler trim is not
// the contract, the store is.
func TestCreatePeerNameValidated(t *testing.T) {
	d := migratedDB(t)
	u := fedUser(t, d, "owner")
	if _, _, err := store.CreatePeer(d, "   ", u); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("blank name err = %v, want ErrInvalid", err)
	}
	if _, _, err := store.CreatePeer(d, strings.Repeat("x", 65), u); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("oversized name err = %v, want ErrInvalid", err)
	}
	p, _, err := store.CreatePeer(d, "  edge  ", u)
	if err != nil || p.Name != "edge" {
		t.Fatalf("padded name = %+v (%v), want stored trimmed", p, err)
	}
}
