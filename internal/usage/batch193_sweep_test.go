// Ticket #193 batch-size sweep. The ticket suggests "a batch of 50" as an
// example; this picks the real cap from the curve instead. Two things are
// measured for each candidate N: how fast a full 1024-event queue drains, and
// how long one batch holds SQLite's write lock — because the second is the
// bill the rest of the box pays for the first (every other writer on the file
// waits it out under busy_timeout).
//
//	go test ./internal/usage/ -run '^$' -bench 'Benchmark193BatchSweep' -benchtime 9x
package usage

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// bench193SweepSizes brackets the plausible plateau: N=1 is the old
// one-transaction-per-event granularity (now with tx overhead), and N=256 is a
// quarter of the whole buffer in one commit.
var bench193SweepSizes = []int{1, 2, 4, 8, 16, 32, 64, 128, 256}

// Benchmark193BatchSweep drains a full queue at each candidate batch size.
// The queue is filled before the writer starts, so every size drains exactly
// the same 1024 events and the only variable is the commit granularity.
func Benchmark193BatchSweep(b *testing.B) {
	for _, keys := range []int{1, 20} {
		for _, n := range bench193SweepSizes {
			b.Run(fmt.Sprintf("keys=%d/N=%d", keys, n), func(b *testing.B) {
				old := drainBatch
				drainBatch = n
				defer func() { drainBatch = old }()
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
				b.ReportMetric(med/float64(bench193Queue), "us/event")
			})
		}
	}
}

// Benchmark193LockHold times one batch transaction on its own — BEGIN
// IMMEDIATE through COMMIT — which is how long SQLite's write lock is held
// from everyone else's point of view. This is the cost side of the sweep: a
// bigger batch drains faster but blocks the fed meter, the retention purge
// and any other writer for longer.
func Benchmark193LockHold(b *testing.B) {
	d, uid := bench193DB(b, 20)
	ctx := context.Background()
	for _, n := range bench193SweepSizes {
		b.Run(fmt.Sprintf("rows=%d", n), func(b *testing.B) {
			var ts []float64
			base := 0
			for i := 0; i < b.N; i++ {
				start := time.Now()
				tx, err := d.BeginTx(ctx, nil)
				if err != nil {
					b.Fatal(err)
				}
				for j := 0; j < n; j++ {
					if err := store.InsertUsageExec(ctx, tx, bench193Event(int64(base+j), int64(j%20)+1, uid)); err != nil {
						tx.Rollback()
						b.Fatal(err)
					}
				}
				if err := store.TouchKeyExec(ctx, tx, 1, bench193Now.Format(time.RFC3339)); err != nil {
					tx.Rollback()
					b.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					b.Fatal(err)
				}
				base += n
				ts = append(ts, float64(time.Since(start).Microseconds()))
			}
			sort.Float64s(ts)
			b.ReportMetric(ts[len(ts)/2]/1e3, "ms/lock-hold")
			b.ReportMetric(ts[len(ts)/2]/float64(n), "us/row")
		})
	}
}

// Benchmark193LoneEventAtEachSize is the guard on the other side: a batch cap
// must never make an idle recorder wait to fill a batch. The queue is empty,
// one event arrives, and the clock stops when the row is visible.
func Benchmark193LoneEventAtEachSize(b *testing.B) {
	for _, n := range bench193SweepSizes {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			old := drainBatch
			drainBatch = n
			defer func() { drainBatch = old }()
			d, uid := bench193DB(b, 20)
			r := NewRecorder(d)
			r.Start()
			b.Cleanup(func() { r.Close(10 * time.Second) })
			var lat []float64
			for i := 0; i < b.N; i++ {
				before := bench193HighWater(b, d)
				start := time.Now()
				r.Submit(bench193Event(int64(i), 1, uid))
				for bench193HighWater(b, d) <= before {
					time.Sleep(50 * time.Microsecond)
				}
				lat = append(lat, float64(time.Since(start).Microseconds()))
			}
			b.ReportMetric(medianUs(lat), "us/p50")
		})
	}
}
