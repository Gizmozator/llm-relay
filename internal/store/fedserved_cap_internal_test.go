// The bucket-cap contract of the spoke's "Served to hub users" read (#185).
//
// `fed_user` is a HUB-SUPPLIED string, not a local id: nothing on this box
// bounds how many distinct identities a peer can stamp onto served rows, so
// this was the one client-influenced grouping dimension with no cap. The
// convention it joins is `usageGroups`' (scan2 #74) and `FedUserSpend`'s
// (#146): read one row past the cap, materialize at most `usageGroupCap`, and
// say honestly that the list is short.
//
// Severity is bounded in practice — the number of buckets is the hub's user
// count and the hub is a semi-trusted peer — so this is the convention being
// made uniform, not a live slowdown.
//
// The cap is a `var` for exactly this test (the same shape as
// fedspend_cap_internal_test.go): the real bound is 10 000 hub identities, a
// fixture no unit test will build.
package store

import (
	"database/sql"
	"testing"

	"llm-relay/internal/db"
)

// servedAs writes one served row for one hub-stamped identity.
func servedAs(t *testing.T, d *sql.DB, fedUser string, prompt int64) {
	t.Helper()
	if err := InsertUsage(d, &UsageEvent{
		TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200,
		FedDirection: "served", FedUser: fedUser, Prompt: prompt, CostTotal: prompt,
	}); err != nil {
		t.Fatal(err)
	}
}

// shrinkCap sets the bucket cap for one test and puts it back.
func shrinkCap(t *testing.T, n int) {
	t.Helper()
	old := usageGroupCap
	usageGroupCap = n
	t.Cleanup(func() { usageGroupCap = old })
}

// Under the cap the read is untouched: every bucket, exact per-bucket counts,
// and truncated=false (the flag must not become "always true").
func TestFedServedBySourceUnderCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-under-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	servedAs(t, d, "hub-alice", 10)
	servedAs(t, d, "hub-alice", 1)
	servedAs(t, d, "hub-bob", 4)
	// A consumed row for the same identity must not join the served view.
	if err := InsertUsage(d, &UsageEvent{TS: "2026-11-28T12:00:00Z", Endpoint: "chat",
		Status: 200, FedDirection: "consumed", FedUser: "hub-alice", Prompt: 100}); err != nil {
		t.Fatal(err)
	}

	rows, truncated, err := FedServedBySource(d, "2026-01-01T00:00:00Z", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Errorf("truncated = true with 2 buckets under a cap of 3")
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
	}
	if rows[0].FedUser != "hub-alice" || rows[0].Counts.Requests != 2 || rows[0].Counts.Prompt != 11 ||
		rows[1].FedUser != "hub-bob" {
		t.Errorf("rows = %+v, want hub-alice (2 req / 11 prompt) then hub-bob", rows)
	}
}

// Past the cap: exactly `usageGroupCap` rows, truncated=true, and no error —
// and the rows that ARE returned stay complete. The LIMIT cuts whole buckets,
// never part of one, so a listed identity is never an under-count.
func TestFedServedBySourceOverCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-over-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	// Five identities, inserted in an order that is neither alphabetical nor
	// by size, so a missing ORDER BY cannot pass by luck.
	for _, u := range []struct {
		name   string
		prompt int64
	}{{"hub-zoe", 50}, {"hub-bob", 2}, {"hub-carl", 7}, {"hub-alice", 1}, {"hub-dave", 9}} {
		servedAs(t, d, u.name, u.prompt)
		servedAs(t, d, u.name, u.prompt) // two rows each: every bucket sums 2
	}

	rows, truncated, err := FedServedBySource(d, "2026-01-01T00:00:00Z", "", "")
	if err != nil {
		t.Fatalf("the cap must not fail the read (the panel still needs the rows it can show): %v", err)
	}
	if !truncated {
		t.Errorf("truncated = false, want true past a cap of 3 (5 hub identities) — a silent " +
			"short list is the under-report this ticket is about")
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want exactly the cap (3): %+v", len(rows), rows)
	}
	want := []string{"hub-alice", "hub-bob", "hub-carl"}
	for i, w := range want {
		if rows[i].FedUser != w {
			t.Errorf("rows[%d] = %q, want %q — the capped list must be the deterministic "+
				"alphabetical prefix, not an arbitrary subset", i, rows[i].FedUser, w)
		}
		if rows[i].Counts.Requests != 2 {
			t.Errorf("rows[%d] (%s) requests = %d, want 2 — a listed bucket must stay complete",
				i, w, rows[i].Counts.Requests)
		}
	}
}

// The cap is only meaningful if the cut is reproducible: the same rows must
// come back in the same order every time, and the set must be the alphabetical
// prefix (an arbitrary LIMIT subset would look stable and not be).
func TestFedServedBySourceCapOrderIsDeterministic(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-cap-order.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	names := []string{"hub-mall", "hub-alice", "hub-tom", "hub-bob", "hub-zoe", "hub-carl"}
	for i, n := range names {
		for j := 0; j <= i; j++ { // distinct sizes: no tie to hide behind
			servedAs(t, d, n, int64(i+1))
		}
	}

	var first []string
	for pass := 0; pass < 3; pass++ {
		rows, truncated, err := FedServedBySource(d, "2026-01-01T00:00:00Z", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !truncated {
			t.Fatalf("pass %d: truncated = false with 6 identities under a cap of 3", pass)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.FedUser)
		}
		if pass == 0 {
			first = got
			continue
		}
		if len(got) != len(first) {
			t.Fatalf("pass %d returned %d rows, pass 0 returned %d", pass, len(got), len(first))
		}
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("pass %d order = %v, pass 0 order = %v — the cut is not reproducible",
					pass, got, first)
			}
		}
	}
	want := []string{"hub-alice", "hub-bob", "hub-carl"}
	for i, w := range want {
		if first[i] != w {
			t.Errorf("prefix[%d] = %q, want %q", i, first[i], w)
		}
	}
}

// A read scoped to one identity is one bucket: it cannot be truncated, and the
// cap must not hide an identity that sits beyond the unscoped cut.
func TestFedServedBySourceScopedReadNeverTruncates(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-scoped-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 2)

	for _, n := range []string{"hub-alice", "hub-bob", "hub-carl"} {
		servedAs(t, d, n, 5)
	}

	// hub-carl is beyond the unscoped cut (cap 2 → alice, bob) but a scoped
	// read must still find it: the cap bounds the LIST, not who exists.
	rows, truncated, err := FedServedBySource(d, "2026-01-01T00:00:00Z", "", "hub-carl")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Errorf("truncated = true for a read scoped to one identity")
	}
	if len(rows) != 1 || rows[0].FedUser != "hub-carl" {
		t.Errorf("scoped read = %+v, want hub-carl — the cap must not hide a scoped identity", rows)
	}

	// An identity with no rows: empty, and not truncated.
	rows, truncated, err = FedServedBySource(d, "2026-01-01T00:00:00Z", "", "hub-zoe")
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(rows) != 0 {
		t.Errorf("scoped read of an unused identity = %d rows, truncated=%v, want 0/false",
			len(rows), truncated)
	}
}
