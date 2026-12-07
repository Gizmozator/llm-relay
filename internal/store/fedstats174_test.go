// #174: an account that hosts a spoke AND uses it through the hub is serving
// itself, and the hub's ledger must say so the way it says so for its own
// hardware — invisible on BOTH sides, so neither gross column moves.
//
// Before the fix the hub charged the account `consumed` for the request and
// then credited the SAME account `served` as the peer's owner. Net cancelled,
// but the panel showed a debt for self-supplied capacity that could not be
// explained by OWN (the hub's OWN wants a plain row on a non-synthetic
// backend, #136) — the reader saw "consumed 1.41" for traffic the account
// generated for itself on its own machine.
//
// The pair names the consumer in two different places (`user_id` on the
// consumed row, the stamped `fed_user` NAME on the mirror), so the tests below
// always stamp both — a mirror written without `fed_user` is a different case
// with a different answer, and it has its own test.
//
// The counter-cases are as load-bearing as the fix: ordinary cross-account
// federation must be untouched, and a row naming a peer that no longer exists
// must keep counting rather than vanish.
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

func TestFedUserTotalsOwnSpokePairIsSelfUse(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "spoke-owner")
	peer, _, err := store.CreatePeer(d, "own-spoke", self)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "consumed", FedPeerID: &p, CostTotal: 1000, Prompt: 10})
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &p, FedUser: "spoke-owner",
		FedCredit: true, CostTotal: 1000, Prompt: 10})

	m := totals(t, d)
	if e, ok := m[self]; ok && (e.Served.CostMicro != 0 || e.Consumed.CostMicro != 0) {
		t.Errorf("own-spoke pair moved a gross column: served=%d consumed=%d, want neither — "+
			"the account spent on capacity it owns (#174)", e.Served.CostMicro, e.Consumed.CostMicro)
	}
	if n := netOf(m, self); n != 0 {
		t.Errorf("own-spoke net = %d, want 0", n)
	}
	ledgerBalanced(t, m)
}

// Ordinary cross-account federation is byte-identical: A spends on B's spoke,
// A is charged and B earns. Nothing here is self-use, so both legs must still
// fold — dropping them would erase a real fairness event. This is the case a
// guard written as "the mirror's user_id is the peer's owner" (true of EVERY
// mirror) would silently destroy.
func TestFedUserTotalsOtherSpokeStillCounts(t *testing.T) {
	d := migratedDB(t)
	spender := fedUser(t, d, "spender")
	host := fedUser(t, d, "spoke-host")
	peer, _, err := store.CreatePeer(d, "their-spoke", host)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	insertFed(t, d, &store.UsageEvent{UserID: spender, Endpoint: "chat",
		FedDirection: "consumed", FedPeerID: &p, CostTotal: 1000, Prompt: 10})
	insertFed(t, d, &store.UsageEvent{UserID: host, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &p, FedUser: "spender",
		FedCredit: true, CostTotal: 1000, Prompt: 10})

	m := totals(t, d)
	if got := m[spender].Consumed.CostMicro; got != 1000 {
		t.Errorf("spender consumed = %d, want 1000", got)
	}
	if got := m[host].Served.CostMicro; got != 1000 {
		t.Errorf("peer owner served = %d, want 1000", got)
	}
	if n := netOf(m, host); n != 1000 {
		t.Errorf("peer owner net = %d, want 1000", n)
	}
	ledgerBalanced(t, m)
}

// A mixed account — its own spoke AND someone else's — must drop only its own
// pair. This is the shape the maintainer's hub actually runs, and the reason the
// guard is per-row rather than "this account hosts a spoke, ignore its rows".
func TestFedUserTotalsMixedSpokesDropOnlyOwnPair(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "mixed")
	other := fedUser(t, d, "other-host")
	own, _, err := store.CreatePeer(d, "mine", self)
	if err != nil {
		t.Fatal(err)
	}
	theirs, _, err := store.CreatePeer(d, "theirs", other)
	if err != nil {
		t.Fatal(err)
	}
	mine, theirsID := own.ID, theirs.ID
	for _, p := range []int64{mine, theirsID} {
		insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
			FedDirection: "consumed", FedPeerID: &p, CostTotal: 500, Prompt: 5})
	}
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &mine, FedUser: "mixed",
		FedCredit: true, CostTotal: 500, Prompt: 5})
	insertFed(t, d, &store.UsageEvent{UserID: other, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &theirsID, FedUser: "mixed",
		FedCredit: true, CostTotal: 500, Prompt: 5})

	m := totals(t, d)
	if got := m[self].Consumed.CostMicro; got != 500 {
		t.Errorf("consumed = %d, want 500 (only the foreign peer's half survives)", got)
	}
	if got := m[self].Served.CostMicro; got != 0 {
		t.Errorf("served = %d, want 0 (the own-peer mirror is dropped with its pair)", got)
	}
	if n := netOf(m, self); n != -500 {
		t.Errorf("net = %d, want -500 — the foreign spend is a real debt (#174 must not hide it)", n)
	}
	if got := m[other].Served.CostMicro; got != 500 {
		t.Errorf("foreign host served = %d, want 500", got)
	}
	ledgerBalanced(t, m)
}

// A rename is self-service (#134) and `fed_user` is a frozen snapshot, so after
// a rename the mirror carries the OLD name while the consumed leg still matches
// by id. Matching the peer owner on `username` alone would split the pair — the
// consumed half dropped, the mirror counted, the ledger's nets summing
// positive — so the term reads the account's name TRAIL: `username` OR
// `previous_username` (migration 0039: the original name, stamped once).
func TestFedUserTotalsOwnSpokePairSurvivesRename(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "old-name")
	peer, _, err := store.CreatePeer(d, "renamed-spoke", self)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	pair := func(mirrorName string, cost int64) {
		insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
			FedDirection: "consumed", FedPeerID: &p, CostTotal: cost, Prompt: 1})
		insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
			FedDirection: "served", FedPeerID: &p, FedUser: mirrorName,
			FedCredit: true, CostTotal: cost, Prompt: 1})
	}
	pair("old-name", 500) // written before the rename

	if _, err := store.RenameUser(d, self, "new-name"); err != nil {
		t.Fatal(err)
	}
	pair("new-name", 300) // written after it

	m := totals(t, d)
	e := m[self]
	if e.Served.CostMicro != 0 || e.Consumed.CostMicro != 0 {
		t.Errorf("after a rename: served=%d consumed=%d, want neither — the mirror's frozen "+
			"consumer name must match the account's name TRAIL, not just its current name (#174)",
			e.Served.CostMicro, e.Consumed.CostMicro)
	}
	ledgerBalanced(t, m)
}

// `previous_username` is NOT unique (migration 0039 says so out loud: "al
// renames away and a fresh account later takes al"), and `p.owner_user_id =
// u.user_id` is true of EVERY mirror — so this name comparison is the only thing
// separating "this mirror credits my own spending" from "this mirror credits a
// stranger's". A stranger who currently holds the peer owner's ORIGINAL name
// must not have the owner's credit dropped as self-use: that is one leg alone,
// and Net goes NEGATIVE — the half the red limit gates on. The trail arm is
// therefore trusted only while no live account holds that name.
func TestFedUserTotalsOriginalNameTakenByStrangerKeepsPair(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "bob")
	peer, _, err := store.CreatePeer(d, "renamed-host", host)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	if _, err := store.RenameUser(d, host, "robert"); err != nil {
		t.Fatal(err)
	}
	// The freed original name is taken by an unrelated account, which then
	// spends on the host's spoke: a real cross-account pair whose mirror
	// carries the name "bob" — the peer owner's OLD name.
	stranger := fedUser(t, d, "bob")
	insertFed(t, d, &store.UsageEvent{UserID: stranger, Endpoint: "chat",
		FedDirection: "consumed", FedPeerID: &p, CostTotal: 1000, Prompt: 1})
	insertFed(t, d, &store.UsageEvent{UserID: host, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &p, FedUser: "bob",
		FedCredit: true, CostTotal: 1000, Prompt: 1})

	m := totals(t, d)
	if got := m[stranger].Consumed.CostMicro; got != 1000 {
		t.Errorf("stranger consumed = %d, want 1000", got)
	}
	if got := m[host].Served.CostMicro; got != 1000 {
		t.Errorf("host served = %d, want 1000 — the mirror credits a stranger who happens to hold "+
			"the owner's old name; dropping it leaves a debt with no credit (#174)", got)
	}
	ledgerBalanced(t, m)
}

// The named residual, pinned rather than hidden: a row written under an
// INTERMEDIATE name (renamed twice, the row stamped between the two renames)
// matches neither end of the trail, so the mirror is counted while its consumed
// half stays dropped. The direction is a credit WITHOUT a debt — the account's
// Net goes positive, nobody is debited, and the red limit only ever fires on a
// negative Net — so this is accepted rather than chased with a usage_log
// self-join across a table that has no index to pair the legs on.
func TestFedUserTotalsOwnSpokeIntermediateNameResidual(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "first")
	peer, _, err := store.CreatePeer(d, "twice-renamed", self)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	if _, err := store.RenameUser(d, self, "second"); err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "consumed", FedPeerID: &p, CostTotal: 700, Prompt: 1})
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &p, FedUser: "second",
		FedCredit: true, CostTotal: 700, Prompt: 1})
	if _, err := store.RenameUser(d, self, "third"); err != nil {
		t.Fatal(err)
	}

	m := totals(t, d)
	e := m[self]
	if e.Consumed.CostMicro != 0 {
		t.Errorf("consumed = %d, want 0 (the consumed half matches by id)", e.Consumed.CostMicro)
	}
	if e.Served.CostMicro != 700 {
		t.Errorf("served = %d, want 700 — the accepted residual: an intermediate name matches "+
			"neither username nor previous_username, so the mirror stands alone (#174)", e.Served.CostMicro)
	}
	if n := netOf(m, self); n != 700 {
		t.Errorf("net = %d, want +700 — a credit without a debt; the red limit never fires on a positive Net", n)
	}
}

// A `fed_peer_id` naming a peer that no longer exists (a teardown that left the
// usage rows) keeps today's behaviour: EXISTS matches nothing, so the rows are
// NOT silently dropped from the ledger — an unprovable peer is not proof of
// self-use, and dropping one leg alone is the #173 failure class.
func TestFedUserTotalsDanglingPeerRowStillCounts(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "dangling")
	peer, _, err := store.CreatePeer(d, "gone", self)
	if err != nil {
		t.Fatal(err)
	}
	p := peer.ID
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "consumed", FedPeerID: &p, CostTotal: 600, Prompt: 6})
	insertFed(t, d, &store.UsageEvent{UserID: self, Endpoint: "chat",
		FedDirection: "served", FedPeerID: &p, FedUser: "dangling",
		FedCredit: true, CostTotal: 600, Prompt: 6})
	if _, err := d.Exec(`DELETE FROM peers WHERE id=?`, p); err != nil {
		t.Fatal(err)
	}
	m := totals(t, d)
	if got := m[self].Consumed.CostMicro; got != 600 {
		t.Errorf("consumed = %d, want 600 — an unprovable peer is not proof of self-use", got)
	}
	if got := m[self].Served.CostMicro; got != 600 {
		t.Errorf("served = %d, want 600 (both legs still fold together)", got)
	}
	if n := netOf(m, self); n != 0 {
		t.Errorf("net = %d, want 0", n)
	}
	ledgerBalanced(t, m)
}
