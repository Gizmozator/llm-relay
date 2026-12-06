// The Total column's bucket-cap contract (#146 review): when the cap bites,
// FedUserSpend reports it — it does NOT fail (the column is display-only and
// the fairness handlers must keep serving the ledger) and it does NOT hand
// back a partial list (a missing account would read as "spent nothing").
//
// The cap is a `var` for exactly this test (the same shape as
// usage_cap_internal_test.go): the real bound is 10 000 spending accounts, a
// fixture no unit test will build.
package store

import (
	"context"
	"testing"

	"llm-relay/internal/db"
)

func TestFedUserSpendBucketCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedspend-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	old := usageGroupCap
	usageGroupCap = 3
	defer func() { usageGroupCap = old }()

	for i := int64(1); i <= 5; i++ {
		ev := &UsageEvent{
			TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200,
			UserID: i, CostTotal: 10,
		}
		if err := InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}

	// Past the cap: truncated=true, an EMPTY list, and no error.
	rows, truncated, err := FedUserSpend(context.Background(), d, "", "", 0, true)
	if err != nil {
		t.Fatalf("the cap must not fail the endpoint (it is a display-only column): %v", err)
	}
	if !truncated {
		t.Errorf("truncated = false, want true past a cap of 3 (5 spending accounts)")
	}
	if len(rows) != 0 {
		t.Errorf("rows = %d, want 0 — a partial list under-reports, which is the whole thing #146 is about", len(rows))
	}

	// Under the cap (one account): honest truncated=false and the figure is there.
	one, truncated2, err := FedUserSpend(context.Background(), d, "", "", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if truncated2 {
		t.Errorf("truncated = true for a single-account window")
	}
	if len(one) != 1 || one[0].UserID != 2 || one[0].Counts.CostMicro != 10 {
		t.Errorf("scoped spend = %+v, want account 2 with 10", one)
	}
}
