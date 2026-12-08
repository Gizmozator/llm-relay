// Ticket #207: the plan pin for the local overlay, stated against the statement
// FedPerf actually runs.
//
// Migration 0048's index is partial on `fed_direction = ”`, and a partial index
// is only eligible when the planner can prove the query's WHERE implies that
// predicate. The overlay's junk-ts guard `unixepoch(ts) IS NOT NULL` is not part
// of that proof: it is #192's row filter and it stays for correctness. What this
// file pins is the access path, and the three ways it can silently go:
//
//   - change the index and TestMigrate0048OverlayIndexIsUsed fails;
//   - drop the guard from the query and the overlay starts folding undateable rows
//     into bucket 0 (TestMigrate0048OverlayIgnoresUndateableRows);
//   - narrow the index predicate to include unixepoch() and SQLite refuses inserts
//     whose ts is a literal 'now' (TestMigrate0048LiteralNowStillInserts).
//
// It also pins the two temp B-trees: the covering index removes the rowid fetch,
// it does not remove the window pass, and a plan that stopped sorting stopped
// computing p95.
package store

import (
	"strings"
	"testing"

	"llm-relay/internal/db"
)

func TestFedPerfLocalOverlayUsesCoveringIndex(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/overlay-plan.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}

	q, args := fedPerfLocalSQL(3600, "2026-11-01T00:00:00Z", "")
	rows, err := d.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, " ")
	t.Logf("overlay plan: %v", plan)

	if !strings.Contains(joined, "COVERING INDEX idx_usage_local_ts_lat") {
		t.Errorf("the overlay does not read through a COVERING INDEX idx_usage_local_ts_lat "+
			"(the rowid fetch is back). If fedPerfLocalWhereBase lost its fed_direction = '' term the query\n"+
			"no longer implies the partial index's predicate and the index is invisible to it; if migration\n"+
			"0048 changed shape, the index may no longer cover ts + latency_ms. plan = %v", plan)
	}
	if !strings.Contains(joined, "idx_usage_local_ts_lat (ts>?)") {
		t.Errorf("the overlay does not seek the index on ts, so it walks the whole index regardless of window; plan = %q", joined)
	}
	if n := strings.Count(joined, "USE TEMP B-TREE"); n != 2 {
		t.Errorf("overlay plan carries %d temp B-trees, want 2 (the window pass sorts); plan = %v", n, plan)
	}
	if strings.Contains(joined, "idx_usage_ts") {
		t.Errorf("the overlay still reads through idx_usage_ts; plan = %v", plan)
	}
}

// The window-row guard (#192) counts EVERY row in the window and has no
// fed_direction predicate, so the partial index must be invisible to it: an
// index-only count over the plain rows only would under-report and stop refusing
// oversized windows.
func TestFedPerfWindowGuardStaysOnUsageTs(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/overlay-guard.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Query(`EXPLAIN QUERY PLAN SELECT COUNT(*) FROM usage_log WHERE ts >= ?`, "2026-11-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, " ")
	if strings.Contains(joined, "idx_usage_local_ts_lat") {
		t.Errorf("the window-row guard picked the partial overlay index; it counts rows that index excludes, "+
			"so the count would come back low and the guard would stop refusing oversized windows; plan = %v", plan)
	}
	if !strings.Contains(joined, "idx_usage_ts") {
		t.Errorf("the window-row guard no longer uses idx_usage_ts; plan = %v", plan)
	}
}

// The junk-ts guard, stated against the statement FedPerf actually runs. The db
// package pins the same property against its copy of the query; this is the one
// that fails if someone edits fedPerfLocalWhereBase itself, which is the only
// place the guard exists. A ts SQLite cannot date has no bucket, so without the
// guard the row is folded into bucket 0 of the axis and shows up as traffic at
// the epoch.
func TestFedPerfLocalOverlayIgnoresUndateableRows(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/overlay-junkts.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	const since = "2026-11-01T00:00:00Z"
	count := func() int {
		q, args := fedPerfLocalSQL(3600, since, "")
		rows, err := d.Query(`SELECT COUNT(*) FROM (`+q+`)`, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var n int
		for rows.Next() {
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	before := count()
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,latency_ms,fed_direction)
		VALUES('not-a-timestamp','chat',1,5,9999,'')`); err != nil {
		t.Fatal(err)
	}
	if after := count(); after != before {
		t.Errorf("an undateable ts row changed the overlay's row count %d -> %d: fedPerfLocalWhereBase must keep "+
			"unixepoch(ts) IS NOT NULL", before, after)
	}
}
