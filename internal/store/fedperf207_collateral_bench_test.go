// Ticket #207, the part that decides the trade: a partial index keyed on
// `fed_direction = ”` is *eligible* for every query that writes that predicate,
// and the overlay is not the only one. The federation ledger reads that do
// (FedOwnUsage*, FedServerOwnedUsage*, FedUserTotals' local pass,
// FedLocalOnlyUsers, FedConsumedSlice, the peering served fold) aggregate
// columns the index does not carry — user_id, cost_total, the token buckets —
// so if the planner picks it for them they pay a rowid lookup per row, which is
// the exact cost #192 identified as the reason the overlay was slow. An index
// that speeds the drawer by slowing the ledger is not a win.
//
// So this file runs the real readers, not reconstructions, against a ledger
// shaped like a hub's (backends, models, several consuming accounts, 78 %
// plain rows), and compares each one's answer and its time with the index
// absent and present. A changed answer is a bug; a slower read is a cost the
// ticket has to own.
//
//	go test ./internal/store/ -run '^$' -bench BenchmarkFedPerf207Collateral -benchtime 5x
package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// perf207Ledger builds a hub-shaped ledger: 5 consuming accounts, 4 backends
// (one unowned, so the server-owned pass has something to exempt), 20 models
// spread over them, and `rows` usage rows over `spanDays`, 78 % of them plain.
// Rows carry model_id and user_id so the joins and GROUP BYs have real work to
// do — a fixture of NULL columns would make every plan look cheap.
func perf207Ledger(b testing.TB, rows, spanDays int) *sql.DB {
	b.Helper()
	d, err := db.Open(b.TempDir() + "/collateral.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Close() })
	if err := db.Migrate(d); err != nil {
		b.Fatal(err)
	}
	hash, _ := auth.HashPassword("pass1234")
	for i := 1; i <= 5; i++ {
		if _, err := store.CreateUser(d, fmt.Sprintf("user%d", i), "", hash, "user"); err != nil {
			b.Fatal(err)
		}
	}
	// Three owned backends and one the relay owns itself (#47): the server-owned
	// and OWN passes both branch on this, so a fixture without it exercises
	// neither.
	for i := 1; i <= 3; i++ {
		owner := int64(i)
		if _, err := store.CreateBackendWithOwner(d, fmt.Sprintf("be%d", i), "http://x", "", &owner); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := store.CreateBackendWithOwner(d, "be4", "http://y", "", nil); err != nil {
		b.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		if _, err := store.CreateModel(d, int64(1+i%4), fmt.Sprintf("m%d", i), fmt.Sprintf("Model %d", i)); err != nil {
			b.Fatal(err)
		}
	}
	base := perf192Now.Add(-time.Duration(spanDays) * 24 * time.Hour)
	spanSecs := int64(time.Duration(spanDays) * 24 * time.Hour / time.Second)
	const chunk = 250_000
	for off := 0; off < rows; off += chunk {
		n := chunk
		if rows-off < n {
			n = rows - off
		}
		if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,api_key_id,model_id,
				prompt_tokens,completion_tokens,cost_total,latency_ms,status_code,fed_direction)
			WITH RECURSIVE c(n) AS (SELECT ? UNION ALL SELECT n+1 FROM c WHERE n < ?)
			SELECT strftime('%Y-%m-%dT%H:%M:%SZ',
			               datetime(?, 'unixepoch', ((n*7919) % ?) || ' seconds')),
			       'chat', 1 + (n % 5), 1, 1 + (n % 20),
			       (n*104729) % 2000, (n*15485863) % 900, (n*32452843) % 5000,
			       (n*65537) % 3000 + 50, 200,
			       CASE WHEN (n*2654435761) % 100 < 78 THEN '' ELSE 'served' END
			FROM c`, off+1, off+n, base.Unix(), spanSecs); err != nil {
			b.Fatal(err)
		}
	}
	return d
}

// perf207JSON is the answer checksum: two runs agree only if the marshalled
// result is byte-identical, so a plan change that drops or reorders a bucket
// cannot slip past a length check.
func perf207JSON(b testing.TB, v any) string {
	b.Helper()
	s, err := json.Marshal(v)
	if err != nil {
		b.Fatal(err)
	}
	return string(s)
}

// BenchmarkFedPerf207CollateralReads runs every real reader that filters on
// fed_direction = ” twice per window: index absent, then present. Answers must
// match; the timing is the cost side of the ticket.
func BenchmarkFedPerf207CollateralReads(b *testing.B) {
	d := perf207Ledger(b, 200_000, 120)
	since := perf192Now.Add(-720 * time.Hour).Format(time.RFC3339) // 30 d
	ctx := context.Background()

	reads := []struct {
		name string
		run  func() string
	}{
		{"FedOwnUsageHub", func() string {
			v, err := store.FedOwnUsageHub(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedOwnUsageSpoke", func() string {
			v, err := store.FedOwnUsageSpoke(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedServerOwnedUsageHub", func() string {
			v, err := store.FedServerOwnedUsageHub(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedServerOwnedUsageSpoke", func() string {
			v, err := store.FedServerOwnedUsageSpoke(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedUserTotals", func() string {
			v, err := store.FedUserTotals(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedLocalOnlyUsers", func() string {
			v, err := store.FedLocalOnlyUsers(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedConsumedSlice", func() string {
			v, err := store.FedConsumedSlice(ctx, d, since, "", 0)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
		{"FedPerf", func() string {
			v, err := store.FedPerf(ctx, d, since, "", 60)
			if err != nil {
				b.Fatal(err)
			}
			return perf207JSON(b, v)
		}},
	}

	candidates := map[string]string{}
	for _, sh := range perf207Shapes() {
		if sh.name == "partial" || sh.name == "overlay-only" {
			candidates[sh.name] = sh.ddl
		}
	}
	perf207DropIndex(b, d)
	baseline := map[string]string{}
	baselineMs := map[string]float64{}
	for _, r := range reads {
		baseline[r.name] = r.run()
		var ts []float64
		for i := 0; i < b.N; i++ {
			t0 := time.Now()
			r.run()
			ts = append(ts, float64(time.Since(t0).Microseconds()))
		}
		baselineMs[r.name] = medianOf(ts) / 1000
		b.Logf("noindex %-26s %8.1f ms", r.name, baselineMs[r.name])
	}
	// Both candidate definitions, so the ledger reads say whether narrowing the
	// partial predicate to the overlay's own junk-ts guard really hides the index
	// from them (and whether the overlay still gets it).
	for _, tag := range []string{"partial", "overlay-only"} {
		perf207DropIndex(b, d)
		if _, err := d.Exec(candidates[tag]); err != nil {
			b.Fatal(err)
		}
		for _, r := range reads {
			b.Run(tag+"/"+r.name, func(b *testing.B) {
				if got := r.run(); got != baseline[r.name] {
					b.Errorf("%s + %s changed the answer\n without: %.300s\n with:    %.300s", tag, r.name, baseline[r.name], got)
				}
				var ts []float64
				for i := 0; i < b.N; i++ {
					t0 := time.Now()
					r.run()
					ts = append(ts, float64(time.Since(t0).Microseconds()))
				}
				med := medianOf(ts) / 1000
				b.ReportMetric(med, "ms/median")
				b.ReportMetric(baselineMs[r.name]/med, "speedup")
				b.Logf("%-13s %-26s %8.1f ms (noindex %8.1f ms, %.2fx)", tag, r.name, med, baselineMs[r.name], baselineMs[r.name]/med)
			})
		}
	}
	perf207DropIndex(b, d)
}

// BenchmarkFedPerf207CollateralPlans prints EXPLAIN QUERY PLAN for the readers
// that could be lured onto the new index, so a plan change is visible rather than
// inferred from a timing that might be noise.
func BenchmarkFedPerf207CollateralPlans(b *testing.B) {
	d := perf207Ledger(b, 50_000, 120)
	since := perf192Now.Add(-720 * time.Hour).Format(time.RFC3339)
	overlayQ, overlayArgs := sqlCurrent(3600, since, "")
	shapes := []struct {
		name, q string
		args    []any
	}{
		{"FedConsumedSlice-shape", `SELECT u.user_id, COALESCE(us.username,'x'), COUNT(*), COALESCE(SUM(cost_total),0)
			FROM usage_log u
			LEFT JOIN model_identity mi ON mi.uid = u.model_uid
			JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
			JOIN backends b ON b.id = m.backend_id
			LEFT JOIN users us ON us.id = u.user_id
			WHERE u.fed_direction = '' AND b.owner_user_id IS NOT NULL AND u.ts >= ?
			GROUP BY u.user_id, us.username ORDER BY 2, 1`, []any{since}},
		{"plain-window-aggregate", `SELECT user_id, COUNT(*), SUM(cost_total) FROM usage_log
			WHERE fed_direction = '' AND ts >= ? GROUP BY user_id`, []any{since}},
		{"plain-window-scoped-user", `SELECT COUNT(*), SUM(cost_total) FROM usage_log
			WHERE fed_direction = '' AND ts >= ? AND user_id = 3`, []any{since}},
		{"overlay", overlayQ, overlayArgs},
	}
	perf207DropIndex(b, d)
	before := map[string][]string{}
	for _, s := range shapes {
		before[s.name] = perf207Plan(b, d, s.q, s.args...)
	}
	// Both candidate definitions: the plain partial index is eligible for every
	// reader that writes `fed_direction = ''`, the narrowed one only for the
	// overlay. The plans are where that difference is visible as a fact rather
	// than inferred from a timing.
	for _, tag := range []string{"partial", "overlay-only"} {
		var ddl string
		for _, sh := range perf207Shapes() {
			if sh.name == tag {
				ddl = sh.ddl
			}
		}
		perf207DropIndex(b, d)
		if _, err := d.Exec(ddl); err != nil {
			b.Fatal(err)
		}
		for _, s := range shapes {
			after := perf207Plan(b, d, s.q, s.args...)
			b.Run(tag+"/"+s.name, func(b *testing.B) {
				b.Logf("BEFORE (%s): %v", "no index", before[s.name])
				b.Logf("AFTER  (%s): %v", tag, after)
			})
		}
	}
	perf207DropIndex(b, d)
}
