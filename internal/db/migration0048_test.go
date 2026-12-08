// Migration 0048 (#207): the covering index for the fed-perf local overlay.
//
// The overlay reads every plain row (fed_direction = ”) in the window through
// idx_usage_ts, which carries ts and a rowid and nothing else — so the pass
// throws a rowid back at the table for each row to fetch latency_ms. The index
// this migration adds is keyed (ts, latency_ms) and partial on fed_direction =
// ”, so the pass never leaves it.
//
// Three things are worth pinning, and they fail in different directions:
//
//   - the planner must actually use it, and use it as a COVERING index. A partial
//     index is only eligible when the query's WHERE implies the index predicate,
//     and a covering index only when every column the query reads is in the key.
//     Either half failing means the migration is pure write amplification, so the
//     pin reads the plan by name rather than timing something and hoping;
//   - the predicate must stay free of non-deterministic functions. The narrower
//     predicate `fed_direction = ” AND unixepoch(ts) IS NOT NULL` measures better
//     on every axis except one: SQLite then refuses any INSERT whose ts is a
//     literal 'now', because a partial index predicate may not call a function
//     SQLite treats as a clock. CREATE INDEX succeeds, so the schema change looks
//     applied and only the insert fails. TestMigrate0048LiteralNowStillInserts is
//     the guard, and it is the reason the predicate is what it is;
//   - the reads this index was not written for. Six ledger readers also write
//     `fed_direction = ”` and become eligible for it, and #207 measured what that
//     costs (up to 0.76x on the OWN passes, 1.81x the other way). Those plan
//     changes were accepted with numbers, and TestMigrate0048LedgerReadPlanDrift
//     says so out loud: if the planner ever picks something else, the accepted
//     measurement no longer describes the box and someone has to re-measure.
//
// The overlay statement itself is pinned where it lives
// (store.TestFedPerfLocalOverlayUsesCoveringIndex); the copy below is the same
// shape, and it exists so this file can prove the before/after without importing
// the store package.
package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	// store.fedPerfLocalSQL — the local overlay. The junk-ts guard is part of the
	// query's row filter, so it is part of the shape under test.
	queryFedPerfOverlay = `
		WITH l AS (
			SELECT (unixepoch(ts) / 3600) AS bucket,
			       CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END AS lat
			FROM usage_log WHERE fed_direction = '' AND ts >= ? AND unixepoch(ts) IS NOT NULL
		), r AS (
			SELECT bucket, lat,
			       ROW_NUMBER() OVER (PARTITION BY bucket ORDER BY lat) AS rn,
			       COUNT(*)     OVER (PARTITION BY bucket)              AS n,
			       SUM(lat)     OVER (PARTITION BY bucket)              AS total,
			       MIN(lat)     OVER (PARTITION BY bucket)              AS lo,
			       MAX(lat)     OVER (PARTITION BY bucket)              AS hi
			FROM l
		)
		SELECT bucket, lo, hi, total, n, lat FROM r
		WHERE rn = MAX(1, (95 * n + 99) / 100)`

	// store.fedOwnUsage / fedServerOwnedUsage — the OWN and LOCAL ledger passes.
	// A join that folds cost and tokens per consuming account: every column it
	// reads outside ts is one the overlay index does not carry.
	queryLedgerOwnPass = `SELECT u.user_id, COALESCE(us.username,'x'), COUNT(*), COALESCE(SUM(u.cost_total),0)
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = u.user_id
		WHERE u.fed_direction = '' AND u.ts >= ? AND u.user_id IS NOT NULL AND u.user_id > 0
		GROUP BY u.user_id, us.username ORDER BY 2, 1`

	// store.FedConsumedSlice — same shape, different backend predicate.
	queryLedgerConsumedSlice = `SELECT u.user_id, COALESCE(us.username,'x'), COUNT(*), COALESCE(SUM(u.cost_total),0)
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = u.user_id
		WHERE u.fed_direction = '' AND b.owner_user_id IS NOT NULL AND u.ts >= ?
		GROUP BY u.user_id, us.username ORDER BY 2, 1`

	// store.FedLocalOnlyUsers' local pass — the fold that credits host and
	// consumer from one row.
	queryLedgerLocalOnly = `SELECT u.user_id, COUNT(*), COALESCE(SUM(u.prompt_tokens),0), COALESCE(SUM(u.cost_total),0)
		FROM usage_log u
		WHERE u.fed_direction = '' AND u.ts >= ? AND u.user_id IS NOT NULL AND u.user_id > 0
		GROUP BY u.user_id`

	// store.FedPerf's window-row guard (#192): index-only COUNT(*) over EVERY row
	// in the window, with no fed_direction predicate at all. It must keep its
	// idx_usage_ts plan: a partial index that excludes the fed rows cannot answer
	// it, and if the planner ever thought otherwise the guard would start lying.
	// Since #213 the count runs through a subquery capped one row past the guard's
	// bound, so the scan can stop instead of walking the whole window; the cap is
	// the second parameter.
	queryFedPerfWindowGuard = `SELECT COUNT(*) FROM (SELECT 1 FROM usage_log WHERE ts >= ? LIMIT ?)`
)

// planUsesIndex reports whether a plan line names the index as a whole word.
func planUsesIndex(lines []string, index string) bool {
	re := regexp.MustCompile(`(^|[^\w])` + regexp.QuoteMeta(index) + `([^\w]|$)`)
	for _, l := range lines {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// countTempBTrees counts the sorter steps in a plan. The overlay's window pass
// has to sort, and the covering index is not supposed to change that — it removes
// the rowid fetch, not the sort. A plan that loses a temp B-tree is a plan that
// stopped computing the aggregate.
func countTempBTrees(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, "USE TEMP B-TREE") {
			n++
		}
	}
	return n
}

// seed0048 puts enough rows on the table for the planner to have a shape worth
// choosing between: mostly plain rows, a minority fed-stamped, spread over a
// window.
func seed0048(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`INSERT OR IGNORE INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','t'),(2,'other','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO backends(id,name,base_url,owner_user_id,created_at)
		VALUES(1,'be','http://x',1,'t'),(2,'free','http://y',NULL,'t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO models(id,backend_id,upstream_model,name)
		VALUES(1,1,'m1','M1'),(2,2,'m2','M2')`); err != nil {
		t.Fatal(err)
	}
	const plain, fed = 600, 60
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := tx.Prepare(`INSERT INTO usage_log(ts,endpoint,user_id,model_id,cost_total,
		latency_ms,fed_direction,fed_peer_id) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < plain; i++ {
		if _, err := st.Exec(base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"chat", 1+(i%2), 1+(i%2), 10, 100+i, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < fed; i++ {
		if _, err := st.Exec(base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"chat", 1, 1, 10, 100+i, "served", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// The overlay must go from a rowid-fetching idx_usage_ts scan to a covering index
// scan, and the window pass's sorts must survive. Both halves are the migration's
// whole claim: the first says it is used, the second says it is used for the
// access path and not instead of the aggregation.
func TestMigrate0048OverlayIndexIsUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0047_fed_usage_indexes.sql")
	seed0048(t, d)

	const since = "2026-12-01T00:00:00Z"
	before := plan(t, d, queryFedPerfOverlay, since)
	if planUsesIndex(before, "idx_usage_local_ts_lat") {
		t.Fatalf("the overlay already uses the 0048 index before 0047+0048 exists: %v", before)
	}
	if !planUsesIndex(before, "idx_usage_ts") {
		t.Errorf("pre-0048 overlay does not use idx_usage_ts, so this test is not measuring the "+
			"access path it claims to: %v", before)
	}
	if n := countTempBTrees(before); n != 2 {
		t.Errorf("pre-0048 overlay plan carries %d temp B-trees, want 2 (the window pass sorts twice): %v", n, before)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	after := plan(t, d, queryFedPerfOverlay, since)
	if !planUsesIndex(after, "idx_usage_local_ts_lat") {
		t.Errorf("the planner does not use idx_usage_local_ts_lat after 0048; plan = %v", after)
	}
	if !strings.Contains(strings.Join(after, " "), "COVERING INDEX idx_usage_local_ts_lat") {
		t.Errorf("the overlay uses idx_usage_local_ts_lat but NOT as a covering index — the index no longer "+
			"carries every column the pass reads, so the rowid fetch is back: %v", after)
	}
	if !planUsesIndex(after, "ts>?") {
		t.Errorf("the overlay plan does not seek on ts; the index is not constraining the window: %v", after)
	}
	if n := countTempBTrees(after); n != 2 {
		t.Errorf("post-0048 overlay plan carries %d temp B-trees, want 2 — the window pass must still sort; plan = %v", n, after)
	}
	if planUsesIndex(after, "idx_usage_ts") {
		t.Errorf("the overlay still consults idx_usage_ts after 0048: %v", after)
	}
}

// The index definition itself: partial, keyed (ts, latency_ms) in that order, and
// with no non-deterministic function anywhere in it. Key order matters —
// (latency_ms, ts) cannot seek the window — and the predicate is the whole reason
// the index is not 3x the size on a table where fed rows are the minority.
func TestMigrate0048IndexDefinition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "def48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	var sqlText string
	if err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name='idx_usage_local_ts_lat'`).Scan(&sqlText); err != nil {
		t.Fatalf("idx_usage_local_ts_lat missing after 0048: %v", err)
	}
	flat := strings.ToLower(strings.Join(strings.Fields(sqlText), ""))
	if !strings.HasPrefix(flat, "createindexidx_usage_local_ts_latonusage_log(ts,latency_ms)") {
		t.Errorf("index is not keyed (ts, latency_ms) as documented: %q", sqlText)
	}
	if !strings.Contains(flat, "wherefed_direction=''") {
		t.Errorf("index is not partial on fed_direction = '' (a full index on the largest table would cost every insert): %q", sqlText)
	}
	if strings.Contains(flat, "unixepoch") {
		t.Errorf("the index predicate calls unixepoch(); SQLite then refuses INSERT ... VALUES('now',...) on usage_log. "+
			"See TestMigrate0048LiteralNowStillInserts before re-adding it: %q", sqlText)
	}
}

// The hazard that decided the predicate. A partial index may not be predicated on
// a non-deterministic function, and `unixepoch(X)` is non-deterministic whenever X
// is a constant SQLite reads as a clock — so with `WHERE ... AND unixepoch(ts) IS
// NOT NULL` on the index, an insert that spells its timestamp 'now' fails at
// prepare time with "non-deterministic use of unixepoch() in an index". CREATE
// INDEX still succeeds, so the failure surfaces far from its cause: the migration
// applies, the box starts, and then a statement that used to work is refused. The
// recorder binds real timestamps and never sees it; internal/db's own migration
// test does, and so would an operator inserting a row by hand.
func TestMigrate0048LiteralNowStillInserts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "now48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,latency_ms)
		VALUES('now','chat',1,1,10)`); err != nil {
		t.Fatalf("inserting a literal 'now' timestamp after 0048: %v — if the index predicate grew a "+
			"non-deterministic function, SQLite refuses this statement at prepare time", err)
	}
	// And the same statement must still be refused-or-accepted exactly as before:
	// a bound parameter was never affected, which is why production did not catch
	// this.
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,latency_ms)
		VALUES(?,'chat',1,1,10)`, "2026-12-01T00:00:00Z"); err != nil {
		t.Fatalf("bound-parameter insert after 0048: %v", err)
	}
}

// The window-row guard counts EVERY row in the window and has no fed_direction
// predicate, so the partial index must stay invisible to it: an index-only count
// over the plain rows would under-report and the guard would stop refusing
// oversized windows.
func TestMigrate0048WindowGuardStaysOnUsageTs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0047_fed_usage_indexes.sql")
	seed0048(t, d)

	const since = "2026-12-01T00:00:00Z"
	// The cap the guard would pass in production is 1 M; any bound produces the
	// same plan shape, and this pin is about which index answers it.
	const guardCap = 1001
	if p := plan(t, d, queryFedPerfWindowGuard, since, guardCap); planUsesIndex(p, "idx_usage_local_ts_lat") {
		t.Fatalf("the window-row guard already uses the overlay index before 0048: %v", p)
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	p := plan(t, d, queryFedPerfWindowGuard, since, guardCap)
	if planUsesIndex(p, "idx_usage_local_ts_lat") {
		t.Errorf("the window-row guard picked the partial overlay index; it counts rows that index excludes, so "+
			"the count would come back low and the guard would stop refusing oversized windows: %v", p)
	}
	if !planUsesIndex(p, "idx_usage_ts") {
		t.Errorf("the window-row guard no longer uses idx_usage_ts; its COUNT(*) is what bounds the "+
			"reconstruction: %v", p)
	}
	if !strings.Contains(strings.Join(p, "\n"), "subquery") {
		t.Errorf("the window-row guard no longer counts a bounded subquery, so its own scan cannot stop early "+
			"and a refused request pays for the whole window (#213): %v", p)
	}
}

// The reads this index was not written for, and the plans #207 measured and
// accepted. Six ledger readers also write `fed_direction = ”`, so 0048 makes them
// eligible: two get materially faster (the served fold 1.81x, the consumed slice
// 1.20x), the OWN passes occasionally take a plan that costs them up to 0.76x, and
// the rest hold their medians. That trade was made with numbers
// (fedperf207_collateral_bench_test.go) and this test is what notices if the
// planner stops doing what was measured — a SQLite upgrade changing these plans
// means the accepted numbers no longer describe the box, so the instruction is in
// the failure text rather than in a stricter assertion.
func TestMigrate0048LedgerReadPlanDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drift48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0047_fed_usage_indexes.sql")
	seed0048(t, d)

	const since = "2026-12-01T00:00:00Z"
	before := map[string][]string{}
	shapes := []struct{ name, q string }{
		{"FedOwnUsage", queryLedgerOwnPass},
		{"FedConsumedSlice", queryLedgerConsumedSlice},
		{"FedLocalOnlyUsers", queryLedgerLocalOnly},
	}
	for _, s := range shapes {
		before[s.name] = plan(t, d, s.q, since)
		if planUsesIndex(before[s.name], "idx_usage_local_ts_lat") {
			t.Fatalf("%s already uses the overlay index before 0048: %v", s.name, before[s.name])
		}
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	for _, s := range shapes {
		after := plan(t, d, s.q, since)
		if strings.Join(after, "|") == strings.Join(before[s.name], "|") {
			continue // still on its old plan: fine, just not helped
		}
		if !planUsesIndex(after, "idx_usage_local_ts_lat") {
			t.Errorf("%s's plan changed across 0048 to something the ticket never measured.\n before: %v\n"+
				" after:  %v\nRe-run BenchmarkFedPerf207CollateralReads: the accepted trade in migration "+
				"0048's header is stated for these two plans only.", s.name, before[s.name], after)
		}
		t.Logf("%s moved onto idx_usage_local_ts_lat as measured: %v", s.name, after)
	}
}

// The index must not change what any of these answer. Plans are a performance
// claim; this is the correctness claim, checked on rows chosen to be awkward: a
// negative latency, a junk timestamp the query filters out, and fed rows the
// partial index does not contain at all.
func TestMigrate0048ChangesNoAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answers48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0047_fed_usage_indexes.sql")
	seed0048(t, d)
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,latency_ms,fed_direction)
		VALUES('not-a-timestamp','chat',1,5,700,''),
		      ('2026-12-01T12:00:00Z','chat',1,5,-40,'')`); err != nil {
		t.Fatal(err)
	}
	const since = "2026-12-01T00:00:00Z"
	// Each probe carries its own arguments: the window guard takes its cap as a
	// second parameter since #213, the others are bounded by the window alone.
	type probe struct {
		q    string
		args []any
	}
	probes := []probe{
		{queryFedPerfOverlay, []any{since}},
		{queryLedgerOwnPass, []any{since}},
		{queryLedgerConsumedSlice, []any{since}},
		{queryLedgerLocalOnly, []any{since}},
		{queryFedPerfWindowGuard, []any{since, 1001}},
	}
	drain := func() []string {
		var out []string
		for _, p := range probes {
			rows, err := d.Query(p.q, p.args...)
			if err != nil {
				t.Fatal(err)
			}
			cols, _ := rows.Columns()
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			for rows.Next() {
				if err := rows.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				var sb strings.Builder
				for _, v := range vals {
					fmt.Fprintf(&sb, "%v|", v)
				}
				out = append(out, sb.String())
			}
			rows.Close()
		}
		return out
	}
	before := drain()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	after := drain()
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Errorf("0048 changed an answer\n before: %.400s\n after:  %.400s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
}

// The junk-ts guard is #192's, not the index's, and it has to survive whatever the
// index does: a row SQLite cannot date must not reach the distribution, because
// its bucket would be NULL/0 and it would land in the first bucket of the axis.
// Pinned here as behaviour so that dropping the term from the query fails a test
// even though the two-column predicate no longer needs it for eligibility.
func TestMigrate0048OverlayIgnoresUndateableRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "junk48.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	const since = "2026-11-01T00:00:00Z"
	clean := `SELECT COUNT(*) FROM (` + queryFedPerfOverlay + `)`
	var before int
	if err := d.QueryRow(clean, since).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,latency_ms,fed_direction)
		VALUES('not-a-timestamp','chat',1,5,9999,'')`); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := d.QueryRow(clean, since).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("an undateable ts row changed the overlay's row count %d -> %d: the unixepoch(ts) IS NOT NULL "+
			"guard is load-bearing for the answer, not only for the plan", before, after)
	}
}
