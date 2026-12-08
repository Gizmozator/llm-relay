// #151: spoke-side self-use recognition. The owner's own traffic that the hub
// routes back onto this spoke's hardware must not be booked as fairness on the
// spoke (the hub already charges that account for it), so a served row whose
// hub-stamped fed_user equals the connection's hub-side owner name is dropped
// from BOTH sides of the spoke's double entry. These tests pin the rule, its
// NULL (old hub) fallback, and the pair-atomicity that keeps Net at 0.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// spokeSelfUseFixture: a spoke whose owner hosts the engine the hub routes to,
// and three hub connections that differ ONLY in what they learned about their
// hub-side identity. Every served row carries the same fed_user ("host") on the
// same owned engine with the same counts, so each fold that still counts a row
// shows up as a round number and any difference between the three connections
// is attributable to the identity column alone.
type spokeSelfUseFixture struct {
	db    *sql.DB
	host  int64 // local owner of the serving backend
	plain int64 // model on an UNOWNED backend
	// connMe: the hub echoed "host" — the row matches and is self-use.
	connMe int64
	// connOther: the hub echoed a different name — the documented limitation
	// (a differently-named account is not detected) and the row counts.
	connOther int64
	// connNull: the hub never echoed an identity (old hub) — counts as today.
	connNull int64
}

const spokeSelfUseRow = "host" // the hub-stamped consumer name on every row

func spokeSelfUse(t *testing.T) *spokeSelfUseFixture {
	t.Helper()
	d := migratedDB(t)
	host := fedUser(t, d, "host")

	ownedBe, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	mOwned, err := store.CreateModel(d, ownedBe.ID, "up", "local")
	if err != nil {
		t.Fatal(err)
	}
	plainBe, err := store.CreateBackend(d, "shared", "http://shared:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mPlain, err := store.CreateModel(d, plainBe.ID, "up2", "unowned")
	if err != nil {
		t.Fatal(err)
	}

	mk := func(label, hubOwner string) int64 {
		c, err := store.CreateHubConnection(d, label, "https://"+label+".example.fi", "fed-tok-"+label, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetHubConnectionOwnerName(d, c.ID, hubOwner); err != nil {
			t.Fatal(err)
		}
		conn := c.ID
		// The spoke's own metering shape for hub-routed traffic: a served row
		// with no local user, the hub-stamped consumer name, and the connection
		// it arrived on.
		insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: mOwned.ID,
			FedDirection: "served", FedUser: spokeSelfUseRow, FedConnID: &conn,
			Prompt: 100, Completion: 20, CostTotal: 500})
		return conn
	}
	f := &spokeSelfUseFixture{db: d, host: host, plain: mPlain.ID}
	f.connMe = mk("hub-me", "host")
	f.connOther = mk("hub-other", "someone-else")
	f.connNull = mk("hub-null", "") // never learned
	return f
}

func totalsByUser(t *testing.T, d *sql.DB, userID int64) map[string]store.FedUserTotal {
	t.Helper()
	all, err := store.FedUserTotals(context.Background(), d, ago(30*24*time.Hour), "", userID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.FedUserTotal{}
	for _, e := range all {
		out[e.User] = e
	}
	return out
}

// TestFedUserTotalsSpokeSelfUse is the acceptance matrix: the matched row is
// invisible on both sides, the unmatched row and the never-learned row are
// counted exactly as today, and the ledger still balances.
func TestFedUserTotalsSpokeSelfUse(t *testing.T) {
	f := spokeSelfUse(t)
	byName := totalsByUser(t, f.db, 0)

	// The owner is credited served for the two rows that still count, NOT for
	// the self-use row.
	if h := byName["host"]; h.Served.Prompt != 200 || h.Served.Completion != 40 {
		t.Errorf("host served = %+v, want 200/40 (the self-use row excluded)", h)
	}
	// Each surviving row lands its consumed half on its own federation account.
	if e := byName[store.FedConnVirtualUser("hub-other")]; e.Consumed.Prompt != 100 {
		t.Errorf("Federation - hub-other = %+v, want consumed 100", e)
	}
	if e := byName[store.FedConnVirtualUser("hub-null")]; e.Consumed.Prompt != 100 {
		t.Errorf("Federation - hub-null = %+v, want consumed 100 (NULL owner = today)", e)
	}
	// The self-use connection's account never appears: neither side moved.
	if e, ok := byName[store.FedConnVirtualUser("hub-me")]; ok {
		t.Errorf("self-use federation account present (%+v), want absent", e)
	}
	if e := byName[store.FedVirtualUser]; e.UserID != 0 {
		t.Errorf("plain Federation bucket = %+v, want no entry", e)
	}
	// Balance: every surviving fold is a pair, so the ledger nets to zero.
	var served, consumed int64
	for _, e := range byName {
		served += e.Served.Prompt
		consumed += e.Consumed.Prompt
	}
	if served != consumed {
		t.Errorf("ledger does not balance: served %d, consumed %d", served, consumed)
	}
	// The owner's Net is untouched by the self-use traffic: they are neither a
	// contributor nor a consumer for serving themselves.
	if h := byName["host"]; h.Served.Prompt-h.Consumed.Prompt != 200 {
		t.Errorf("host net = %d, want 200 (self-use contributes nothing)",
			h.Served.Prompt-h.Consumed.Prompt)
	}
}

// TestFedUserTotalsSpokeSelfUsePair pins the pair-atomicity the rule exists
// for: a row that stops counting on one side but not the other would move a
// gross column and break Net. Same database, same rows — the ONLY change is the
// connection learning its hub-side owner name — so every difference below is
// attributable to the rule, and both gross columns must move by exactly the
// same bucket.
func TestFedUserTotalsSpokeSelfUsePair(t *testing.T) {
	f := spokeSelfUse(t)
	// Forget what the "hub-me" connection learned: that is today's behaviour.
	if err := store.SetHubConnectionOwnerName(f.db, f.connMe, ""); err != nil {
		t.Fatal(err)
	}
	before := totalsByUser(t, f.db, 0)
	if e := before[store.FedConnVirtualUser("hub-me")]; e.Consumed.Prompt != 100 {
		t.Fatalf("baseline: hub-me consumed = %d, want 100 (the row counts before the rule bites)",
			e.Consumed.Prompt)
	}
	if err := store.SetHubConnectionOwnerName(f.db, f.connMe, spokeSelfUseRow); err != nil {
		t.Fatal(err)
	}
	after := totalsByUser(t, f.db, 0)

	const row = int64(100)
	hBefore, hAfter := before["host"], after["host"]
	if d := hBefore.Served.Prompt - hAfter.Served.Prompt; d != row {
		t.Errorf("owner served moved by %d, want exactly %d (the served half)", d, row)
	}
	if hBefore.Consumed != hAfter.Consumed {
		t.Errorf("owner consumed moved (%+v -> %+v), want untouched", hBefore.Consumed, hAfter.Consumed)
	}
	// The served half moved by exactly the one row on EVERY axis — a fold that
	// dropped more (or less) than the matched row would show up here.
	wantServed := store.FedCounts{Requests: hBefore.Served.Requests - 1, Prompt: hBefore.Served.Prompt - row,
		Completion: hBefore.Served.Completion - 20, CostMicro: hBefore.Served.CostMicro - 500}
	if hAfter.Served != wantServed {
		t.Errorf("owner served = %+v, want %+v", hAfter.Served, wantServed)
	}
	fBefore := before[store.FedConnVirtualUser("hub-me")]
	fAfter := after[store.FedConnVirtualUser("hub-me")]
	if d := fBefore.Consumed.Prompt - fAfter.Consumed.Prompt; d != row {
		t.Errorf("federation consumed moved by %d, want exactly %d (the consumed half)", d, row)
	}
	if fBefore.Served.Prompt != fAfter.Served.Prompt {
		t.Errorf("federation served moved (%d -> %d), want untouched",
			fBefore.Served.Prompt, fAfter.Served.Prompt)
	}
	// Net stays 0 for the self-use traffic on both accounts: the two halves
	// cancel, so neither side of the double entry is left standing alone.
	if net := hAfter.Served.Prompt - hAfter.Consumed.Prompt; net != 200 {
		t.Errorf("owner net = %d, want 200 (unchanged by the self-use row)", net)
	}
	// Everything else is byte-identical: the rule touches the matched pair and
	// nothing else. ("host" is exempt — its served half moving by exactly the
	// row is asserted above, and its consumed half likewise.)
	for name, b := range before {
		a, ok := after[name]
		if name == store.FedConnVirtualUser("hub-me") {
			if ok {
				t.Errorf("self-use account still in the ledger after the rule: %+v", a)
			}
			continue
		}
		if name == "host" {
			continue
		}
		if !ok {
			t.Fatalf("%s vanished from the ledger: %+v", name, b)
		}
		if a != b {
			t.Errorf("%s changed beyond the self-use pair: %+v -> %+v", name, b, a)
		}
	}
}

// TestFedUserTotalsSpokeSelfUseUnownedBackend pins the second EXISTS term: an
// UNOWNED serving backend is never credited by the hub-owner pass, so dropping
// its row from the incoming pass alone would move one gross column and shift
// the ledger's balance gap. Such a row keeps today's behaviour on both folds.
func TestFedUserTotalsSpokeSelfUseUnownedBackend(t *testing.T) {
	f := spokeSelfUse(t)
	conn := f.connMe
	insertFed(t, f.db, &store.UsageEvent{UserID: 0, ModelID: f.plain,
		FedDirection: "served", FedUser: spokeSelfUseRow, FedConnID: &conn, Prompt: 7})

	e := totalsByUser(t, f.db, 0)[store.FedConnVirtualUser("hub-me")]
	// Only the unowned row survives (consumed 7); the matched row on the OWNED
	// backend is still excluded — the two rows in one bucket are separated by
	// the serving backend's owner, which is exactly what keeps the pair atomic.
	if e.Consumed.Prompt != 7 || e.Served.Prompt != 0 {
		t.Errorf("hub-me bucket = %+v, want consumed 7 / served 0", e)
	}
}

// TestFedUserTotalsSpokeSelfUseScoped pins the personal view: a scoped query
// folds the hub-owner pass but skips the box-level incoming pass, so without
// the same guard there the owner's own page would still show them as a net
// contributor for self-use.
func TestFedUserTotalsSpokeSelfUseScoped(t *testing.T) {
	f := spokeSelfUse(t)
	view, err := store.FedUserTotals(context.Background(), f.db, ago(30*24*time.Hour), "", f.host)
	if err != nil {
		t.Fatal(err)
	}
	if len(view) != 1 || view[0].User != "host" {
		t.Fatalf("scoped view = %+v, want only host", view)
	}
	if view[0].Served.Prompt != 200 {
		t.Errorf("scoped host served = %d, want 200 (self-use excluded here too)", view[0].Served.Prompt)
	}
}

// TestFedUserTotalsSpokeSelfUseWindow pins that the guard survives the bounded
// (calendar-month) window shape: the predicate is appended before the `until`
// bound, so a bounded window must not drop it.
func TestFedUserTotalsSpokeSelfUseWindow(t *testing.T) {
	f := spokeSelfUse(t)
	until := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	for _, e := range totalsByUserWindow(t, f.db, ago(30*24*time.Hour), until) {
		if e.User == store.FedConnVirtualUser("hub-me") {
			t.Errorf("bounded window re-admitted the self-use row: %+v", e)
		}
	}
}

func totalsByUserWindow(t *testing.T, d *sql.DB, since, until string) map[string]store.FedUserTotal {
	t.Helper()
	all, err := store.FedUserTotals(context.Background(), d, since, until, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.FedUserTotal{}
	for _, e := range all {
		out[e.User] = e
	}
	return out
}

// TestFedUserTotalsHubUnchangedBySelfUse: a hub has no hub_connections rows, so
// the new predicate must be vacuous there — a stamped consumed row on hub
// hardware keeps crediting exactly as before.
func TestFedUserTotalsHubUnchangedBySelfUse(t *testing.T) {
	d := migratedDB(t)
	alice := fedUser(t, d, "alice")
	be, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &alice)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up", "local")
	if err != nil {
		t.Fatal(err)
	}
	peerID := int64(3)
	insertFed(t, d, &store.UsageEvent{UserID: alice, ModelID: m.ID,
		FedDirection: "consumed", FedPeerID: &peerID, FedUser: "alice", Prompt: 40})

	if e := totalsByUser(t, d, 0)["alice"]; e.Consumed.Prompt != 40 {
		t.Errorf("hub-side alice consumed = %d, want 40 (the spoke rule must not reach a hub)",
			e.Consumed.Prompt)
	}
}
