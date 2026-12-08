// Store-level tests for the fairness Local column (ticket #56): the
// server-owned rollups — hub: unowned backends (the relay's own engines);
// spoke: hub:// materialized rows flagged server_owned (the hub's
// family-free capacity) — and the display-only hard rule: the ledger must
// not move when server-owned traffic appears (it is the exact set the #47
// exemption folds out of the net).
package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestFedServerOwnedUsageHub(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	spender := fedUser(t, d, "spender")
	owned, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mOwned, err := store.CreateModel(d, owned.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	// An UNOWNED backend: the relay itself owns this capacity (#47) — the
	// hub Local set.
	server, err := store.CreateBackend(d, "relay-gpu", "http://relay-gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mServer, err := store.CreateModel(d, server.ID, "up2", "relay")
	if err != nil {
		t.Fatal(err)
	}
	// An UNOWNED SYNTHETIC backend: somebody else's capacity seen from
	// here — excluded even though it matches "no owner".
	synth, err := store.CreateBackend(d, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mSynth, err := store.CreateModel(d, synth.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}

	// host on the relay's backend: THE Local row (every FedCounts field
	// distinct so a dropped or crossed column cannot pass by coincidence).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mServer.ID,
		Prompt: 100, Completion: 20, Cached: 40, CacheWrite: 5, CostTotal: 300})
	// spender on the same backend: also Local — server-owned capacity is
	// everyone's family, not one account's.
	insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: mServer.ID,
		Prompt: 7, Completion: 1, CostTotal: 21})
	// self-use on OWNED hardware: the OWN column's set, not Local.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID, Prompt: 999})
	// cross-user on owned hardware: ledger material, not Local.
	insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: mOwned.ID, Prompt: 999})
	// unowned synthetic backend: remote capacity.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mSynth.ID, Prompt: 999})
	// stamped row on the relay's backend: federation, not Local.
	peerID := int64(3)
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mServer.ID,
		FedDirection: "consumed", FedPeerID: &peerID, Prompt: 999})
	// anonymous row on the relay's backend: no account to list.
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mServer.ID, Prompt: 999})
	// dangling model (row hard-deleted since): the predicate is
	// load-bearing, an unprovable row is not claimed (INNER join drops it).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: 999999, Prompt: 999})
	// out-of-window Local rows (before since, after until).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mServer.ID,
		TS: ago(40 * 24 * time.Hour), Prompt: 999})

	since := ago(30 * 24 * time.Hour)
	all, err := store.FedServerOwnedUsageHub(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("entries = %d, want host + spender: %+v", len(all), all)
	}
	want := store.FedServerOwnedEntry{UserID: host, User: "host",
		Counts: store.FedCounts{Requests: 1, Prompt: 100, Completion: 20,
			Cached: 40, CacheWrite: 5, CostMicro: 300}}
	if all[0] != want {
		t.Errorf("host local = %+v, want %+v", all[0], want)
	}

	// Scoped: each account sees only its own entry.
	one, err := store.FedServerOwnedUsageHub(context.Background(), d, since, "", spender)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].UserID != spender || one[0].Counts.Prompt != 7 {
		t.Errorf("scoped spender = %+v, want the spender entry (7p)", one)
	}
	one, err = store.FedServerOwnedUsageHub(context.Background(), d, since, "", host)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].UserID != host || one[0].Counts.Prompt != 100 {
		t.Errorf("scoped host = %+v, want the host entry", one)
	}

	// Bounded window (calendar-month shape): [30d ago, 10d ago) keeps only
	// the mid-window Local row.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mServer.ID,
		TS: ago(15 * 24 * time.Hour), Prompt: 7})
	bounded, err := store.FedServerOwnedUsageHub(context.Background(), d, since, ago(10*24*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) != 1 || bounded[0].Counts.Requests != 1 || bounded[0].Counts.Prompt != 7 {
		t.Errorf("bounded = %+v, want only the 15d-ago row (1req/7p)", bounded)
	}
}

func TestFedServerOwnedUsageSpoke(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	host := fedUser(t, d, "host")
	hubBe, err := store.CreateBackend(d, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mFree, err := store.CreateModel(d, hubBe.ID, "hub-free", "srvmodel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET server_owned=1 WHERE id=?`, mFree.ID); err != nil {
		t.Fatal(err)
	}
	// A plain hub:// model (flag off): billed normally, ledger material —
	// NOT the Local column's set (it is exactly the exemption's complement).
	mBill, err := store.CreateModel(d, hubBe.ID, "hub-bill", "billmodel")
	if err != nil {
		t.Fatal(err)
	}
	// A flagged peer:// row is ANOTHER spoke's capacity (scheme-scoped
	// exemption, #47): billed normally, never Local here.
	peerBe, err := store.CreateBackend(d, "peer-fed", store.PeerBackendURL(3), "")
	if err != nil {
		t.Fatal(err)
	}
	mPeer, err := store.CreateModel(d, peerBe.ID, "peer-free", "peermodel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET server_owned=1 WHERE id=?`, mPeer.ID); err != nil {
		t.Fatal(err)
	}
	// The box's own engine: the OWN column's set, never Local.
	own, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mOwn, err := store.CreateModel(d, own.ID, "up", "local")
	if err != nil {
		t.Fatal(err)
	}

	// alice on the hub's server-owned capacity: THE Local row.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mFree.ID,
		Prompt: 100, Completion: 20, Cached: 40, CacheWrite: 5, CostTotal: 300})
	// alice on a billed hub model: ledger consumed, not Local.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mBill.ID, Prompt: 999})
	// alice on a flagged peer:// model: another spoke's capacity, not Local.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mPeer.ID, Prompt: 999})
	// alice on the box's own engine: OWN, not Local.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mOwn.ID, Prompt: 999})
	// anonymous on the server-owned model: no account to list.
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mFree.ID, Prompt: 999})
	// out-of-window.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mFree.ID,
		TS: ago(40 * 24 * time.Hour), Prompt: 999})

	since := ago(30 * 24 * time.Hour)
	all, err := store.FedServerOwnedUsageSpoke(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("entries = %d, want only alice: %+v", len(all), all)
	}
	want := store.FedServerOwnedEntry{UserID: alice, User: "alice",
		Counts: store.FedCounts{Requests: 1, Prompt: 100, Completion: 20,
			Cached: 40, CacheWrite: 5, CostMicro: 300}}
	if all[0] != want {
		t.Errorf("alice local = %+v, want %+v", all[0], want)
	}

	one, err := store.FedServerOwnedUsageSpoke(context.Background(), d, since, "", host)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 0 {
		t.Errorf("scoped host = %+v, want empty", one)
	}
}

// HARD RULE pin: the Local column reads exactly the set the #47 exemption
// folds out of the ledger — adding server-owned traffic (hub: unowned
// backend; spoke: flagged hub:// row) must leave the fairness ledger
// byte-identical. If a mutation lets this traffic into the net, or drops
// the exemption, this test dies.
func TestFedUserTotalsUnchangedByServerOwned(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	server, err := store.CreateBackend(d, "relay-gpu", "http://relay-gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mServer, err := store.CreateModel(d, server.ID, "up", "relay")
	if err != nil {
		t.Fatal(err)
	}
	hubBe, err := store.CreateBackend(d, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mFree, err := store.CreateModel(d, hubBe.ID, "hub-free", "srvmodel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET server_owned=1 WHERE id=?`, mFree.ID); err != nil {
		t.Fatal(err)
	}
	since := ago(30 * 24 * time.Hour)
	before, err := json.Marshal(mustTotals(t, d, since))
	if err != nil {
		t.Fatal(err)
	}

	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mServer.ID,
		Prompt: 500, Completion: 90, CostTotal: 900})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mFree.ID, Prompt: 700})

	after, err := json.Marshal(mustTotals(t, d, since))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("ledger moved when server-owned traffic appeared:\nbefore: %s\nafter:  %s", before, after)
	}
	// And the Local columns really do see that traffic (the pin is not
	// passing because nothing was inserted): the hub variant reads the
	// unowned-backend row, the spoke variant the flagged hub:// row — each
	// exactly the complement of its own ledger exemption.
	hubLocal, err := store.FedServerOwnedUsageHub(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hubLocal) != 1 || hubLocal[0].UserID != alice || hubLocal[0].Counts.Prompt != 500 {
		t.Errorf("hub local = %+v, want alice's unowned-backend row", hubLocal)
	}
	spokeLocal, err := store.FedServerOwnedUsageSpoke(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(spokeLocal) != 1 || spokeLocal[0].UserID != alice || spokeLocal[0].Counts.Prompt != 700 {
		t.Errorf("spoke local = %+v, want alice's flagged hub:// row", spokeLocal)
	}
}
