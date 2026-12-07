// Migration 0047 (#179): partial indexes for the federation reads on usage_log.
//
// usage_log's four original indexes (0001) cover ts, api_key_id, user_id and
// session_id — and nothing covers fed_peer_id or fed_link_id. Every federation
// read therefore walked the whole window through idx_usage_ts to find the few
// rows carrying the stamp, on paths that include the peering red limit (a
// request-path gate) and the fairness panel.
//
// The indexes are PARTIAL, which makes two things worth pinning:
//
//   - the planner must actually USE them. A partial index is only eligible when
//     the query's WHERE implies the index predicate, so a migration that adds
//     two indexes nobody picks is pure write amplification. The EXPLAIN pins
//     below copy the predicates from the real readers (store.FedPeerRedCheck's
//     consumed fold, store.FedPeerTotals' served fold) rather than inventing a
//     shape that flatters them;
//   - the predicate must not lose rows. Every reader that filters on one of
//     these stamps alone names a counterparty (equality, or `> 0`, both of
//     which exclude NULL) or writes IS NOT NULL, so the partial index covers
//     every row those queries can see — and a query that looks for the ABSENT
//     stamp must fall back, not silently read an index that excludes it. A
//     reader that buries the stamp test inside an OR (store.FedUserTotals'
//     `(u.user_id > 0 OR u.fed_link_id IS NOT NULL)`) is neither: the planner
//     cannot prove it implies the predicate, so that fold keeps its old plan.
//     It is not broken by 0047, it is just not helped by it.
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

// The two real query shapes, copied from the store code they are meant to
// serve. If a reader's predicate changes, this is where the pin notices.
const (
	// store.FedPeerRedCheck — the consumed fold (proxy/redlimit.go calls it on
	// the federation request path).
	queryFedPeerRedCheck = `SELECT COUNT(*), COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE fed_direction='consumed' AND fed_link_id=? AND ts>=?`

	// store.FedPeerRedCheck again, with a calendar window: FedRedWindowBounds
	// returns a non-empty `until` for month/week (store/fedredlimit.go), so
	// production really issues `ts>=? AND ts<?` and the plan must keep both.
	queryFedPeerRedCheckMonth = `SELECT COUNT(*), COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE fed_direction='consumed' AND fed_link_id=? AND ts>=? AND ts<?`

	// store.FedUserTotals' hub-hardware credit pass (store/fedstats.go) is the
	// reader that asks for rows WITHOUT a peer stamp. The joins and self-use
	// guards around it do not touch the two indexed columns, so this is the
	// stamp half of what it writes: `u.fed_peer_id IS NULL`.
	queryFedPeerAbsentStamp = `SELECT COUNT(*) FROM usage_log u
		WHERE u.fed_direction != '' AND u.fed_peer_id IS NULL AND u.ts >= ?`

	// store.FedPeerTotals — the served fold behind the fairness panel.
	queryFedPeerTotals = `SELECT u.fed_peer_id, COALESCE(p.name,'(deleted peer)'), COUNT(*)
		FROM usage_log u LEFT JOIN peers p ON p.id = u.fed_peer_id
		WHERE u.fed_direction = 'served' AND u.fed_peer_id IS NOT NULL AND u.ts >= ?
		GROUP BY u.fed_peer_id, p.name`
)

// plan returns EXPLAIN QUERY PLAN's detail lines for q.
func plan(t *testing.T, d *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+q, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// planMentions reports whether a plan line names the index as a whole word.
// A plain substring would let "idx_usage_link_ts" be satisfied by a plan that
// picked "idx_usage_link_ts_something_else", and the whole point of the pin is
// that it names the index the migration actually creates.
func planMentions(lines []string, index string) bool {
	re := regexp.MustCompile(`(^|[^\w])` + regexp.QuoteMeta(index) + `([^\w]|$)`)
	for _, l := range lines {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// seedFed writes plain and fed-stamped rows over a window, so the planner has
// a table shaped like a real ledger: most rows carry no federation stamp.
func seedFed(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','t'),(2,'peer-owner','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO peers(id,name,owner_user_id,key_hash,created_at)
		VALUES(1,'alpha',2,'k1','t')`); err != nil {
		t.Fatal(err)
	}
	const plain, fed = 400, 40
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := tx.Prepare(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total,
		fed_direction,fed_peer_id,fed_link_id) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < plain; i++ {
		if _, err := st.Exec(base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"chat", 1, 10, "", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < fed; i++ {
		if _, err := st.Exec(base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"chat", 1, 10, "consumed", nil, int64(1+i%3)); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Exec(base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"chat", 1, 10, "served", int64(1+i%2), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// The planner must not use the new indexes before the migration, and must use
// them after it. Both halves matter: the first says the test measures the
// migration rather than passing on its own, the second says the migration
// buys what it costs.
func TestMigrate0047FedIndexesAreUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old47.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	applyUpTo(t, d, "0046_served_owner.sql")
	seedFed(t, d)

	since := "2026-12-01T00:00:00Z"
	until := "2027-01-01T00:00:00Z"
	cases := []struct {
		name, q, index string
		args           []any
	}{
		{"FedPeerRedCheck", queryFedPeerRedCheck, "idx_usage_link_ts", []any{int64(1), since}},
		{"FedPeerRedCheck/month", queryFedPeerRedCheckMonth, "idx_usage_link_ts", []any{int64(1), since, until}},
		{"FedPeerTotals", queryFedPeerTotals, "idx_usage_peer_ts", []any{since}},
	}
	for _, tc := range cases {
		if before := plan(t, d, tc.q, tc.args...); planMentions(before, tc.index) {
			t.Fatalf("%s: plan already uses %s before 0047 exists: %v", tc.name, tc.index, before)
		}
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	for _, tc := range cases {
		after := plan(t, d, tc.q, tc.args...)
		if !planMentions(after, tc.index) {
			t.Errorf("%s: planner does not use %s after 0047; plan = %v", tc.name, tc.index, after)
		}
	}

	// The window bounds must be part of the used key where the query can give
	// the planner one. FedPeerRedCheck binds the stamp to a value
	// (`fed_link_id=?`), so ts is the second key column and both bounds count:
	// a plan that dropped ts>=? (or ts<? on a calendar window) would fold rows
	// outside the window into a request-path cap.
	if p := plan(t, d, queryFedPeerRedCheck, int64(1), since); !planMentions(p, "ts>?") {
		t.Errorf("FedPeerRedCheck: plan does not use the ts bound; plan = %v", p)
	}
	if p := plan(t, d, queryFedPeerRedCheckMonth, int64(1), since, until); !planMentions(p, "ts<?") {
		t.Errorf("FedPeerRedCheck month window: plan drops the upper ts bound; plan = %v", p)
	}
	// FedPeerTotals is the accepted opposite case, and it is pinned as one.
	// `fed_peer_id IS NOT NULL` is the only bound the fold puts on the index's
	// leading column, so SQLite takes the whole partial index and `ts` is NOT
	// an index constraint: the served fold costs a walk over the stamped
	// history the box retains whatever window it asks for (measured and
	// documented in docs/workflows/usage-and-retention.md). It is still an
	// order of magnitude faster than the window scan it replaces at the
	// month-scale windows the panel asks for (migration header: 139.8 → 11.2 ms
	// at 30 d), because it reads only stamped rows. If a future SQLite or
	// query rewrite starts using the ts bound, this fails and the doc gets
	// re-read instead of quietly drifting.
	if p := plan(t, d, queryFedPeerTotals, since); planMentions(p, "ts>?") {
		t.Errorf("FedPeerTotals: plan unexpectedly claims a ts bound; the served fold is documented "+
			"as walking every retained stamped row — re-check the doc before changing this pin; plan = %v", p)
	}
}

// The index definitions themselves: partial, keyed (stamp, ts), and named the
// way the plan tests and the docs say they are. A renamed or un-partialled
// index is a different cost than the one the migration comment states.
func TestMigrate0047FedIndexDefinitions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "def47.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, cols, pred string }{
		{"idx_usage_peer_ts", "fed_peer_id,ts", "fed_peer_id IS NOT NULL"},
		{"idx_usage_link_ts", "fed_link_id,ts", "fed_link_id IS NOT NULL"},
	} {
		var sqlText string
		if err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name=?`, tc.name).Scan(&sqlText); err != nil {
			t.Fatalf("%s missing after 0047: %v", tc.name, err)
		}
		if !strings.Contains(strings.ReplaceAll(sqlText, " ", ""), tc.cols) {
			t.Errorf("%s is not keyed (%s): %s", tc.name, tc.cols, sqlText)
		}
		// Partial, and partial on the stamp column itself — an index over the
		// whole table is the 17 MiB / every-insert cost the migration refuses.
		if !strings.Contains(sqlText, "WHERE") || !strings.Contains(sqlText, tc.pred) {
			t.Errorf("%s is not partial (%s): %s", tc.name, tc.pred, sqlText)
		}
	}
}

// Partial means a query that looks for the ABSENT stamp cannot use the index —
// and must not: the index holds no NULL rows, so reading it would silently drop
// exactly the rows that query is asking for. The planner has to fall back to a
// real scan, and the answer has to be right.
func TestMigrate0047PartialPredicateDoesNotLie(t *testing.T) {
	path := filepath.Join(t.TempDir(), "null47.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0046_served_owner.sql")
	seedFed(t, d)
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	since := "2026-12-01T00:00:00Z"
	// Two readers that ask for the ABSENT stamp: the one production actually
	// runs (queryFedPeerAbsentStamp — store.FedUserTotals' hub-hardware credit
	// pass, which credits this box's own hardware for rows with no peer) and
	// the same shape on the link column. Neither may read the partial index
	// that excludes those rows, and both must still count what they counted
	// before 0047: the new indexes neither capture NULLs nor steal a query that
	// has to see them.
	for _, tc := range []struct{ name, q, wantQ, index string }{
		{
			name:  "fed_peer_id IS NULL (the real reader)",
			q:     queryFedPeerAbsentStamp,
			wantQ: `SELECT COUNT(*) FROM usage_log u WHERE u.fed_direction != '' AND u.fed_peer_id IS NULL`,
			index: "idx_usage_peer_ts",
		},
		{
			name:  "fed_link_id IS NULL",
			q:     `SELECT COUNT(*) FROM usage_log WHERE fed_link_id IS NULL AND ts>=?`,
			wantQ: `SELECT COUNT(*) FROM usage_log WHERE fed_link_id IS NULL`,
			index: "idx_usage_link_ts",
		},
	} {
		if p := plan(t, d, tc.q, since); planMentions(p, tc.index) {
			t.Errorf("%s: an IS NULL read must not use a partial index that excludes NULLs; plan = %v", tc.name, p)
		}
		var got, want int
		if err := d.QueryRow(tc.q, since).Scan(&got); err != nil {
			t.Fatal(err)
		}
		// Every seeded row is inside the window, so dropping the window bound
		// must not change the answer.
		if err := d.QueryRow(tc.wantQ).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: unstamped rows: got %d, want %d", tc.name, got, want)
		}
	}
}

// 0047 is additive: applying it to a database that already holds rows must not
// rewrite or lose them, and re-running Migrate must be a no-op (the indexes are
// created inside the per-file transaction and recorded in schema_version).
func TestMigrate0047IsAdditiveAndReplaySafe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay47.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	applyUpTo(t, d, "0046_served_owner.sql")
	seedFed(t, d)

	var before, sumBefore int
	if err := d.QueryRow(`SELECT COUNT(*), COALESCE(SUM(cost_total),0) FROM usage_log`).Scan(&before, &sumBefore); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	var after, sumAfter int
	if err := d.QueryRow(`SELECT COUNT(*), COALESCE(SUM(cost_total),0) FROM usage_log`).Scan(&after, &sumAfter); err != nil {
		t.Fatal(err)
	}
	if after != before || sumAfter != sumBefore {
		t.Errorf("0047 changed usage_log contents: %d rows/%d cost -> %d rows/%d cost", before, sumBefore, after, sumAfter)
	}

	// Re-running Migrate is a no-op: no re-apply error ("index ... already
	// exists") and no second copy of either index.
	if err := Migrate(d); err != nil {
		t.Fatalf("re-running Migrate failed: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN
		('idx_usage_peer_ts','idx_usage_link_ts')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("found %d of the two new indexes after two Migrate passes, want 2", n)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_version WHERE version='0047_fed_usage_indexes.sql'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("schema_version records 0047 %d times, want 1", n)
	}
}

// The cost claim in the migration comment is "partial keeps the b-tree
// proportional to federation traffic", and that is checkable: a ledger of
// plain local rows must leave the index holding nothing but its root page. If
// the WHERE ever goes missing this is the test that says the 17 MiB / every-
// insert cost arrived, not the plan test — a full index is used by the very
// same plans, so only the size can tell them apart.
func TestMigrate0047LeavesPlainRowsUnindexed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain47.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := tx.Prepare(`INSERT INTO usage_log(ts,endpoint,user_id,cost_total) VALUES(?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < 2000; i++ {
		if _, err := st.Exec(fmt.Sprintf("2026-12-01T00:%02d:00Z", i%60), "chat", 1, 5); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var stamped int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_peer_id IS NOT NULL OR fed_link_id IS NOT NULL`).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped != 0 {
		t.Fatalf("fixture wrote %d stamped rows, want none", stamped)
	}

	// dbstat is a compile-time option; skip rather than fail if this SQLite
	// build has it off.
	for _, idx := range []string{"idx_usage_peer_ts", "idx_usage_link_ts"} {
		var pages int
		err := d.QueryRow(`SELECT COUNT(*) FROM dbstat WHERE name=?`, idx).Scan(&pages)
		if err != nil {
			t.Skipf("dbstat unavailable: %v", err)
		}
		if pages > 1 {
			t.Errorf("%s holds %d pages over 2000 unstamped rows, want only its root page "+
				"(a partial index must carry no entry for a NULL stamp)", idx, pages)
		}
	}
}
