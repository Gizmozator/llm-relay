// #173: the fairness ledger must survive a model row's hard delete.
//
// The ledger's SERVED side is derived (usage_log → models → backends), while
// its CONSUMED side reads usage_log alone, and usage_log.model_id has no
// foreign key. So a `model.delete` (or the pre-#155 restart purge) used to
// delete one leg of a double entry and leave the other: the spender kept
// paying for traffic that credited nobody, their Net went negative, the red
// limit gates on that Net, and the table stopped balancing. The write-time
// stamp (migration 0046) is the ledger's memory of who served a request when
// the join can no longer say.
//
// The pins below all take the same shape: build a ledger that is correct while
// the model row lives, hard-delete the row, and require the SAME numbers.
// "Correct before" is as load-bearing as "correct after" — a pass that credited
// nothing to begin with would pass a naive after-only test.
package store_test

import (
	"context"
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

// ownedModel makes `owner` the fairness owner of a local backend with one
// model on it, and returns the model id.
func ownedModel(t *testing.T, d *sql.DB, name string, owner int64) int64 {
	t.Helper()
	b, err := store.CreateBackendWithOwner(d, "be-"+name, "http://127.0.0.1:1", "", &owner)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, name+"-up", name)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// totals reads the whole ledger and returns it keyed by user id.
func totals(t *testing.T, d *sql.DB) map[int64]store.FedUserTotal {
	t.Helper()
	rows, err := store.FedUserTotals(context.Background(), d, "0000-01-01T00:00:00Z", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[int64]store.FedUserTotal, len(rows))
	for _, r := range rows {
		out[r.UserID] = r
	}
	return out
}

func netOf(m map[int64]store.FedUserTotal, id int64) int64 {
	e, ok := m[id]
	if !ok {
		return 0
	}
	return e.Served.CostMicro - e.Consumed.CostMicro
}

// ledgerBalanced is the property the whole table exists for: every consumed
// micro-unit has a served counterpart somewhere. A single unpaired leg is the
// defect.
func ledgerBalanced(t *testing.T, m map[int64]store.FedUserTotal) {
	t.Helper()
	var sum int64
	for _, e := range m {
		sum += e.Served.CostMicro - e.Consumed.CostMicro
	}
	if sum != 0 {
		t.Errorf("ledger does not balance: nets sum to %d micro-units, want 0 (%v)", sum, m)
	}
}

// The hub-owner pass (#12): a fed consumed row with no peer to credit was
// served by this box's hardware, so the serving backend's owner earns it.
// Deleting the model row must not take that credit away.
func TestFedUserTotalsSurvivesModelRowDeath(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	spender := fedUser(t, d, "spender")
	mdl := ownedModel(t, d, "served-1", host)

	insertFed(t, d, &store.UsageEvent{
		UserID: spender, ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 1000, Prompt: 10,
		ServedOwner: &host, // what Handler.record stamps
	})

	before := totals(t, d)
	if got := before[host].Served.CostMicro; got != 1000 {
		t.Fatalf("host served = %d while the model row lives, want 1000", got)
	}
	if got := before[spender].Consumed.CostMicro; got != 1000 {
		t.Fatalf("spender consumed = %d, want 1000", got)
	}
	ledgerBalanced(t, before)

	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, mdl); err != nil {
		t.Fatal(err)
	}
	after := totals(t, d)
	if got := after[host].Served.CostMicro; got != 1000 {
		t.Errorf("host served = %d after the model row was hard-deleted, want 1000 — "+
			"the served leg vanished while the consumed leg stayed charged (#173)", got)
	}
	if got := after[spender].Consumed.CostMicro; got != 1000 {
		t.Errorf("spender consumed = %d after the delete, want 1000", got)
	}
	if n := netOf(after, spender); n != -1000 {
		t.Errorf("spender net = %d, want -1000 (their debt is real; it is the credit that was missing)", n)
	}
	if n := netOf(after, host); n != 1000 {
		t.Errorf("host net = %d, want 1000", n)
	}
	ledgerBalanced(t, after)
}

// The same hole on the local pass: a plain row from one account to another's
// hardware folds BOTH halves from one row, so a dead model row never broke the
// balance — it silently deleted a fairness event, shrinking the Total column
// for both accounts.
func TestFedUserTotalsLocalPassSurvivesModelRowDeath(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "lhost")
	spender := fedUser(t, d, "lspender")
	mdl := ownedModel(t, d, "local-1", host)

	insertFed(t, d, &store.UsageEvent{
		UserID: spender, ModelID: mdl, Endpoint: "chat",
		CostTotal: 700, Prompt: 7, ServedOwner: &host,
	})
	before := totals(t, d)
	if before[host].Served.CostMicro != 700 || before[spender].Consumed.CostMicro != 700 {
		t.Fatalf("before the delete: host served %d, spender consumed %d, want 700/700",
			before[host].Served.CostMicro, before[spender].Consumed.CostMicro)
	}

	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, mdl); err != nil {
		t.Fatal(err)
	}
	after := totals(t, d)
	if after[host].Served.CostMicro != 700 || after[spender].Consumed.CostMicro != 700 {
		t.Errorf("after the delete: host served %d, spender consumed %d, want 700/700 (#173)",
			after[host].Served.CostMicro, after[spender].Consumed.CostMicro)
	}
	ledgerBalanced(t, after)
}

// Self-use must stay invisible on BOTH sides after the delete. This is the
// shape that punishes an account for serving itself: pass 1 drops the consumed
// half when the serving backend is the spender's own, and it must recognize
// that through the stamp too — otherwise the resurrected served half has no
// partner and Net goes NEGATIVE for traffic the account generated for itself.
func TestFedUserTotalsSelfUseStaysInvisibleAfterDelete(t *testing.T) {
	d := migratedDB(t)
	self := fedUser(t, d, "selfhost")
	mdl := ownedModel(t, d, "own-1", self)

	insertFed(t, d, &store.UsageEvent{
		UserID: self, ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 500, Prompt: 5, ServedOwner: &self,
	})
	before := totals(t, d)
	if e, ok := before[self]; ok && (e.Served.CostMicro != 0 || e.Consumed.CostMicro != 0) {
		t.Fatalf("self-use moved a gross column before the delete: %+v", e)
	}
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, mdl); err != nil {
		t.Fatal(err)
	}
	after := totals(t, d)
	if n := netOf(after, self); n != 0 {
		t.Errorf("self-use net = %d after the delete, want 0 — the red limit computes its "+
			"cutoff from this Net, so a nonzero value can cut an account off /v1 for "+
			"serving itself (#173)", n)
	}
	if e, ok := after[self]; ok && (e.Served.CostMicro != 0 || e.Consumed.CostMicro != 0) {
		t.Errorf("self-use gross columns moved after the delete: %+v", e)
	}
}

// The stamp is a fallback, never an invention: a row whose model row is gone
// AND that carries no stamp (history written before this release) must behave
// byte-for-byte as it does today — the consumed half charged, the served half
// uncredited. Restoring those rows is the operator's repair (re-point them at
// a stub backend), not the ledger guessing an owner.
func TestFedUserTotalsUnstampedOrphanUnchanged(t *testing.T) {
	d := migratedDB(t)
	spender := fedUser(t, d, "orphan-spender")
	mdl := ownedModel(t, d, "doomed", fedUser(t, d, "doomed-host"))
	insertFed(t, d, &store.UsageEvent{
		UserID: spender, ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 300, Prompt: 3,
	})
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, mdl); err != nil {
		t.Fatal(err)
	}
	m := totals(t, d)
	if got := m[spender].Consumed.CostMicro; got != 300 {
		t.Errorf("unstamped orphan: consumed = %d, want 300 (pass 1 reads usage_log alone)", got)
	}
	for _, e := range m {
		if e.Served.CostMicro != 0 {
			t.Errorf("unstamped orphan credited %d served to %s; the stamp must never guess",
				e.Served.CostMicro, e.User)
		}
	}
}

// The stamp must not double-count with the join: a live model row is attributed
// through the join, and a stamp that DISAGREES with it (a backend re-pointed at
// another account after the fact) does not add a second credit. The join wins.
func TestFedUserTotalsJoinWinsOverStamp(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "real-host")
	wrong := fedUser(t, d, "wrong-host")
	mdl := ownedModel(t, d, "joined", host)

	insertFed(t, d, &store.UsageEvent{
		UserID: fedUser(t, d, "spender2"), ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 400, Prompt: 4, ServedOwner: &wrong,
	})
	m := totals(t, d)
	if got := m[host].Served.CostMicro; got != 400 {
		t.Errorf("join: host served = %d, want 400", got)
	}
	if e, ok := m[wrong]; ok && e.Served.CostMicro != 0 {
		t.Errorf("a disagreeing stamp credited %d to %s; the join must win while the rows live",
			e.Served.CostMicro, e.User)
	}
}

// A backend RE-POINTED at another account after the fact (`SetBackendOwner`)
// is the case the stamp must never override: the join wins on BOTH sides of the
// pair. Pass 1 dropping the spender's consumed half because the STAMP still
// names them, while the hub-owner pass credits the join's NEW owner, is one leg
// of the double entry again — the #173 defect wearing a different hat.
func TestFedUserTotalsRepointedBackendStillBalances(t *testing.T) {
	d := migratedDB(t)
	x := fedUser(t, d, "x")
	y := fedUser(t, d, "y")
	mdl := ownedModel(t, d, "repoint", x)

	// Written as self-use: x spent on x's own hardware, stamp x.
	insertFed(t, d, &store.UsageEvent{
		UserID: x, ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 1000, Prompt: 10, ServedOwner: &x,
	})
	before := totals(t, d)
	if n := netOf(before, x); n != 0 {
		t.Fatalf("self-use net = %d before the re-point, want 0", n)
	}

	if _, err := d.Exec(`UPDATE backends SET owner_user_id=?
		WHERE id=(SELECT backend_id FROM models WHERE id=?)`, y, mdl); err != nil {
		t.Fatal(err)
	}
	after := totals(t, d)
	if got := after[y].Served.CostMicro; got != 1000 {
		t.Errorf("new owner served = %d after the re-point, want 1000", got)
	}
	if got := after[x].Consumed.CostMicro; got != 1000 {
		t.Errorf("spender consumed = %d after the re-point, want 1000 — the stamp says self-use, "+
			"but the join names a different owner and the join wins (#173)", got)
	}
	ledgerBalanced(t, after)
}

// The mirror case: the backend becomes UNOWNED (an account deleted, #47's
// server-owned shape). The join then names nobody, so the stamp decides — and
// both sides must reach the same verdict, or one gross column moves alone.
func TestFedUserTotalsUnownedBackendFallsBackConsistently(t *testing.T) {
	d := migratedDB(t)
	x := fedUser(t, d, "x2")
	mdl := ownedModel(t, d, "unown", x)
	insertFed(t, d, &store.UsageEvent{
		UserID: x, ModelID: mdl, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 800, Prompt: 8, ServedOwner: &x,
	})
	if _, err := d.Exec(`UPDATE backends SET owner_user_id=NULL
		WHERE id=(SELECT backend_id FROM models WHERE id=?)`, mdl); err != nil {
		t.Fatal(err)
	}
	after := totals(t, d)
	if n := netOf(after, x); n != 0 {
		t.Errorf("net = %d with the backend unowned and the stamp naming the spender, want 0 — "+
			"pass 1 and the hub-owner pass must fall back to the stamp identically (#173)", n)
	}
	if e, ok := after[x]; ok && (e.Served.CostMicro != 0 || e.Consumed.CostMicro != 0) {
		t.Errorf("gross columns moved: %+v", e)
	}
	ledgerBalanced(t, after)
}

// #136 stays enforced through the stamp: a SYNTHETIC backend's owner is never
// credited with local serving, and a row that outlives its materialized model
// row must not sneak past that rule via the fallback. The stamp is NULL for
// these rows by construction (store.ServedOwnerOf), so the ledger has nothing
// to fall back to.
func TestFedUserTotalsSyntheticNeverStamped(t *testing.T) {
	d := migratedDB(t)
	owner := fedUser(t, d, "peer-owner")
	spender := fedUser(t, d, "hub-spender")
	b, err := store.CreateBackendWithOwner(d, "peer-be", "peer://7", "", &owner)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	if store.ServedOwnerOf(b) != nil {
		t.Fatal("ServedOwnerOf stamped a synthetic backend: #136 forbids crediting a " +
			"local account with served for a partner's hardware")
	}
	insertFed(t, d, &store.UsageEvent{
		UserID: spender, ModelID: m.ID, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: 250, Prompt: 2,
		ServedOwner: store.ServedOwnerOf(b),
	})
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	mm := totals(t, d)
	if e, ok := mm[owner]; ok && e.Served.CostMicro != 0 {
		t.Errorf("synthetic backend's owner credited %d served after the row died, want 0",
			e.Served.CostMicro)
	}
}
