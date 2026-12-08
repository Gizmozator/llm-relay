// Ticket #207 measurement harness: what a covering index for the fed-perf local
// overlay actually buys, and what it costs the write path.
//
// #192 measured the read side and left the number in the ticket (115 → 74 ms at
// 30 d, 493 → 319 ms all-time) but stopped there, on one fixture. A covering
// index on usage_log is not free: usage_log is the largest table in the box,
// retention defaults to forever, and EVERY index entry is maintained inside the
// usage recorder's insert — the hot path that is the ceiling on all metering
// and that drops rows when it falls behind. So this file measures both sides of
// that trade and nothing else:
//
//	read   — the shipped overlay query, same fixture, index absent vs present,
//	         several fixtures and window widths, median of -benchtime runs;
//	shape  — which index definition earns its keep (the ticket's six-column
//	         suggestion vs the narrow partial index the query actually covers);
//	write  — insert throughput through the recorder's real write shape
//	         (store.InsertUsageContext, one transaction per event, plus the
//	         key touch), index absent vs present, at saturation and at a
//	         realistic fixed rate;
//	size   — the index's own b-tree and the whole-file growth, at the fixture
//	         sizes a multi-year box really reaches.
//
// Everything here is a benchmark: `go test ./internal/store/` compiles and
// skips it, so `make ci` never pays for a fixture.
//
//	go test ./internal/store/ -run '^$' -bench 'BenchmarkFedPerf207' -benchtime 7x
//	FEDPERF192_LEDGER=dense|real|year   (default dense)
//	FED207_ROWS=1500000 FED207_SPAN_DAYS=1095   (multi-year fixture)
//
// The read numbers are only trustworthy if the index cannot change an answer,
// and every read benchmark here compares the checksum of what the query
// produced with and without the index and fails on a difference. p95 exactness
// itself is TestFedPerfLocalP95ExactDifferential's job.
package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
	"llm-relay/internal/usage"
)

// perf207IdxName is the candidate index's name, so every shape below swaps the
// definition while the plan pins and the size probe keep naming one thing.
const perf207IdxName = "idx_usage_local_ts_lat"

// perf207Shape is one candidate index definition. `ddl` is what a migration
// would run; `needFull` records whether the definition has to be non-partial
// (it is only a label — the probe measures what SQLite does with it).
type perf207Shape struct {
	name string
	ddl  string
}

// The candidates. `partial` is the narrow one the overlay query actually covers:
// the query reads only ts and latency_ms out of the table, and its WHERE already
// pins fed_direction = ”, so a partial index keyed (ts, latency_ms) holds every
// column the pass touches. `ticket-wide` is the six-column shape the ticket
// names; the overlay never reads tokens or cost, so those columns can only add
// size and write cost. `full` and `partial-wide` are the two ways a well-meaning
// follow-up usually grows an index after it ships.
func perf207Shapes() []perf207Shape {
	return []perf207Shape{
		{"partial", fmt.Sprintf(`CREATE INDEX %s ON usage_log(ts, latency_ms) WHERE fed_direction = ''`, perf207IdxName)},
		{"ticket-wide", fmt.Sprintf(`CREATE INDEX %s ON usage_log(ts, fed_direction, latency_ms,
			prompt_tokens, completion_tokens, cost_total)`, perf207IdxName)},
		{"partial-wide", fmt.Sprintf(`CREATE INDEX %s ON usage_log(ts, latency_ms, prompt_tokens,
			completion_tokens, cost_total) WHERE fed_direction = ''`, perf207IdxName)},
		{"full", fmt.Sprintf(`CREATE INDEX %s ON usage_log(ts, latency_ms)`, perf207IdxName)},
		// "narrow-predicate" narrows the partial predicate with the junk-ts guard
		// the overlay itself writes, and it is the better index on paper: no other
		// reader states `unixepoch(ts) IS NOT NULL`, so the index becomes invisible
		// to the ledger reads the plain partial index lures onto a rowid-lookup
		// path, and the overlay reads get faster still. It cannot ship: a partial
		// index predicate may not call a non-deterministic function, and SQLite then
		// refuses INSERT ... VALUES('now',...) on usage_log. Measured anyway, since
		// the comparison is what justifies the shipped shape.
		{"narrow-predicate", fmt.Sprintf(`CREATE INDEX %s ON usage_log(ts, latency_ms)
			WHERE fed_direction = '' AND unixepoch(ts) IS NOT NULL`, perf207IdxName)},
	}
}

// perf207Fixture is a ledger spec plus a label. Reuses #192's builder so the
// fixtures are the same bytes #192 measured on.
type perf207Fixture struct {
	label string
	spec  perf192Spec
}

// perf207Fixtures are the ledgers worth arguing over: #192's three, plus the
// multi-year size a box with retention=forever really reaches. FEDPERF207_ALL=1
// runs every one; the default is the single fixture named by
// FEDPERF192_LEDGER (same env var #192 uses, so both harnesses agree).
func perf207Fixtures() []perf207Fixture {
	if os.Getenv("FEDPERF207_ALL") == "1" {
		return []perf207Fixture{
			{"real", perf192Real},
			{"dense", perf192Dense},
			{"year", perf192Year},
			{"multiyear", perf207MultiYear()},
		}
	}
	switch os.Getenv("FEDPERF192_LEDGER") {
	case "real":
		return []perf207Fixture{{"real", perf192Real}}
	case "year":
		return []perf207Fixture{{"year", perf192Year}}
	case "multiyear":
		return []perf207Fixture{{"multiyear", perf207MultiYear()}}
	default:
		return []perf207Fixture{{"dense", perf192Dense}}
	}
}

// perf207MultiYear is the multi-year ledger: ~1.5 M rows over three years at
// the same density as #192's `real` fixture (~1.3 k requests/day). Override
// with FED207_ROWS / FED207_SPAN_DAYS.
func perf207MultiYear() perf192Spec {
	rows, span := 1_500_000, 1095
	if v := os.Getenv("FED207_ROWS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			rows = n
		}
	}
	if v := os.Getenv("FED207_SPAN_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			span = n
		}
	}
	return perf192Spec{rows: rows, plainFrac: 0.78, spanDays: span, seed: 207}
}

// perf207DropIndex removes the candidate index if present.
func perf207DropIndex(b testing.TB, d *sql.DB) {
	b.Helper()
	if _, err := d.Exec(`DROP INDEX IF EXISTS ` + perf207IdxName); err != nil {
		b.Fatal(err)
	}
}

// perf207IndexBytes returns the candidate index's b-tree size in bytes via
// dbstat, plus the whole-file size. dbstat is a virtual table, so this reads
// the pages as they are on disk rather than trusting the file's apparent size
// (freelist pages from a previous DROP INDEX would otherwise be counted).
func perf207IndexBytes(b testing.TB, d *sql.DB) (idx, total int64) {
	b.Helper()
	var n int64
	err := d.QueryRow(`SELECT COALESCE(SUM(pgsize),0) FROM dbstat WHERE name = ?`, perf207IdxName).Scan(&n)
	if err != nil {
		b.Fatalf("dbstat: %v", err)
	}
	idx = n
	var pages, pageSize int64
	if err := d.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		b.Fatal(err)
	}
	if err := d.QueryRow(`PRAGMA page_size`).Scan(&pageSize); err != nil {
		b.Fatal(err)
	}
	return idx, pages * pageSize
}

// perf207Plan returns EXPLAIN QUERY PLAN's detail lines for the overlay query.
func perf207Plan(b testing.TB, d *sql.DB, q string, args ...any) []string {
	b.Helper()
	rows, err := d.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			b.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	return out
}

// perf207Overlay runs the shipped overlay query (sqlCurrent is #192's copy of
// fedperf.go's statement) and returns its checksum + duration.
func perf207Overlay(b testing.TB, d *sql.DB, w perf192Window) (string, time.Duration) {
	b.Helper()
	q, args := sqlCurrent(int64(w.bucketMinutes*60), w.since, w.until)
	return perf192Drain(b, d, q, args...)
}

// medianOf is the median of a sample.
func medianOf(ts []float64) float64 {
	s := append([]float64(nil), ts...)
	sort.Float64s(s)
	if len(s) == 0 {
		return 0
	}
	return s[len(s)/2]
}

// medianMs is the median of a microsecond sample, in ms.
func medianMs(ts []float64) float64 { return medianOf(ts) / 1000 }

// BenchmarkFedPerf207OverlayIndex is the headline re-measurement of #192's
// claim: the shipped query, on one fixture, with the candidate index absent,
// present, and absent again. The third leg is not decoration — it says the
// middle leg was the index and not page-cache warm-up or a drifting OS cache.
// Every leg must produce the same checksum.
func BenchmarkFedPerf207OverlayIndex(b *testing.B) {
	// The definition migration 0048 actually ships, so the headline figures are
	// for the index that lands and not for a rejected relative.
	shipped := perf207Shapes()[0]
	for _, f := range perf207Fixtures() {
		d := perf192Build(b, f.spec)
		ddl := shipped.ddl
		perf207DropIndex(b, d)
		for _, w := range perf192Windows() {
			q, args := sqlCurrent(int64(w.bucketMinutes*60), w.since, w.until)
			base, _ := perf192Drain(b, d, q, args...)
			b.Run(f.label+"/"+w.name+"/noindex", func(b *testing.B) {
				var ts []float64
				for i := 0; i < b.N; i++ {
					s, dur := perf207Overlay(b, d, w)
					if s != base {
						b.Errorf("noindex leg disagrees with the pre-measure")
					}
					ts = append(ts, float64(dur.Microseconds()))
				}
				b.ReportMetric(medianMs(ts), "ms/median")
				b.Logf("plan: %v", perf207Plan(b, d, q, args...))
			})
			if _, err := d.Exec(ddl); err != nil {
				b.Fatal(err)
			}
			b.Run(f.label+"/"+w.name+"/index", func(b *testing.B) {
				var ts []float64
				for i := 0; i < b.N; i++ {
					s, dur := perf207Overlay(b, d, w)
					if s != base {
						b.Errorf("index changed the answer\n noindex: %.300s\n index:   %.300s", base, s)
					}
					ts = append(ts, float64(dur.Microseconds()))
				}
				b.ReportMetric(medianMs(ts), "ms/median")
				b.Logf("plan: %v", perf207Plan(b, d, q, args...))
			})
			perf207DropIndex(b, d)
			b.Run(f.label+"/"+w.name+"/noindex-again", func(b *testing.B) {
				var ts []float64
				for i := 0; i < b.N; i++ {
					s, dur := perf207Overlay(b, d, w)
					if s != base {
						b.Errorf("dropping the index changed the answer")
					}
					ts = append(ts, float64(dur.Microseconds()))
				}
				b.ReportMetric(medianMs(ts), "ms/median")
			})
		}
	}
}

// BenchmarkFedPerf207IndexShapes compares the candidate index definitions on
// the same fixture: read time at the two windows that matter, and the b-tree
// each one costs. The ticket proposes six columns; the overlay reads two.
func BenchmarkFedPerf207IndexShapes(b *testing.B) {
	for _, f := range perf207Fixtures() {
		d := perf192Build(b, f.spec)
		windows := []perf192Window{perf192Windows()[2], perf192Windows()[3]} // 30d, all
		perf207DropIndex(b, d)
		base := map[string]string{}
		baseMs := map[string]float64{}
		for _, w := range windows {
			sum, _ := perf207Overlay(b, d, w)
			base[w.name] = sum
			var ts []float64
			for i := 0; i < b.N; i++ {
				_, dur := perf207Overlay(b, d, w)
				ts = append(ts, float64(dur.Microseconds()))
			}
			baseMs[w.name] = medianMs(ts)
			b.Logf("%s/noindex %s: %.1f ms", f.label, w.name, baseMs[w.name])
		}
		for _, sh := range perf207Shapes() {
			perf207DropIndex(b, d)
			start := time.Now()
			if _, err := d.Exec(sh.ddl); err != nil {
				b.Fatal(err)
			}
			build := time.Since(start)
			idxBytes, total := perf207IndexBytes(b, d)
			for _, w := range windows {
				b.Run(f.label+"/"+sh.name+"/"+w.name, func(b *testing.B) {
					var ts []float64
					for i := 0; i < b.N; i++ {
						s, dur := perf207Overlay(b, d, w)
						if s != base[w.name] {
							b.Errorf("%s changed the answer at %s", sh.name, w.name)
						}
						ts = append(ts, float64(dur.Microseconds()))
					}
					med := medianMs(ts)
					b.ReportMetric(med, "ms/median")
					b.ReportMetric(baseMs[w.name]/med, "speedup")
					b.ReportMetric(float64(idxBytes)/1048576, "idx_MiB")
					b.ReportMetric(float64(total)/1048576, "db_MiB")
					b.Logf("%s build %v, index %.2f MiB, db %.2f MiB, %s: %.1f ms (base %.1f ms, %.2fx)",
						sh.name, build.Round(time.Millisecond), float64(idxBytes)/1048576,
						float64(total)/1048576, w.name, med, baseMs[w.name], baseMs[w.name]/med)
				})
			}
		}
		perf207DropIndex(b, d)
	}
}

// ---- write path ----------------------------------------------------------

// perf207SeedKeys creates the user + key the recorder's write shape needs
// (InsertUsageContext + TouchKeyContext, one transaction each — exactly what
// internal/usage/recorder.go does per event on main today).
func perf207SeedKeys(b testing.TB, d *sql.DB) (userID, keyID int64) {
	b.Helper()
	hash, _ := auth.HashPassword("pass1234")
	u, err := store.CreateUser(d, "perf207", "", hash, "user")
	if err != nil {
		b.Fatal(err)
	}
	k, err := store.CreateKey(d, u.ID, "k", "hash-perf207", "pfx")
	if err != nil {
		b.Fatal(err)
	}
	return u.ID, k.ID
}

// perf207Event is one realistic usage event: the columns a proxied chat
// request actually fills.
func perf207Event(userID, keyID int64, i int, rng *randReader) *store.UsageEvent {
	ts := perf192Now.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
	return &store.UsageEvent{
		TS: ts, UserID: userID, KeyID: keyID, KeyName: "k",
		ClientIP: "203.0.113.9", SessionID: fmt.Sprintf("s%d", i%500), Endpoint: "chat",
		ModelID: int64(1 + i%20), ModelRequ: "m", ModelUpstream: "m",
		Prompt:     rng.n(2000),
		Completion: rng.n(900),
		CostTotal:  rng.n(5000),
		Status:     200,
		LatencyMS:  rng.n(4000) + 50,
	}
}

// randReader is a tiny deterministic number source (avoids pulling math/rand
// into a file that also runs under -race with parallel benches).
type randReader struct{ x uint64 }

func newRand(seed uint64) *randReader { return &randReader{x: seed*2862933555777941757 + 3037000493} }

func (r *randReader) n(max int64) int64 {
	if max <= 0 {
		return 0
	}
	r.x ^= r.x << 13
	r.x ^= r.x >> 7
	r.x ^= r.x << 17
	return int64(r.x % uint64(max))
}

// perf207InsertLoop is the recorder's write shape, run directly: one
// InsertUsageContext + one TouchKeyContext per event, each its own
// transaction, one writer. That is what internal/usage/recorder.go does today
// (no batching on main), so it is the shape the index has to be priced against.
func perf207InsertLoop(b testing.TB, d *sql.DB, userID, keyID int64, n int, rng *randReader) (time.Duration, []float64) {
	b.Helper()
	per := make([]float64, 0, n)
	start := time.Now()
	for i := 0; i < n; i++ {
		e := perf207Event(userID, keyID, i, rng)
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := store.InsertUsageContext(ctx, d, e)
		cancel()
		if err != nil {
			b.Fatal(err)
		}
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		err = store.TouchKeyContext(ctx, d, keyID, e.TS)
		cancel()
		if err != nil {
			b.Fatal(err)
		}
		per = append(per, float64(time.Since(t0).Microseconds()))
	}
	return time.Since(start), per
}

// BenchmarkFedPerf207WriteAmplification prices the index on the hot path: the
// recorder's exact write shape (InsertUsageContext + TouchKeyContext, one
// transaction each, one writer) at saturation, with the median and p99 per event.
//
// Every shape gets a FRESH fixture. Sharing one database across the legs would
// bias the table: each leg appends thousands of rows, so whichever shape happened
// to run last would be writing into a bigger, more fragmented ledger than the
// first — and the whole point of the number is a few percent of difference.
func BenchmarkFedPerf207WriteAmplification(b *testing.B) {
	for _, f := range perf207Fixtures() {
		for _, sh := range append([]perf207Shape{{name: "noindex"}}, perf207Shapes()...) {
			d := perf192Build(b, f.spec)
			userID, keyID := perf207SeedKeys(b, d)
			if sh.ddl != "" {
				if _, err := d.Exec(sh.ddl); err != nil {
					b.Fatal(err)
				}
			}
			const n = 4000
			b.Run(f.label+"/"+sh.name, func(b *testing.B) {
				var rates []float64
				var med, p99 []float64
				for i := 0; i < b.N; i++ {
					dur, per := perf207InsertLoop(b, d, userID, keyID, n, newRand(uint64(i+1)))
					rates = append(rates, float64(n)/(dur.Seconds()))
					sort.Float64s(per)
					med = append(med, per[len(per)/2])
					p99 = append(p99, per[int(float64(len(per))*0.99)])
				}
				b.ReportMetric(medianOf(rates), "ev/s")
				b.ReportMetric(medianOf(med), "us/median")
				b.ReportMetric(medianOf(p99), "us/p99")
				b.Logf("%s: %.0f ev/s, median %.0f us, p99 %.0f us", tagOf(sh), medianOf(rates), medianOf(med), medianOf(p99))
			})
			d.Close()
		}
	}
}

// tagOf names a shape for the log (the noindex sentinel has no ddl).
func tagOf(sh perf207Shape) string {
	if sh.ddl == "" {
		return "noindex"
	}
	return sh.name
}

// BenchmarkFedPerf207WriteAtRealisticRate measures the write cost at the rate a
// real box offers rather than at saturation, through the real recorder:
// 20 events/second is a busy homelab hub (≈1.7 M rows/year would be a large
// deployment; #192's `real` fixture is ~1.1 k/day). The recorder must drop
// nothing at this rate with or without the index — if it drops, the index has
// moved the drop-onset rate, which is the harm this ticket is about.
func BenchmarkFedPerf207WriteAtRealisticRate(b *testing.B) {
	for _, f := range perf207Fixtures() {
		d := perf192Build(b, f.spec)
		userID, keyID := perf207SeedKeys(b, d)
		const offered = 300
		const period = 50 * time.Millisecond // 20 ev/s
		for _, sh := range append([]perf207Shape{{name: "noindex"}}, perf207Shapes()...) {
			perf207DropIndex(b, d)
			if sh.ddl != "" {
				if _, err := d.Exec(sh.ddl); err != nil {
					b.Fatal(err)
				}
			}
			b.Run(f.label+"/"+tagOf(sh), func(b *testing.B) {
				var drain []float64
				for i := 0; i < b.N; i++ {
					var before, after int64
					if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&before); err != nil {
						b.Fatal(err)
					}
					rec := usage.NewRecorder(d)
					rec.Start()
					rng := newRand(uint64(i + 1))
					for j := 0; j < offered; j++ {
						rec.Submit(perf207Event(userID, keyID, j, rng))
						time.Sleep(period)
					}
					t0 := time.Now()
					rec.Close(60 * time.Second)
					drain = append(drain, float64(time.Since(t0).Microseconds()))
					if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&after); err != nil {
						b.Fatal(err)
					}
					// Every offered event must have landed: a shortfall is the
					// recorder dropping, which is the harm this ticket is about.
					if got := after - before; got != int64(offered) {
						b.Errorf("%s: ledger grew by %d, want %d — the recorder dropped %d event(s)",
							tagOf(sh), got, offered, int64(offered)-got)
					}
				}
				b.ReportMetric(medianOf(drain)/1000, "drain_ms")
				b.Logf("%s @20 ev/s: drain after the last Submit %.1f ms, zero drops",
					tagOf(sh), medianOf(drain)/1000)
			})
		}
		perf207DropIndex(b, d)
	}
}

// BenchmarkFedPerf207RecorderEndToEnd runs the real recorder (internal/usage)
// against a grown ledger, index absent vs each candidate: a burst that exactly
// fills the recorder's 1024-slot buffer, offered as fast as Submit will take,
// and the wall time from the first Submit until Close returns. Nothing may drop
// (the burst is buffer-sized), so the number is the writer's real ceiling
// including the channel handoff — the ceiling that decides when the recorder
// starts dropping.
func BenchmarkFedPerf207RecorderEndToEnd(b *testing.B) {
	for _, f := range perf207Fixtures() {
		const n = 1024 // the recorder's buffer: a burst this size cannot drop
		for _, sh := range append([]perf207Shape{{name: "noindex"}}, perf207Shapes()...) {
			d := perf192Build(b, f.spec)
			userID, keyID := perf207SeedKeys(b, d)
			if sh.ddl != "" {
				if _, err := d.Exec(sh.ddl); err != nil {
					b.Fatal(err)
				}
			}
			b.Run(f.label+"/"+tagOf(sh), func(b *testing.B) {
				var rates []float64
				for i := 0; i < b.N; i++ {
					var before, after int64
					if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&before); err != nil {
						b.Fatal(err)
					}
					rec := usage.NewRecorder(d)
					rec.Start()
					rng := newRand(uint64(i + 1))
					start := time.Now()
					for j := 0; j < n; j++ {
						rec.Submit(perf207Event(userID, keyID, j, rng))
					}
					rec.Close(60 * time.Second)
					dur := time.Since(start)
					if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&after); err != nil {
						b.Fatal(err)
					}
					if got := after - before; got != n {
						b.Errorf("%s: burst lost %d of %d events", tagOf(sh), n-got, n)
					}
					rates = append(rates, float64(n)/dur.Seconds())
				}
				b.ReportMetric(medianOf(rates), "ev/s")
				b.Logf("%s: burst of %d drained at %.0f ev/s", tagOf(sh), n, medianOf(rates))
			})
			d.Close()
		}
	}
}

// BenchmarkFedPerf207IndexSize measures the index's own b-tree and the whole
// file at each fixture size, and again after a DROP INDEX (so the reader can
// see that the space is not returned without VACUUM).
func BenchmarkFedPerf207IndexSize(b *testing.B) {
	for _, f := range perf207Fixtures() {
		d := perf192Build(b, f.spec)
		perf207DropIndex(b, d)
		_, before := perf207IndexBytes(b, d)
		for _, sh := range perf207Shapes() {
			perf207DropIndex(b, d)
			if _, err := d.Exec(sh.ddl); err != nil {
				b.Fatal(err)
			}
			idx, total := perf207IndexBytes(b, d)
			b.Run(f.label+"/"+sh.name, func(b *testing.B) {
				b.ReportMetric(float64(idx)/1048576, "idx_MiB")
				b.ReportMetric(float64(total)/1048576, "db_MiB")
				b.ReportMetric(float64(total-before)/1048576, "growth_MiB")
				b.Logf("%s/%s: index %.2f MiB, db %.2f -> %.2f MiB (+%.2f MiB)",
					f.label, sh.name, float64(idx)/1048576, float64(before)/1048576,
					float64(total)/1048576, float64(total-before)/1048576)
			})
		}
		perf207DropIndex(b, d)
		_, after := perf207IndexBytes(b, d)
		b.Logf("%s: file %.2f MiB before index, %.2f MiB after drop (freelist keeps the space)",
			f.label, float64(before)/1048576, float64(after)/1048576)
	}
}
