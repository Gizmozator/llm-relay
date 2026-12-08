// Ticket #192 measurement harness. The ticket calls the local overlay "the
// single heaviest query in the backend" and blames "the double sort of every
// unstamped row". These benchmarks rebuild a ledger from a spec (row count,
// plain-row share, span) and measure the claim, the ticket's proposed fix, and
// where the milliseconds actually go, so the before/after story is checkable
// rather than folklore. Everything here is a benchmark: `go test
// ./internal/store/` compiles and skips them, so `make ci` never pays for a
// fixture.
//
//	go test ./internal/store/ -run '^$' -bench 'BenchmarkFedPerf192' -benchtime 5x
//	FEDPERF192_LEDGER=dense|real|year   (default dense)
//
// Headline results on the `real` ledger (135 k rows, 105 k plain, 120 d — the
// density that reproduces the ticket's quoted 217 ms / 506-555 ms):
//
//	window  current  one-window  group-by  walk  histogram-go  guard
//	30 d      117 ms      117 ms     ~90 ms  116 ms        83 ms   0.5 ms
//	all       493 ms      498 ms    ~370 ms  442 ms       331 ms   2.3 ms
//
// So: removing one of the two sorts changes nothing, the ticket's own
// LIMIT/OFFSET walk is a wash, and the only no-schema-change shape that beats
// the current query (the Go histogram fold, ~1.4x) buys it by streaming up to
// one row per usage row into Go — the exact materialization #68 removed. What
// actually moves the number is a covering index (3-5x), which is a schema
// change, not a query change. See docs/workflows/federation.md.
package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// perf192Spec describes a fixture: `rows` usage_log rows, a share of them
// plain (fed_direction = ”, the local overlay's rows), spread uniformly over
// `spanDays` ending at a fixed "now".
type perf192Spec struct {
	rows      int
	plainFrac float64
	spanDays  int
	seed      int64
}

var (
	// perf192Dense is the ticket's row counts (300 k rows, 78 % plain = the
	// quoted "234 k of 300 k") packed into one 30-day window: the busiest
	// 30-day drawer a hub can have at that ledger size.
	perf192Dense = perf192Spec{rows: 300_000, plainFrac: 0.78, spanDays: 30, seed: 192}
	// perf192Real is the density that reproduces the ticket's quoted TIMES
	// (217 ms at 30 d, 506-555 ms all-time): ~135 k rows over four months,
	// 78 % plain — a homelab hub at ~1 k requests/day with retention on.
	perf192Real = perf192Spec{rows: 135_000, plainFrac: 0.78, spanDays: 120, seed: 192}
	// perf192Year is the dense ledger spread over a year: the 30-day window
	// then sees ~1/12 of the rows and all-time sees every one of them.
	perf192Year = perf192Spec{rows: 300_000, plainFrac: 0.78, spanDays: 365, seed: 192}
	// perf192Small is small enough to rebuild inside a plan probe.
	perf192Small = perf192Spec{rows: 20_000, plainFrac: 0.78, spanDays: 30, seed: 192}
)

// perf192Now is the fixture's fixed "now": every window below derives from it,
// so a benchmark run today and one next year measure the same window.
var perf192Now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// perf192PickFixture reads FEDPERF192_LEDGER.
func perf192PickFixture() perf192Spec {
	switch os.Getenv("FEDPERF192_LEDGER") {
	case "real":
		return perf192Real
	case "year":
		return perf192Year
	default:
		return perf192Dense
	}
}

// perf192Latency is a plausible relay latency: lognormal around ~600 ms with a
// long streaming tail, clamped to the ms range the column holds.
func perf192Latency(rng *rand.Rand) int64 {
	v := math.Exp(6.4 + 1.5*rng.NormFloat64())
	if v < 1 {
		v = 1
	}
	if v > 300_000 {
		v = 300_000
	}
	return int64(v)
}

// perf192Build seeds a fixture into a fresh migrated database.
func perf192Build(b testing.TB, spec perf192Spec) *sql.DB {
	b.Helper()
	d, err := db.Open(b.TempDir() + "/fixture.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Close() })
	if err := db.Migrate(d); err != nil {
		b.Fatal(err)
	}
	hash, _ := auth.HashPassword("pass1234")
	owner, err := store.CreateUser(d, "owner", "", hash, "user")
	if err != nil {
		b.Fatal(err)
	}
	peerIDs := make([]int64, 0, 3)
	for _, name := range []string{"spoke-a", "spoke-b", "spoke-c"} {
		p, _, err := store.CreatePeer(d, name, owner.ID)
		if err != nil {
			b.Fatal(err)
		}
		peerIDs = append(peerIDs, p.ID)
	}

	rng := rand.New(rand.NewSource(spec.seed))
	spanSecs := int64(time.Duration(spec.spanDays) * 24 * time.Hour / time.Second)
	start := perf192Now.Add(-time.Duration(spec.spanDays) * 24 * time.Hour)
	const txBatch = 20_000
	for off := 0; off < spec.rows; off += txBatch {
		end := off + txBatch
		if end > spec.rows {
			end = spec.rows
		}
		tx, err := d.Begin()
		if err != nil {
			b.Fatal(err)
		}
		for i := off; i < end; i++ {
			ts := start.Add(time.Duration(rng.Int63n(spanSecs)) * time.Second)
			dir := ""
			var peer any
			if rng.Float64() >= spec.plainFrac {
				dir = "served"
				peer = peerIDs[rng.Intn(len(peerIDs))]
			}
			if _, err := tx.Exec(`INSERT INTO usage_log(ts, endpoint, prompt_tokens, completion_tokens,
					latency_ms, status_code, fed_direction, fed_peer_id) VALUES(?,?,?,?,?,?,?,?)`,
				ts.Format(time.RFC3339), "chat", rng.Int63n(2000), rng.Int63n(900),
				perf192Latency(rng), 200, dir, peer); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
	var plain, fed int
	if err := d.QueryRow(`SELECT count(*) FROM usage_log WHERE fed_direction = ''`).Scan(&plain); err != nil {
		b.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM usage_log WHERE fed_direction = 'served' AND fed_peer_id > 0`).Scan(&fed); err != nil {
		b.Fatal(err)
	}
	b.Logf("fixture: %d rows (%d plain, %d fed served), span %d d ending %s",
		spec.rows, plain, fed, spec.spanDays, perf192Now.Format(time.RFC3339))
	return d
}

// perf192Window is one (window, bucket width) pair the API would produce:
// minute ≤ 24 h, hour ≤ 31 d, day beyond.
type perf192Window struct {
	name          string
	since, until  string
	bucketMinutes int
}

func perf192Windows() []perf192Window {
	since := func(d int) string { return perf192Now.Add(-time.Duration(d) * 24 * time.Hour).Format(time.RFC3339) }
	return []perf192Window{
		{"1d", since(1), "", 1},
		{"7d", since(7), "", 60},
		{"30d", since(30), "", 60},
		{"all", "0000-01-01T00:00:00Z", "", 1440},
	}
}

// ---- the candidate shapes ------------------------------------------------
// Each builder returns the SQL a store would run, so the plan probe and the
// timing loop cannot drift from each other.

func perf192LocalWhere(bucketSecs int64, since, until string) (string, []any) {
	where := `fed_direction = '' AND ts >= ? AND unixepoch(ts) IS NOT NULL`
	args := []any{bucketSecs, since}
	if until != "" {
		where += ` AND ts < ?`
		args = append(args, until)
	}
	return where, args
}

// sqlCurrent is the query as it stands in fedperf.go: two window groups (one
// ordered by lat for ROW_NUMBER, one unordered for the aggregates), so the
// plan carries two USE TEMP B-TREE FOR ORDER BY.
func sqlCurrent(bucketSecs int64, since, until string) (string, []any) {
	where, args := perf192LocalWhere(bucketSecs, since, until)
	return `
		WITH l AS (
			SELECT (unixepoch(ts) / ?) AS bucket,
			       CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END AS lat
			FROM usage_log WHERE ` + where + `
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
		WHERE rn = MAX(1, (95 * n + 99) / 100)`, args
}

// sqlOneWindow shares ONE window spec across all five functions (full frame),
// so the plan carries one sort instead of two. The ticket's premise is that
// this is where the time goes; BenchmarkFedPerf192Shapes shows it is not.
func sqlOneWindow(bucketSecs int64, since, until string) (string, []any) {
	where, args := perf192LocalWhere(bucketSecs, since, until)
	return `
		WITH l AS (
			SELECT (unixepoch(ts) / ?) AS bucket,
			       CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END AS lat
			FROM usage_log WHERE ` + where + `
		), r AS (
			SELECT bucket, lat,
			       ROW_NUMBER() OVER w AS rn,
			       COUNT(*)     OVER w AS n,
			       SUM(lat)     OVER w AS total,
			       MIN(lat)     OVER w AS lo,
			       MAX(lat)     OVER w AS hi
			FROM l WINDOW w AS (PARTITION BY bucket ORDER BY lat
			                    ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
		)
		SELECT bucket, lo, hi, total, n, lat FROM r
		WHERE rn = MAX(1, (95 * n + 99) / 100)`, args
}

// sqlGroupBy is the aggregate half alone: a plain GROUP BY, no percentile.
func sqlGroupBy(bucketSecs int64, since, until string) (string, []any) {
	where, args := perf192LocalWhere(bucketSecs, since, until)
	return `
		SELECT (unixepoch(ts) / ?) AS bucket,
		       MIN(CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END) AS lo,
		       MAX(CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END) AS hi,
		       SUM(CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END) AS total,
		       COUNT(*) AS n, 0 AS p95
		FROM usage_log WHERE ` + where + ` GROUP BY bucket`, args
}

// sqlHistogram is the (bucket, latency) histogram: one row per distinct
// latency per bucket. The window walk then runs over distinct latencies
// instead of rows.
func sqlHistogram(bucketSecs int64, since, until string) (string, []any) {
	where, args := perf192LocalWhere(bucketSecs, since, until)
	return `SELECT (unixepoch(ts) / ?) AS bucket,
			CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END AS lat,
			COUNT(*) AS c
		FROM usage_log WHERE ` + where + ` GROUP BY bucket, lat`, args
}

// perf192Agg is one bucket's aggregate — the shared comparison unit. The
// string form is the checksum, so two shapes that agree are byte-equal.
type perf192Agg struct {
	bucket, lo, hi, total, n, p95 int64
}

func (a perf192Agg) String() string {
	return fmt.Sprintf("%d:%d/%d/%d/%d/%d", a.bucket, a.lo, a.total, a.p95, a.hi, a.n)
}

// perf192Drain runs a per-bucket aggregate query and returns a checksum of
// what it produced plus how long the round trip took.
func perf192Drain(b testing.TB, d *sql.DB, query string, args ...any) (string, time.Duration) {
	b.Helper()
	start := time.Now()
	rows, err := d.QueryContext(context.Background(), query, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a perf192Agg
		if err := rows.Scan(&a.bucket, &a.lo, &a.hi, &a.total, &a.n, &a.p95); err != nil {
			b.Fatal(err)
		}
		out = append(out, a.String())
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	sort.Strings(out)
	return fmt.Sprintf("%d|%s", len(out), strings.Join(out, ";")), time.Since(start)
}

// perf192Walk is the ticket's proposal: GROUP BY for count/sum/min/max, then
// one bounded LIMIT/OFFSET query per bucket for the exact nearest-rank p95.
// The per-bucket query repeats the window bounds: a bucket straddling `until`
// must not pull in rows the GROUP BY left out.
func perf192Walk(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
	bucketSecs := int64(w.bucketMinutes * 60)
	q, args := sqlGroupBy(bucketSecs, w.since, w.until)
	start := time.Now()
	type row struct{ bucket, lo, hi, total, n int64 }
	var rowsIn []row
	qs, err := d.QueryContext(context.Background(), q, args...)
	if err != nil {
		b.Fatal(err)
	}
	for qs.Next() {
		var r row
		var ignored int64 // the placeholder p95 column the drain-shaped query carries
		if err := qs.Scan(&r.bucket, &r.lo, &r.hi, &r.total, &r.n, &ignored); err != nil {
			qs.Close()
			b.Fatal(err)
		}
		rowsIn = append(rowsIn, r)
	}
	if err := qs.Err(); err != nil {
		qs.Close()
		b.Fatal(err)
	}
	qs.Close()

	var out []string
	for _, r := range rowsIn {
		k := (95*r.n + 99) / 100
		if k < 1 {
			k = 1
		}
		lo := time.Unix(r.bucket*bucketSecs, 0).UTC().Format(time.RFC3339)
		hi := time.Unix(r.bucket*bucketSecs+bucketSecs, 0).UTC().Format(time.RFC3339)
		if w.until != "" && w.until < hi {
			hi = w.until
		}
		var p95 int64
		err := d.QueryRowContext(context.Background(), `SELECT CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END
			FROM usage_log WHERE fed_direction = '' AND ts >= ? AND ts < ?
			ORDER BY 1 LIMIT 1 OFFSET ?`, lo, hi, k-1).Scan(&p95)
		if err != nil {
			b.Fatal(err)
		}
		out = append(out, perf192Agg{r.bucket, r.lo, r.hi, r.total, r.n, p95}.String())
	}
	sort.Strings(out)
	return fmt.Sprintf("%d|%s", len(out), strings.Join(out, ";")), time.Since(start)
}

// perf192Cell is one histogram entry: how many rows in the bucket had exactly
// this latency.
type perf192Cell struct{ lat, c int64 }

// perf192HistGo folds the histogram in Go: the cumulative count crosses the
// nearest-rank index at the p95 latency. The per-bucket sort is explicit, so
// it does not lean on the group-by output order. This is the shape that buys
// ~1.4x by streaming up to one row per usage row into Go — what #68 removed.
func perf192HistGo(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
	q, args := sqlHistogram(int64(w.bucketMinutes*60), w.since, w.until)
	start := time.Now()
	rows, err := d.QueryContext(context.Background(), q, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	hist := map[int64][]perf192Cell{}
	for rows.Next() {
		var bk, lat, c int64
		if err := rows.Scan(&bk, &lat, &c); err != nil {
			b.Fatal(err)
		}
		hist[bk] = append(hist[bk], perf192Cell{lat, c})
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	rows.Close()

	var out []string
	keys := make([]int64, 0, len(hist))
	for k := range hist {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, bk := range keys {
		cs := hist[bk]
		sort.Slice(cs, func(i, j int) bool { return cs[i].lat < cs[j].lat })
		var n, total int64
		lo, hi := cs[0].lat, cs[len(cs)-1].lat
		for _, c := range cs {
			n += c.c
			total += c.lat * c.c
		}
		k := (95*n + 99) / 100
		if k < 1 {
			k = 1
		}
		var cum, p95 int64
		for _, c := range cs {
			cum += c.c
			if cum >= k {
				p95 = c.lat
				break
			}
		}
		out = append(out, perf192Agg{bk, lo, hi, total, n, p95}.String())
	}
	sort.Strings(out)
	return fmt.Sprintf("%d|%s", len(out), strings.Join(out, ";")), time.Since(start)
}

// perf192Guard is the row-count guard shipped by #192: COUNT(*) over the
// window touches no column outside idx_usage_ts, so it is index-only.
func perf192Guard(since, until string) (string, []any) {
	q := `SELECT COUNT(*) FROM usage_log WHERE ts >= ?`
	args := []any{since}
	if until != "" {
		q += ` AND ts < ?`
		args = append(args, until)
	}
	return q, args
}

type perf192Shape struct {
	name string
	run  func(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration)
}

var perf192Shapes = []perf192Shape{
	{"current", func(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
		q, args := sqlCurrent(int64(w.bucketMinutes*60), w.since, w.until)
		return perf192Drain(b, d, q, args...)
	}},
	{"one-window", func(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
		q, args := sqlOneWindow(int64(w.bucketMinutes*60), w.since, w.until)
		return perf192Drain(b, d, q, args...)
	}},
	{"group-by", func(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
		q, args := sqlGroupBy(int64(w.bucketMinutes*60), w.since, w.until)
		return perf192Drain(b, d, q, args...)
	}},
	{"walk", perf192Walk},
	{"histogram-go", perf192HistGo},
}

// BenchmarkFedPerf192Shapes times every candidate shape on every window,
// median of -benchtime runs, and fails if a shape disagrees with `current`
// bucket for bucket — a "faster" shape that changes an answer is not faster.
func BenchmarkFedPerf192Shapes(b *testing.B) {
	d := perf192Build(b, perf192PickFixture())
	for _, w := range perf192Windows() {
		var baseline string
		for _, sh := range perf192Shapes {
			b.Run(w.name+"/"+sh.name, func(b *testing.B) {
				var last string
				var ts []float64
				for i := 0; i < b.N; i++ {
					sum, dur := sh.run(b, d, w)
					last = sum
					ts = append(ts, float64(dur.Microseconds()))
				}
				sort.Float64s(ts)
				b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
				// group-by carries a placeholder p95 (it is the aggregate
				// half alone), so it is not comparable; every other shape
				// must agree with `current` bucket for bucket.
				if sh.name == "current" {
					baseline = last
				} else if sh.name != "group-by" && last != baseline {
					b.Errorf("%s/%s disagrees with current\n current: %.200s\n shape:  %.200s", w.name, sh.name, baseline, last)
				}
			})
		}
	}
}

// BenchmarkFedPerf192GuardCost times the shipped guard against the
// reconstruction it fronts: the guard must be noise next to the query.
func BenchmarkFedPerf192GuardCost(b *testing.B) {
	d := perf192Build(b, perf192PickFixture())
	for _, w := range perf192Windows() {
		gq, gargs := perf192Guard(w.since, w.until)
		cq, cargs := sqlCurrent(int64(w.bucketMinutes*60), w.since, w.until)
		b.Run(w.name+"/guard", func(b *testing.B) {
			var ts []float64
			for i := 0; i < b.N; i++ {
				start := time.Now()
				var n int64
				if err := d.QueryRowContext(context.Background(), gq, gargs...).Scan(&n); err != nil {
					b.Fatal(err)
				}
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			sort.Float64s(ts)
			b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
		})
		b.Run(w.name+"/reconstruction", func(b *testing.B) {
			var ts []float64
			for i := 0; i < b.N; i++ {
				_, dur := perf192Drain(b, d, cq, cargs...)
				ts = append(ts, float64(dur.Microseconds()))
			}
			sort.Float64s(ts)
			b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
		})
	}
}

// BenchmarkFedPerf192EndToEnd times the whole store.FedPerf call (both legs)
// — what the drawer actually waits for.
func BenchmarkFedPerf192EndToEnd(b *testing.B) {
	d := perf192Build(b, perf192PickFixture())
	for _, w := range perf192Windows() {
		b.Run(w.name, func(b *testing.B) {
			var ts []float64
			var nBuckets int
			for i := 0; i < b.N; i++ {
				start := time.Now()
				data, err := store.FedPerf(context.Background(), d, w.since, w.until, w.bucketMinutes)
				if err != nil {
					b.Fatal(err)
				}
				nBuckets = len(data.Buckets)
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			sort.Float64s(ts)
			b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
			b.Logf("%s: %d buckets, median %.1f ms", w.name, nBuckets, ts[len(ts)/2]/1000)
		})
	}
}

// perf192Plan prints EXPLAIN QUERY PLAN for one query.
func perf192Plan(b testing.TB, d *sql.DB, label, q string, args ...any) {
	b.Helper()
	rows, err := d.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notdetail int
		var detail string
		if err := rows.Scan(&id, &parent, &notdetail, &detail); err != nil {
			b.Fatal(err)
		}
		plan = append(plan, detail)
	}
	b.Logf("PLAN %s:\n\t%s", label, strings.Join(plan, "\n\t"))
}

// BenchmarkFedPerf192Plan prints the plans behind the claims: the ticket's two
// temp B-trees, the one-sort variant, the GROUP BY, and the guard's covering
// index.
func BenchmarkFedPerf192Plan(b *testing.B) {
	d := perf192Build(b, perf192Small)
	w := perf192Windows()[2]
	bsec := int64(w.bucketMinutes * 60)
	q, args := sqlCurrent(bsec, w.since, w.until)
	perf192Plan(b, d, "current", q, args...)
	q, args = sqlOneWindow(bsec, w.since, w.until)
	perf192Plan(b, d, "one-window", q, args...)
	q, args = sqlGroupBy(bsec, w.since, w.until)
	perf192Plan(b, d, "group-by", q, args...)
	q, args = perf192Guard(w.since, w.until)
	perf192Plan(b, d, "guard", q, args...)
}

// BenchmarkFedPerf192WhereTheTimeGoes peels the query apart: the scan alone,
// the scan without the junk-ts guard, a full table scan instead of the index,
// and the same shapes against a covering index. This is the evidence that the
// bill is the per-row table lookup plus the window pass, not the second sort.
//
// (A correlated subquery is NOT an option for the walk: SQLite refuses an
// outer reference inside LIMIT/OFFSET — "no such column: g.n" — so the
// ticket's walk cannot be collapsed into one statement.)
func BenchmarkFedPerf192WhereTheTimeGoes(b *testing.B) {
	d := perf192Build(b, perf192PickFixture())
	w := perf192Windows()[2]
	bsec := int64(w.bucketMinutes * 60)
	_, args := perf192LocalWhere(bsec, w.since, w.until)
	cases := []struct {
		name string
		q    string
		a    []any
	}{
		{"scan-index", `SELECT COUNT(*) FROM usage_log WHERE fed_direction = '' AND ts >= ? AND unixepoch(ts) IS NOT NULL`, args[1:]},
		{"scan-index-no-junkguard", `SELECT COUNT(*) FROM usage_log WHERE fed_direction = '' AND ts >= ?`, args[1:]},
		{"scan-fulltable", `SELECT COUNT(*) FROM usage_log WHERE fed_direction = '' AND +ts >= ?`, args[1:]},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			var ts []float64
			for i := 0; i < b.N; i++ {
				start := time.Now()
				var n int64
				if err := d.QueryRowContext(context.Background(), c.q, c.a...).Scan(&n); err != nil {
					b.Fatal(err)
				}
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			sort.Float64s(ts)
			b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
		})
	}
	for _, withIdx := range []bool{false, true} {
		tag := "noindex"
		if withIdx {
			tag = "covering"
			if _, err := d.ExecContext(context.Background(),
				`CREATE INDEX idx_usage_local_ts_lat ON usage_log(ts, latency_ms) WHERE fed_direction = ''`); err != nil {
				b.Fatal(err)
			}
		}
		for _, sh := range []perf192Shape{perf192Shapes[0], perf192Shapes[1], perf192Shapes[2], perf192Shapes[3], perf192Shapes[4]} {
			b.Run(tag+"/"+sh.name, func(b *testing.B) {
				var ts []float64
				for i := 0; i < b.N; i++ {
					_, dur := sh.run(b, d, w)
					ts = append(ts, float64(dur.Microseconds()))
				}
				sort.Float64s(ts)
				b.ReportMetric(ts[len(ts)/2]/1000, "ms/median")
			})
		}
		if _, err := d.Exec(`DROP INDEX IF EXISTS idx_usage_local_ts_lat`); err != nil {
			b.Fatal(err)
		}
	}
}
