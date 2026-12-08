// Ticket #193 measurement harness. The ticket says the recorder "commits twice
// per request and never batches" and that this is "the ceiling on sustained
// throughput — when it falls behind, Submit drops usage rows". These
// benchmarks measure that claim instead of repeating it: what one request
// actually costs the writer, how fast the drain goes at a realistic and at a
// burst load, whether the 1024-slot buffer ever fills at plausible traffic,
// and where the per-request milliseconds live (transaction bookkeeping vs the
// INSERT itself). Everything here is a benchmark: plain `go test
// ./internal/usage/` compiles and skips them, so `make ci` never pays for a
// fixture.
//
//	go test ./internal/usage/ -run '^$' -bench 'Benchmark193' -benchtime 5x
package usage

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// bench193Queue is the recorder's buffer depth (NewRecorder). The whole
// question is whether this fills, so every fixture below is sized against it.
const bench193Queue = 1024

// bench193Now is a fixed clock so a run today and a run next year measure the
// same rows.
var bench193Now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// bench193Event is one plausible proxied request: a chat completion with a
// few hundred tokens, ~$0.0002 of cost, and a real key row to touch.
func bench193Event(i, keyID int64, userID int64) *store.UsageEvent {
	return &store.UsageEvent{
		TS:            bench193Now.Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339),
		UserID:        userID,
		KeyID:         keyID,
		KeyName:       fmt.Sprintf("key-%d", keyID),
		ClientIP:      "203.0.113.9",
		SessionID:     fmt.Sprintf("sess-%d", i),
		Endpoint:      "chat",
		ModelRequ:     "llama-3.1-8b",
		ModelUpstream: "llama-3.1-8b",
		Prompt:        620,
		Completion:    240,
		CostTotal:     210,
		Status:        200,
		LatencyMS:     1400,
	}
}

// bench193DB builds a migrated database with one user and `keys` live key
// rows, so the key touch is a real UPDATE that matches a row (a touch that
// matches nothing is free and would flatter the measurement).
func bench193DB(b testing.TB, keys int) (*sql.DB, int64) {
	b.Helper()
	// Migrate logs one line per migration; benchmarks must not drown in it.
	prev := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(prev)
	d, err := db.Open(b.TempDir() + "/bench193.db")
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Close() })
	hash, err := auth.HashPassword("bench193-pass")
	if err != nil {
		b.Fatal(err)
	}
	u, err := store.CreateUser(d, "bench193", "", hash, "user")
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < keys; i++ {
		if _, err := store.CreateKey(d, u.ID, fmt.Sprintf("key-%d", i), fmt.Sprintf("h%d", i), fmt.Sprintf("sk-%d", i)); err != nil {
			b.Fatal(err)
		}
	}
	return d, u.ID
}

// bench193OpenDSN opens a migrated database with an explicit DSN, so a
// benchmark can change ONE pragma (synchronous) against the shipped default
// instead of re-deriving the whole connection string.
func bench193OpenDSN(b testing.TB, dsn string) *sql.DB {
	b.Helper()
	prev := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(prev)
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		d.Close()
		b.Fatal(err)
	}
	d.SetMaxOpenConns(4)
	d.SetMaxIdleConns(4)
	b.Cleanup(func() { d.Close() })
	return d
}

// bench193Fill queues n events on a recorder whose writer is NOT running yet,
// so the drain starts from a known queue depth instead of racing submitters.
// The recorder's buffer is bench193Queue deep; n must not exceed it.
func bench193Fill(b testing.TB, r *Recorder, n int, keys int, userID int64) {
	b.Helper()
	if n > bench193Queue {
		b.Fatalf("cannot queue %d events into a %d-slot buffer", n, bench193Queue)
	}
	for i := 0; i < n; i++ {
		keyID := int64(i%keys) + 1
		r.submit(&usageItem{e: bench193Event(int64(i), keyID, userID)})
	}
	if got := len(r.events); got != n {
		b.Fatalf("queue holds %d of the %d events filled — Submit dropped on a full buffer", got, n)
	}
}

// bench193Drops reads the drop counter under the recorder's own lock (it is
// written under that mutex, not atomically).
func bench193Drops(r *Recorder) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drops
}

// medianUs returns the median of microsecond durations.
func medianUs(ts []float64) float64 {
	sort.Float64s(ts)
	return ts[len(ts)/2]
}

// Benchmark193DrainFullQueue times the drain of a full 1024-slot queue: the
// recorder's sustained drain rate, and the worst queueing delay a row can
// suffer before it lands (the last row of that queue waits the whole drain).
// `keys=1` is the shape where coalescing the key touch can save the most;
// `keys=20` is the shape where it saves nothing.
func Benchmark193DrainFullQueue(b *testing.B) {
	for _, keys := range []int{1, 20} {
		b.Run(fmt.Sprintf("keys=%d", keys), func(b *testing.B) {
			d, uid := bench193DB(b, keys)
			var drained []float64
			for i := 0; i < b.N; i++ {
				r := NewRecorder(d)
				bench193Fill(b, r, bench193Queue, keys, uid)
				target := bench193HighWater(b, d) + bench193Queue
				start := time.Now()
				r.Start()
				for bench193HighWater(b, d) < target {
					time.Sleep(200 * time.Microsecond)
				}
				drained = append(drained, float64(time.Since(start).Microseconds()))
				r.Close(10 * time.Second)
			}
			med := medianUs(drained)
			b.ReportMetric(float64(bench193Queue)*1e6/med, "events/s")
			b.ReportMetric(med/1e3, "ms/drain")
			b.ReportMetric(med/float64(bench193Queue), "us/event")
		})
	}
}

// Benchmark193SingleEventLatency measures the case the relay actually lives
// in: the queue is empty and one request arrives. This is the number batching
// must NOT make worse — a lone event must not wait for a batch to fill.
//
// The clock runs from Submit to the writer having landed the row, read off
// Close (which returns when the writer exits): polling for the row instead
// measures Go's timer granularity, which showed up here as a bimodal
// 90 µs / 1.1 ms that had nothing to do with the recorder.
func Benchmark193SingleEventLatency(b *testing.B) {
	d, uid := bench193DB(b, 20)
	var lat []float64
	for i := 0; i < b.N; i++ {
		r := NewRecorder(d)
		r.Start()
		start := time.Now()
		r.Submit(bench193Event(int64(i), 1, uid))
		r.Close(10 * time.Second)
		lat = append(lat, float64(time.Since(start).Microseconds()))
	}
	b.ReportMetric(medianUs(lat), "us/p50")
}

// bench193HighWater is the id of the newest usage row. MAX(id) over the
// rowid is O(1) for SQLite, so polling it does not dominate the latency it is
// measuring (a COUNT(*) over a growing table costs more than the insert).
func bench193HighWater(b testing.TB, d *sql.DB) int64 {
	b.Helper()
	var n int64
	if err := d.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM usage_log`).Scan(&n); err != nil {
		b.Fatal(err)
	}
	return n
}

// Benchmark193Burst pushes events as fast as four submitters can produce them
// (no pacing at all) and reports the throughput the recorder actually holds
// plus how many rows the 1024-slot buffer dropped on the way. This is the
// ticket's "when it falls behind" scenario, and the honest answer to how far
// above plausible traffic that is.
func Benchmark193Burst(b *testing.B) {
	const perSubmitter = 2000
	d, uid := bench193DB(b, 20)
	var total []float64
	var dropCount []float64
	for i := 0; i < b.N; i++ {
		r := NewRecorder(d)
		r.Start()
		start := time.Now()
		var wg sync.WaitGroup
		for s := 0; s < 4; s++ {
			wg.Add(1)
			go func(s int) {
				defer wg.Done()
				for j := 0; j < perSubmitter; j++ {
					r.Submit(bench193Event(int64(s*perSubmitter+j), int64(j%20)+1, uid))
				}
			}(s)
		}
		wg.Wait()
		r.Close(60 * time.Second)
		total = append(total, float64(time.Since(start).Microseconds()))
		dropCount = append(dropCount, float64(bench193Drops(r)))
	}
	med := medianUs(total)
	b.ReportMetric(float64(4*perSubmitter)/med*1e6, "events/s")
	b.ReportMetric(med/1e3, "ms/median")
	b.ReportMetric(medianUs(dropCount), "drops/median")
}

// Benchmark193RealisticRate paces submissions at a fixed request rate and
// reports drops and the high-water mark of the queue. A homelab relay does
// well under one request per second; a busy one does tens. If the queue never
// moves off zero here, the ticket's drop scenario is not reachable at this
// rate and the ticket is worth less than it claims.
func Benchmark193RealisticRate(b *testing.B) {
	for _, rate := range []int{50, 500, 2000} {
		b.Run(fmt.Sprintf("%d/s", rate), func(b *testing.B) {
			d, uid := bench193DB(b, 20)
			var peak []float64
			var dropN []float64
			for i := 0; i < b.N; i++ {
				r := NewRecorder(d)
				r.Start()
				var hi atomic.Int64
				done := make(chan struct{})
				go func() {
					for {
						select {
						case <-done:
							return
						default:
						}
						if n := int64(len(r.events)); n > hi.Load() {
							hi.Store(n)
						}
						time.Sleep(100 * time.Microsecond)
					}
				}()
				interval := time.Second / time.Duration(rate)
				start := time.Now()
				for j := 0; j < rate*2; j++ { // two seconds of traffic
					r.Submit(bench193Event(int64(j), int64(j%20)+1, uid))
					time.Sleep(interval)
				}
				close(done)
				r.Close(30 * time.Second)
				peak = append(peak, float64(hi.Load()))
				dropN = append(dropN, float64(bench193Drops(r)))
				if elapsed := time.Since(start); elapsed > 30*time.Second {
					b.Fatalf("run took %v", elapsed)
				}
			}
			b.ReportMetric(medianUs(peak), "queue-peak/median")
			b.ReportMetric(medianUs(dropN), "drops/median")
		})
	}
}

// Benchmark193WhereTheTimeGoes peels one request apart at the store level so
// the win can be attributed: two autocommit writes (what the recorder does
// today), the same two writes in one transaction, and N rows plus their
// coalesced touches in one transaction. The deltas say whether the bill is
// per-transaction overhead or per-row SQL work.
func Benchmark193WhereTheTimeGoes(b *testing.B) {
	const rows = 200
	d, uid := bench193DB(b, 20)
	ctx := context.Background()
	insert := `INSERT INTO usage_log(ts, user_id, api_key_id, key_name, client_ip, session_id, endpoint,
			model_id, model_requested, model_upstream, model_uid, served_owner_user_id,
			prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens, images,
			cost_in, cost_out, cost_cache, cost_write, cost_images, cost_total,
			streamed, usage_estimated, status_code, latency_ms, error,
			fed_direction, fed_peer_id, fed_user, fed_conn_id, fed_link_id, fed_credit)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	args := func(i int) []any {
		e := bench193Event(int64(i), int64(i%20)+1, uid)
		return []any{e.TS, e.UserID, e.KeyID, e.KeyName, e.ClientIP, e.SessionID, e.Endpoint,
			nil, e.ModelRequ, e.ModelUpstream, nil, nil,
			e.Prompt, e.Completion, e.Cached, e.CacheWrite, 0,
			0, 0, 0, 0, 0, e.CostTotal,
			0, 0, e.Status, e.LatencyMS, nil,
			"", nil, "", nil, nil, 0}
	}
	shapes := []struct {
		name string
		run  func(b *testing.B, base int)
	}{
		{"two-autocommit-writes", func(b *testing.B, base int) {
			for i := 0; i < rows; i++ {
				if _, err := d.ExecContext(ctx, insert, args(base+i)...); err != nil {
					b.Fatal(err)
				}
				if err := store.TouchKeyContext(ctx, d, int64(i%20)+1, bench193Now.Format(time.RFC3339)); err != nil {
					b.Fatal(err)
				}
			}
		}},
		{"insert-only-autocommit", func(b *testing.B, base int) {
			for i := 0; i < rows; i++ {
				if _, err := d.ExecContext(ctx, insert, args(base+i)...); err != nil {
					b.Fatal(err)
				}
			}
		}},
		{"touch-only-autocommit", func(b *testing.B, base int) {
			for i := 0; i < rows; i++ {
				if err := store.TouchKeyContext(ctx, d, int64(i%20)+1, bench193Now.Format(time.RFC3339)); err != nil {
					b.Fatal(err)
				}
			}
		}},
		{"one-tx-rows+1-touch", func(b *testing.B, base int) {
			tx, err := d.BeginTx(ctx, nil)
			if err != nil {
				b.Fatal(err)
			}
			for i := 0; i < rows; i++ {
				if _, err := tx.ExecContext(ctx, insert, args(base+i)...); err != nil {
					tx.Rollback()
					b.Fatal(err)
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET last_used_at=? WHERE id IN (SELECT id FROM api_keys)`,
				bench193Now.Format(time.RFC3339)); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				b.Fatal(err)
			}
		}},
	}
	for _, sh := range shapes {
		b.Run(sh.name, func(b *testing.B) {
			var ts []float64
			base := 0
			for i := 0; i < b.N; i++ {
				start := time.Now()
				sh.run(b, base)
				base += rows
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			b.ReportMetric(medianUs(ts)/float64(rows), "us/row")
			b.ReportMetric(medianUs(ts)/1e3, "ms/batch")
		})
	}
}

// Benchmark193LoneWriteShapes isolates the store-level cost of the two write
// shapes for ONE event, with a pause between iterations so each one lands on
// a quiet WAL (what an idle recorder actually sees) instead of being
// amortised over a 200-row loop: the batched transaction (BEGIN IMMEDIATE,
// insert, touch, COMMIT) against the two autocommit writes it replaced.
func Benchmark193LoneWriteShapes(b *testing.B) {
	d, uid := bench193DB(b, 20)
	ctx := context.Background()
	shapes := []struct {
		name string
		run  func(i int)
	}{
		{"one-tx", func(i int) {
			c, cancel := context.WithTimeout(ctx, insertTimeoutForBench)
			defer cancel()
			tx, err := d.BeginTx(c, nil)
			if err != nil {
				b.Fatal(err)
			}
			if err := store.InsertUsageExec(c, tx, bench193Event(int64(i), 1, uid)); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
			if err := store.TouchKeyExec(c, tx, 1, bench193Now.Format(time.RFC3339)); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				b.Fatal(err)
			}
		}},
		{"two-autocommit", func(i int) {
			c, cancel := context.WithTimeout(ctx, insertTimeoutForBench)
			defer cancel()
			if err := store.InsertUsageContext(c, d, bench193Event(int64(i), 1, uid)); err != nil {
				b.Fatal(err)
			}
			if err := store.TouchKeyContext(c, d, 1, bench193Now.Format(time.RFC3339)); err != nil {
				b.Fatal(err)
			}
		}},
	}
	for _, sh := range shapes {
		b.Run(sh.name, func(b *testing.B) {
			var ts []float64
			for i := 0; i < b.N; i++ {
				time.Sleep(time.Millisecond)
				start := time.Now()
				sh.run(i)
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			b.ReportMetric(medianUs(ts), "us/p50")
		})
	}
}

// insertTimeoutForBench mirrors the recorder's per-write deadline without
// reaching into the package's tunable (this file compiles against the
// pre-#193 writer too, for the before/after measurement).
const insertTimeoutForBench = 10 * time.Second

// Benchmark193FsyncCost answers the ticket's framing directly. It says "two
// WAL commits (two fsyncs) per request"; that was true before #184 put
// synchronous=NORMAL on the DSN, and is not true now: WAL+NORMAL fsyncs only
// at a checkpoint, so the two commits per request cost no fsync at all. The
// same two-write pattern measured under FULL (SQLite's default, what the
// ticket's "fsync" language describes), NORMAL (what ships) and OFF says how
// much of the per-request cost is durability and how much is pure
// per-transaction overhead — which is the part batching actually removes.
func Benchmark193FsyncCost(b *testing.B) {
	const rows = 200
	for _, sync := range []string{"FULL", "NORMAL", "OFF"} {
		b.Run(sync, func(b *testing.B) {
			dsn := fmt.Sprintf("%s/b.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(%s)&_txlock=immediate",
				b.TempDir(), sync)
			d := bench193OpenDSN(b, dsn)
			hash, err := auth.HashPassword("bench193-pass")
			if err != nil {
				b.Fatal(err)
			}
			u, err := store.CreateUser(d, "bench193", "", hash, "user")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := store.CreateKey(d, u.ID, "k1", "h1", "sk-1"); err != nil {
				b.Fatal(err)
			}
			ctx := context.Background()
			var ts []float64
			for i := 0; i < b.N; i++ {
				start := time.Now()
				for j := 0; j < rows; j++ {
					if err := store.InsertUsageContext(ctx, d, bench193Event(int64(j), 1, u.ID)); err != nil {
						b.Fatal(err)
					}
					if err := store.TouchKeyContext(ctx, d, 1, bench193Now.Format(time.RFC3339)); err != nil {
						b.Fatal(err)
					}
				}
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			b.ReportMetric(medianUs(ts)/float64(rows), "us/row")
			b.ReportMetric(medianUs(ts)/1e3, "ms/200req")
		})
	}
}
