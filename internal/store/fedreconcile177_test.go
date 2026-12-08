// #177: OWN and Local must never both claim one usage row.
//
// The store-level reconciliation identity (`spend == consumed + Own + Local +
// stampedServed`, pinned by TestReconcile146LedgerAccountsForSpend) double-counts
// a row when the backend that served it has NO fairness owner any more while the
// row still carries a #173 `served_owner_user_id` stamp — the admin cleared the
// owner (`SetBackendOwner(..., nil)`) or deleted the owning account
// (`DeleteUser` clears `backends.owner_user_id` for every backend it held):
//
//   - the hub's OWN read resolves the owner as `COALESCE(b.owner_user_id,
//     u.served_owner_user_id)` (#175), so with the live owner gone it falls back
//     to the stamp and claims the row for the former owner;
//   - the Local read asked only the LIVE join for `b.owner_user_id IS NULL`,
//     which is now true, so it claimed the same row as server-owned capacity.
//
// One row, two columns, and the identity's right-hand side overshoots `spend`.
// The same split had an older, wider arm: a stamped CROSS-USER row on a
// cleared-owner backend is booked by the ledger (pass 3 reads the stamp, #173)
// *and* claimed by Local — the ledger reads the stamp, Local read the live join.
//
// The rule that closes both arms: **a row carrying a stamp is not server-owned
// capacity.** The stamp is written only for a backend that HAD an owner at write
// time (`ServedOwnerOf` refuses an unowned or synthetic backend), so a stamped
// row is evidence that someone's hardware served it — the owner is merely no
// longer in the live join. Local's set is "consumption on the relay's own
// unowned engines", and this row was never that. Excluding stamped rows from
// Local is one-sided: every row it drops is claimed by exactly one other term —
// OWN when the stamp names the consumer, the ledger's cross-user pass when it
// names someone else — so the exclusion removes an overlap without opening a
// gap. The shape matrix behind that claim is the fixture below.
package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// clearedOwner177 is the reported shape at store level: a hub, a backend that
// belonged to the consuming account and one that belonged to another, both
// since cleared, each with the rows written while the owner was still live.
type clearedOwner177 struct {
	d        *sql.DB
	ownerA   int64 // former owner of `otherBE`
	userB    int64 // the consumer: former owner of `ownBE`
	ownBE    int64 // formerly B's backend, now ownerless
	ownModel int64
	otherBE  int64 // formerly A's backend, now ownerless
	otherMod int64
}

func setupClearedOwner177(t *testing.T) clearedOwner177 {
	t.Helper()
	c := clearedOwner177{d: migratedDB(t)}
	c.ownerA = fedUser(t, c.d, "host")
	c.userB = fedUser(t, c.d, "spender")
	b, err := store.CreateBackendWithOwner(c.d, "was-spender", "http://was-spender:8080", "", &c.userB)
	if err != nil {
		t.Fatal(err)
	}
	c.ownBE = b.ID
	m, err := store.CreateModel(c.d, b.ID, "up-own", "spent-model")
	if err != nil {
		t.Fatal(err)
	}
	c.ownModel = m.ID
	o, err := store.CreateBackendWithOwner(c.d, "was-host", "http://was-host:8080", "", &c.ownerA)
	if err != nil {
		t.Fatal(err)
	}
	c.otherBE = o.ID
	m2, err := store.CreateModel(c.d, o.ID, "up-host", "host-model")
	if err != nil {
		t.Fatal(err)
	}
	c.otherMod = m2.ID
	return c
}

// The three rows of the report, written while both backends still had owners:
// a stamped self-use row and an unstamped one on B's own backend, and a stamped
// cross-user row on A's.
const (
	clearedStampedSelfMicro  int64 = 90 // stamp = B → OWN's set
	clearedUnstampedMicro    int64 = 80 // no stamp → Local's set, and nothing else's
	clearedStampedCrossMicro int64 = 75 // stamp = A ≠ B → the ledger's cross-user pass
)

func (c clearedOwner177) seed(t *testing.T) {
	t.Helper()
	insertFed(t, c.d, &store.UsageEvent{UserID: c.userB, ModelID: c.ownModel,
		CostTotal: clearedStampedSelfMicro, ServedOwner: ptrInt64(c.userB)})
	insertFed(t, c.d, &store.UsageEvent{UserID: c.userB, ModelID: c.ownModel,
		CostTotal: clearedUnstampedMicro})
	insertFed(t, c.d, &store.UsageEvent{UserID: c.userB, ModelID: c.otherMod,
		CostTotal: clearedStampedCrossMicro, ServedOwner: ptrInt64(c.ownerA)})
}

func (c clearedOwner177) clear(t *testing.T) {
	t.Helper()
	if _, err := store.SetBackendOwner(c.d, c.ownBE, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBackendOwner(c.d, c.otherBE, nil); err != nil {
		t.Fatal(err)
	}
}

// The bug and its fix in one fixture: after the owner is cleared, each of the
// three rows must be claimed by exactly ONE term of the identity.
func TestReconcile177ClearedOwnerRowIsClaimedOnce(t *testing.T) {
	c := setupClearedOwner177(t)
	c.seed(t)
	since := ago(30 * 24 * time.Hour)

	// While the owners are live: BOTH rows on B's own backend are self-use (the
	// join names B for the unstamped one too), the cross-user row is the ledger's,
	// and Local claims nothing — no backend here is ownerless yet.
	own, local, _ := contextMicro(t, c.d, c.userB, since)
	if want := clearedStampedSelfMicro + clearedUnstampedMicro; own != want || local != 0 {
		t.Fatalf("before the clear: own=%d local=%d, want %d/0", own, local, want)
	}
	if got := consumedOf(t, c.d, c.userB, since); got != clearedStampedCrossMicro {
		t.Fatalf("before the clear: consumed=%d, want %d (pass 3, the live join)",
			got, clearedStampedCrossMicro)
	}

	c.clear(t)

	// After it: OWN keeps the stamped self-use row through the #175 stamp
	// fallback, Local keeps ONLY the unstamped row, and the ledger keeps the
	// cross-user row through #173's stamp. Nothing is claimed twice.
	own, local, served := contextMicro(t, c.d, c.userB, since)
	if own != clearedStampedSelfMicro {
		t.Errorf("own after the clear = %d, want %d — the stamp still names this account, "+
			"so OWN must keep the row (#175)", own, clearedStampedSelfMicro)
	}
	if local != clearedUnstampedMicro {
		t.Errorf("local after the clear = %d, want %d — a stamped row is not server-owned "+
			"capacity: the stamp is proof an owner's hardware served it (#177)",
			local, clearedUnstampedMicro)
	}
	consumed := consumedOf(t, c.d, c.userB, since)
	if consumed != clearedStampedCrossMicro {
		t.Errorf("consumed after the clear = %d, want %d (the ledger reads the stamp, #173)",
			consumed, clearedStampedCrossMicro)
	}
	spend := spendOf(t, c.d, c.userB, since, "")
	if got := consumed + own + local + served; got != spend {
		t.Errorf("reconciliation broke: consumed(%d)+own(%d)+local(%d)+served(%d)=%d, Total=%d (leftover %d)",
			consumed, own, local, served, got, spend, spend-got)
	}
}

// The exclusion must stay one-sided: an UNSTAMPED row on a backend that also
// carries stamped history is still server-owned consumption, and nothing else
// claims it. A predicate that excludes a whole backend once any of its rows is
// stamped drops this row and the identity under-counts.
func TestReconcile177UnstampedRowOnStampedBackendStaysLocal(t *testing.T) {
	c := setupClearedOwner177(t)
	c.seed(t)
	c.clear(t)
	since := ago(30 * 24 * time.Hour)

	rows, err := store.FedServerOwnedUsageHub(context.Background(), c.d, since, "", c.userB)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Counts.CostMicro != clearedUnstampedMicro ||
		rows[0].Counts.Requests != 1 {
		t.Fatalf("local = %+v, want exactly the unstamped row (%d micro, 1 req) — the backend "+
			"carrying stamped rows must not lose its unstamped history too (#177)",
			rows, clearedUnstampedMicro)
	}
}

// Severity pin: the double-count is a display-column overlap, not a billing
// error. Every row here is stamped, so clearing the backend owner moves the
// OWN/Local columns and must not move the ledger by a single micro-unit — the
// red limit gates on that ledger alone.
func TestReconcile177LedgerDoesNotMoveWhenOwnerIsCleared(t *testing.T) {
	c := setupClearedOwner177(t)
	c.seed(t)
	since := ago(30 * 24 * time.Hour)

	before, err := json.Marshal(mustTotals(t, c.d, since))
	if err != nil {
		t.Fatal(err)
	}
	c.clear(t)
	after, err := json.Marshal(mustTotals(t, c.d, since))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("the ledger moved when the backend owner was cleared:\nbefore: %s\nafter:  %s",
			before, after)
	}
	// And the columns really did move — otherwise this pin would be passing on
	// a fixture that never reaches the overlap.
	_, local, _ := contextMicro(t, c.d, c.userB, since)
	if local != clearedUnstampedMicro {
		t.Errorf("local = %d, want %d — the unstamped row must still be claimed, so the "+
			"ledger pin above is not passing on an empty column", local, clearedUnstampedMicro)
	}
}
