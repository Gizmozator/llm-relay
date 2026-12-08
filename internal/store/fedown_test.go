// Store-level tests for the fairness OWN column (ticket #29 as "Local",
// renamed OWN in #56): the self-use (hub) and box-local (spoke) rollups,
// their window parity with FedUserTotals, and the display-only hard rule —
// the ledger must not move when own-hardware traffic appears.
package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestFedOwnUsageHubSelfUse(t *testing.T) {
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
	plain, err := store.CreateBackend(d, "shared", "http://shared:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mPlain, err := store.CreateModel(d, plain.ID, "up2", "unowned")
	if err != nil {
		t.Fatal(err)
	}
	// An OWNED synthetic backend: the owner's hardware never served this
	// traffic (the remote side did), so it is not local even owner == consumer.
	synth, err := store.CreateBackendWithOwner(d, "hub-fed", store.FedHubBaseURL, "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mSynth, err := store.CreateModel(d, synth.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}

	// host self-use: THE Own row (every FedCounts field distinct so a
	// dropped or crossed column cannot pass by coincidence).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID,
		Prompt: 100, Completion: 20, Cached: 40, CacheWrite: 5, CostTotal: 300})
	// cross-user local traffic: ledger material, NOT hub Own.
	insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: mOwned.ID, Prompt: 999})
	// ownerless backend: nobody's owned hardware.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mPlain.ID, Prompt: 999})
	// synthetic self-use: remote hardware.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mSynth.ID, Prompt: 999})
	// stamped row of the host's own: federation, not local.
	peerID := int64(3)
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID,
		FedDirection: "consumed", FedPeerID: &peerID, Prompt: 999})
	// anonymous row on the owned backend: no account to list.
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mOwned.ID, Prompt: 999})
	// dangling model (row hard-deleted since): no owner to match, so it is
	// not self-use — the hub variant drops it (the INNER join is honest here).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: 999999, Prompt: 999})
	// out-of-window self-use rows (before since, after until).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID,
		TS: ago(40 * 24 * time.Hour), Prompt: 999})

	since := ago(30 * 24 * time.Hour)
	all, err := store.FedOwnUsageHub(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("entries = %d, want only the self-use host: %+v", len(all), all)
	}
	want := store.FedOwnUsageEntry{UserID: host, User: "host",
		Counts: store.FedCounts{Requests: 1, Prompt: 100, Completion: 20,
			Cached: 40, CacheWrite: 5, CostMicro: 300}}
	if all[0] != want {
		t.Errorf("host own = %+v, want %+v", all[0], want)
	}

	// Scoped: the spender has no self-use rows → no entry; the host gets
	// their own.
	one, err := store.FedOwnUsageHub(context.Background(), d, since, "", spender)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 0 {
		t.Errorf("scoped spender = %+v, want empty", one)
	}
	one, err = store.FedOwnUsageHub(context.Background(), d, since, "", host)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].UserID != host || one[0].Counts.Prompt != 100 {
		t.Errorf("scoped host = %+v, want the host entry", one)
	}

	// Bounded window (calendar-month shape): [30d ago, 10d ago) keeps only
	// the mid-window self-use row.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID,
		TS: ago(15 * 24 * time.Hour), Prompt: 7})
	bounded, err := store.FedOwnUsageHub(context.Background(), d, since, ago(10*24*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) != 1 || bounded[0].Counts.Requests != 1 || bounded[0].Counts.Prompt != 7 {
		t.Errorf("bounded = %+v, want only the 15d-ago row (1req/7p)", bounded)
	}
}

// TestFedOwnUsageWindowParity pins the window math against FedUserTotals:
// the same [since, until) bounds must keep exactly the same rows on both
// query families — a self-use row (Own only) and a cross-user row (ledger
// only) at identical timestamps.
func TestFedOwnUsageWindowParity(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	spender := fedUser(t, d, "spender")
	owned, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, owned.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	for _, ts := range []time.Duration{40 * 24 * time.Hour, 15 * 24 * time.Hour, 5 * 24 * time.Hour} {
		insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: m.ID, TS: ago(ts), Prompt: 1})
		insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: m.ID, TS: ago(ts), Prompt: 1})
	}
	since, until := ago(30*24*time.Hour), ago(10*24*time.Hour)

	local, err := store.FedOwnUsageHub(context.Background(), d, since, until, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(local) != 1 || local[0].UserID != host || local[0].Counts.Requests != 1 {
		t.Fatalf("own = %+v, want only the mid-window self-use row", local)
	}
	ledger, err := store.FedUserTotals(context.Background(), d, since, until, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ledger) != 2 {
		t.Fatalf("ledger = %+v, want host+spender from the mid-window row only", ledger)
	}
	for _, e := range ledger {
		if e.Served.Requests+e.Consumed.Requests != 1 {
			t.Errorf("ledger entry %s = %+v, want exactly the mid-window row", e.User, e)
		}
	}
}

func TestFedOwnUsageSpokeLocalBackends(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	alice := fedUser(t, d, "alice")
	owned, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mOwned, err := store.CreateModel(d, owned.ID, "up", "local")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := store.CreateBackend(d, "shared", "http://shared:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mPlain, err := store.CreateModel(d, plain.ID, "up2", "unowned")
	if err != nil {
		t.Fatal(err)
	}
	hubBe, err := store.CreateBackend(d, "hub-fed", store.FedHubBaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	mHub, err := store.CreateModel(d, hubBe.ID, "hub-up", "shared")
	if err != nil {
		t.Fatal(err)
	}

	// alice: cross-user local (host's engine) + ownerless local engine both
	// count as her Own on a spoke; the hub-hosted model does not.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mOwned.ID,
		Prompt: 30, Completion: 10, CostTotal: 300})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mPlain.ID,
		Prompt: 5, Completion: 2, CostTotal: 50})
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mHub.ID, Prompt: 999})
	// host self-use on their own engine.
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID, Prompt: 40})
	// incoming hub traffic (served row, no local user): not an account's usage.
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mOwned.ID,
		FedDirection: "served", FedUser: "hub-alice", Prompt: 999})
	// dangling model (row hard-deleted since): the INNER join drops it
	// (#136) — a deleted row cannot be PROVEN non-synthetic, and the usual
	// cause of a dangling model_id IS a pruned materialized (hub-hosted)
	// row, so claiming it as Own would book remote traffic as local.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: 999999, Prompt: 8})
	// out-of-window.
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: mOwned.ID,
		TS: ago(40 * 24 * time.Hour), Prompt: 999})

	since := ago(30 * 24 * time.Hour)
	all, err := store.FedOwnUsageSpoke(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("entries = %d, want alice + host: %+v", len(all), all)
	}
	byName := map[string]store.FedOwnUsageEntry{}
	for _, e := range all {
		byName[e.User] = e
	}
	a := byName["alice"]
	if a.UserID != alice || a.Counts.Requests != 2 || a.Counts.Prompt != 35 ||
		a.Counts.Completion != 12 || a.Counts.CostMicro != 350 {
		t.Errorf("alice own = %+v, want 2req/35p/12c/350micro (dangling model dropped)", a)
	}
	h := byName["host"]
	if h.UserID != host || h.Counts.Prompt != 40 {
		t.Errorf("host own = %+v, want 40p", h)
	}

	one, err := store.FedOwnUsageSpoke(context.Background(), d, since, "", alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].UserID != alice {
		t.Errorf("scoped alice = %+v, want only alice", one)
	}

	// Bounded window: [30d ago, 10d ago) excludes the "now" rows entirely.
	bounded, err := store.FedOwnUsageSpoke(context.Background(), d, since, ago(10*24*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) != 0 {
		t.Errorf("bounded = %+v, want empty (all rows are now or out-of-window)", bounded)
	}
}

// HARD RULE pin: Own is display-only. Adding self-use traffic (the exact
// set the Own column shows) must leave the fairness ledger byte-identical
// — served, consumed and therefore net never move. If a mutation folds
// Own into the ledger, this test dies.
func TestFedUserTotalsUnchangedBySelfUse(t *testing.T) {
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
	plain, err := store.CreateBackend(d, "shared", "http://shared:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mPlain, err := store.CreateModel(d, plain.ID, "up2", "unowned")
	if err != nil {
		t.Fatal(err)
	}
	// A ledger-visible cross-user flow first.
	insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: mOwned.ID,
		Prompt: 10, Completion: 5, CostTotal: 100})
	since := ago(30 * 24 * time.Hour)
	before, err := json.Marshal(mustTotals(t, d, since))
	if err != nil {
		t.Fatal(err)
	}

	// Now every shape of local traffic the column reads (hub + spoke sets).
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: mOwned.ID,
		Prompt: 500, Completion: 90, CostTotal: 900})
	insertFed(t, d, &store.UsageEvent{UserID: spender, ModelID: mPlain.ID, Prompt: 700})

	after, err := json.Marshal(mustTotals(t, d, since))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("ledger moved when local traffic appeared:\nbefore: %s\nafter:  %s", before, after)
	}
	// And the Own column really does see that traffic (the pin is not
	// passing because nothing was inserted).
	local, err := store.FedOwnUsageHub(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(local) != 1 || local[0].UserID != host || local[0].Counts.Prompt != 500 {
		t.Errorf("hub own = %+v, want the host self-use row", local)
	}
	spokeLocal, err := store.FedOwnUsageSpoke(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(spokeLocal) != 2 {
		t.Errorf("spoke own = %+v, want host + spender", spokeLocal)
	}
}

// mustTotals marshals the full fairness ledger for the byte-identity pin.
func mustTotals(t *testing.T, d *sql.DB, since string) any {
	t.Helper()
	totals, err := store.FedUserTotals(context.Background(), d, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return totals
}
