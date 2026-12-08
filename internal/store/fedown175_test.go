// #175: the hub's OWN column must survive the death of the backend row.
//
// The column resolved the fairness owner ONLY through usage_log → models →
// backends, so hard-deleting a backend erased self-use history the data could
// still prove: on a live hub, 72,487 rows / 6.51 EUR left the column in one
// admin click while the ledger — which reads the #173 stamp at the same
// precedence — did not move by a micro-unit. The hub variant now reads the
// owner the way the ledger does: the join first, the row's own
// `served_owner_user_id` stamp when the join cannot resolve.
//
// The counter-cases are the point. A row with neither is still not claimed
// ("an unprovable row is not claimed" is #136's standing rule, and a display
// column that invents usage is worse than one that admits a gap), the spoke
// variant keeps its INNER join for the #136 reason the stamp cannot argue
// with, and the JOIN still outranks the stamp when the two disagree — the
// same precedence #173 pinned for the ledger, because a column that disagreed
// with the ledger about who owned a backend would be a second, contradictory
// answer to one question.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// ownEntry finds one account's OWN entry, or nil when the column does not
// claim anything for them.
func ownEntry(t *testing.T, rows []store.FedOwnUsageEntry, user int64) *store.FedOwnUsageEntry {
	t.Helper()
	for i := range rows {
		if rows[i].UserID == user {
			return &rows[i]
		}
	}
	return nil
}

// ownFixture writes an owned backend with two stamped self-use rows and one
// unstamped one (the shape a row written before migration 0046 ran keeps).
func ownFixture(t *testing.T, d *sql.DB) (host int64, backendID, modelID int64) {
	t.Helper()
	host = fedUser(t, d, "owner")
	b, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: m.ID,
			Prompt: 100, Completion: 10, CostTotal: 500, ServedOwner: ptrInt64(host)})
	}
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: m.ID,
		Prompt: 7, CostTotal: 11})
	return host, b.ID, m.ID
}

var ownSince = ago(30 * 24 * time.Hour)

func TestFedOwnUsageHubSurvivesBackendDeletion(t *testing.T) {
	d := migratedDB(t)
	host, backendID, modelID := ownFixture(t, d)

	before, err := store.FedOwnUsageHub(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e := ownEntry(t, before, host)
	if e == nil || e.Counts.Requests != 3 || e.Counts.CostMicro != 1011 {
		t.Fatalf("own before delete = %+v, want 3 req / 1011 (all rows resolve through the join)", e)
	}

	// The admin path: DeleteBackend refuses while the backend still has
	// catalog models, so this is the real deletion order.
	if err := store.DeleteModel(d, modelID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackend(d, backendID); err != nil {
		t.Fatal(err)
	}

	after, err := store.FedOwnUsageHub(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e = ownEntry(t, after, host)
	if e == nil {
		t.Fatal("own vanished with the backend row — the stamp carries the same owner and the " +
			"ledger already reads it; the column must not forget provable self-use (#175)")
	}
	if e.Counts.Requests != 2 || e.Counts.CostMicro != 1000 || e.Counts.Prompt != 200 {
		t.Errorf("own after delete = %+v, want the 2 stamped rows (2 req / 200p / 1000)", e.Counts)
	}
}

// The unstamped half of the fixture is the counter-case: a row whose model
// row is gone AND whose stamp is NULL (written before migration 0046, or on a
// backend the stamp refused) is not claimed. LEFT joins must not turn "unknown"
// into "mine".
func TestFedOwnUsageHubUnprovableRowStillDropped(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "ghost")
	b, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: host, ModelID: m.ID, Prompt: 42, CostTotal: 90})
	if err := store.DeleteModel(d, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackend(d, b.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := store.FedOwnUsageHub(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e := ownEntry(t, rows, host); e != nil {
		t.Errorf("unprovable row claimed as own: %+v — want nothing", e)
	}
}

// The join OUTRANKS the stamp. A backend re-pointed at another account makes
// the join name Y while the stamp still says X; claiming the row for X anyway
// would give the same box two contradictory answers to "who owned this" —
// the exact split #173 refused for the ledger. Neither account may claim it.
func TestFedOwnUsageHubJoinOutranksStamp(t *testing.T) {
	d := migratedDB(t)
	host, backendID, _ := ownFixture(t, d)
	newOwner := fedUser(t, d, "new-owner")
	if _, err := store.SetBackendOwner(d, backendID, &newOwner); err != nil {
		t.Fatal(err)
	}
	rows, err := store.FedOwnUsageHub(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e := ownEntry(t, rows, host); e != nil {
		t.Errorf("former owner still claims rows the join attributes to someone else: %+v", e)
	}
	if e := ownEntry(t, rows, newOwner); e != nil {
		t.Errorf("new owner claims traffic it never consumed: %+v", e)
	}
}

// The spoke variant keeps its INNER join (#136): a row whose model or backend
// row is gone cannot be PROVEN to have run on this box's engines, and the
// stamp is no argument — on a spoke these rows were never stamped from a local
// owned backend. Widening it here is what inflated OWN with hub-hosted traffic
// in the first place.
func TestFedOwnUsageSpokeStillDropsDeletedBackend(t *testing.T) {
	d := migratedDB(t)
	host, backendID, modelID := ownFixture(t, d)

	before, err := store.FedOwnUsageSpoke(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e := ownEntry(t, before, host); e == nil || e.Counts.Requests != 3 {
		t.Fatalf("spoke own before delete = %+v, want 3 req", e)
	}
	if err := store.DeleteModel(d, modelID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackend(d, backendID); err != nil {
		t.Fatal(err)
	}
	after, err := store.FedOwnUsageSpoke(context.Background(), d, ownSince, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e := ownEntry(t, after, host); e != nil {
		t.Errorf("spoke claimed an unprovable row after the delete: %+v — #136's INNER join must "+
			"stay, the #175 stamp fallback is hub-side only", e)
	}
}
