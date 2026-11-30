// scan2 #74: group_by=session/ip bucket on client-influenced values (the
// client's X-Session-Id — normalized at the proxy seam, still whatever the
// client mints), so the materialized bucket list needs a hard bound.
// The cap must cut the LIST (truncated=true) while totals stay exact.
package store

import (
	"context"
	"strconv"
	"testing"

	"llm-relay/internal/db"
)

func TestSummarizeUsageGroupCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cap.db")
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

	for i := 0; i < 5; i++ {
		ev := &UsageEvent{
			TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200,
			SessionID: "sess-" + strconv.Itoa(i),
		}
		if err := InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	f := &UsageFilter{AllUsers: true}
	totals, groups, truncated, err := SummarizeUsage(context.Background(), d, f, "session")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 || !truncated {
		t.Errorf("groups = %d truncated = %v, want 3/true past a cap of 3", len(groups), truncated)
	}
	if totals.Requests != 5 {
		t.Errorf("totals = %d, want 5 (totals stay exact past the cap)", totals.Requests)
	}
	// Under the cap: honest truncated=false.
	totals2, groups2, truncated2, err := SummarizeUsage(context.Background(), d, &UsageFilter{AllUsers: true, Session: "sess-1"}, "session")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups2) != 1 || truncated2 || totals2.Requests != 1 {
		t.Errorf("single-bucket summary = %d groups truncated=%v totals=%d, want 1/false/1",
			len(groups2), truncated2, totals2.Requests)
	}
}
