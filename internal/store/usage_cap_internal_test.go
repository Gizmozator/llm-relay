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

// The by-user dimension must keep the same cap contract as the other
// dimensions (#150 gives it its own query): the cap cuts the LIST
// (truncated=true) while totals stay exact. Five DISTINCT users here, so this
// pins the plain contract; the fold interaction is the sibling test below.
func TestSummarizeUsageUserGroupCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cap-user.db")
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
		u, err := CreateUser(d, "user"+strconv.Itoa(i), "", "hash", "user")
		if err != nil {
			t.Fatal(err)
		}
		if err := InsertUsage(d, &UsageEvent{
			TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200, UserID: u.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	totals, groups, truncated, err := SummarizeUsage(context.Background(), d,
		&UsageFilter{AllUsers: true}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 || !truncated {
		t.Errorf("groups = %d truncated = %v, want 3/true past a cap of 3", len(groups), truncated)
	}
	if totals.Requests != 5 {
		t.Errorf("totals = %d, want 5 (totals stay exact past the cap)", totals.Requests)
	}
}

// The fold-vs-cap interaction the by-user dimension adds (#150 review): the cap
// bounds DISTINCT USER IDS, not the label buckets they fold into, so a fold
// that straddles the cut is only PARTLY materialised — where the generic path
// drops whole label buckets. Totals stay exact either way and `truncated` says
// the list is short. This is the pinned behaviour (docs/api-contract.md,
// group_by=user); changing it must change that line too.
func TestSummarizeUsageUserGroupCapFoldsPartially(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cap-fold.db")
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

	// Four deleted accounts (four ids, ONE label) and two live ones. The scan
	// orders by username then id, so the empty usernames — the deleted ids —
	// come first: the cap of 3 spends itself on three of the four deleted ids,
	// and the cut lands before a single live account is read.
	insert := func(userID int64) {
		if err := InsertUsage(d, &UsageEvent{
			TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200, UserID: userID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		u, err := CreateUser(d, "ghost"+strconv.Itoa(i), "", "hash", "user")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`DELETE FROM users WHERE id=?`, u.ID); err != nil {
			t.Fatal(err)
		}
		insert(u.ID)
	}
	for i := 0; i < 2; i++ {
		u, err := CreateUser(d, "live"+strconv.Itoa(i), "", "hash", "user")
		if err != nil {
			t.Fatal(err)
		}
		insert(u.ID)
	}

	totals, groups, truncated, err := SummarizeUsage(context.Background(), d,
		&UsageFilter{AllUsers: true}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Error("truncated = false with six ids past a cap of 3")
	}
	if totals.Requests != 6 {
		t.Errorf("totals = %d, want 6 (totals stay exact past the cap)", totals.Requests)
	}
	if len(groups) != 1 || groups[0].Key != DeletedUserLabel {
		t.Fatalf("groups = %+v, want only the %q fold", groups, DeletedUserLabel)
	}
	// The fold is partial: three of the four deleted ids made it in, the
	// fourth is beyond the cut. A whole-bucket drop would read 0/absent here.
	if groups[0].Requests != 3 {
		t.Errorf("%q bucket = %d requests, want 3 of the 4 deleted ids (partial fold)",
			DeletedUserLabel, groups[0].Requests)
	}
}
