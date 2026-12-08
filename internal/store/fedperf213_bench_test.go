// Ticket #213 measurement harness: what a REFUSED fed-perf request costs.
//
// #192 put a COUNT(*) in front of both passes and measured it at ~0.5 % of the
// reconstruction it fronts. That ratio only holds while the window is served:
// when the count exceeds the cap, the guard's scan is the ENTIRE cost of the
// request, and an uncapped COUNT(*) walks every index entry in the window to
// produce a number nobody asked for before the 400. The shipped guard counts a
// subquery capped one row past the bound, so the refused request costs Θ(cap)
// instead of Θ(window). This harness measures both on one fixture: the old
// statement, the shipped refusal through FedPerf itself (so the two cannot
// drift), and the bounded shape at a tighter bound to show the scaling.
//
//	go test ./internal/store/ -run '^$' -bench 'BenchmarkFedPerf213' -benchtime 30x
//
// Headline on a 300 k-row ledger with an all-time window (this box):
//
//	pre-#213 unbounded COUNT(*)      5.17 ms  (Θ(window) = 300 k index entries)
//	shipped refusal, cap 50 k        1.42 ms  (Θ(cap) = 50 k)
//	shipped shape, cap 1 k           0.065 ms (Θ(cap) = 1 k)
//
// The bound changes the cost only: TestFedPerfWindowGuardVerdictUnchanged pins
// that no window's verdict moves.
package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/db"
)

// fedPerf213Open returns a migrated database with `rows` usage_log rows spread
// over 120 days ending at a fixed clock, and the all-time window the drawer
// asks for when retention has never been lowered.
func fedPerf213Open(b *testing.B, rows int) (*sql.DB, string) {
	b.Helper()
	d, err := db.Open(b.TempDir() + "/fedperf213.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Close() })
	if err := db.Migrate(d); err != nil {
		b.Fatal(err)
	}
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	span := int64(time.Duration(120*24) * time.Hour / time.Second)
	const txBatch = 20_000
	for off := 0; off < rows; off += txBatch {
		end := off + txBatch
		if end > rows {
			end = rows
		}
		tx, err := d.Begin()
		if err != nil {
			b.Fatal(err)
		}
		for i := off; i < end; i++ {
			ts := start.Add(time.Duration(int64(i)*span/int64(rows)) * time.Second)
			if _, err := tx.Exec(`INSERT INTO usage_log(ts, endpoint, latency_ms, status_code)
				VALUES(?,?,?,?)`, ts.Format(time.RFC3339), "chat", i%5000, 200); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
	return d, "0000-01-01T00:00:00Z"
}

// BenchmarkFedPerf213RefusedRequest times the refused drawer load: the guard's
// count is all the request does before it answers 400, so the delta between
// the shapes is the delta the operator feels on a ledger past the cap.
func BenchmarkFedPerf213RefusedRequest(b *testing.B) {
	const rows = 300_000
	const capRows = 50_000
	d, since := fedPerf213Open(b, rows)

	b.Run("pre213-unbounded-count", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			var n int64
			if err := d.QueryRowContext(context.Background(),
				`SELECT COUNT(*) FROM usage_log WHERE ts >= ?`, since).Scan(&n); err != nil {
				b.Fatal(err)
			}
			if n <= capRows {
				b.Fatalf("fixture is not past the cap: %d rows", n)
			}
		}
	})

	b.Run("shipped-refusal-cap50k", func(b *testing.B) {
		old := fedPerfMaxWindowRows
		fedPerfMaxWindowRows = capRows
		defer func() { fedPerfMaxWindowRows = old }()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := FedPerf(context.Background(), d, since, "", 1440); err != ErrFedPerfWindow {
				b.Fatalf("the window must be refused, got %v", err)
			}
		}
	})

	b.Run("shipped-shape-cap1k", func(b *testing.B) {
		q, args := fedPerfWindowGuardSQL(since, "", 1_000)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			var n int64
			if err := d.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
				b.Fatal(err)
			}
			if n != 1_001 {
				b.Fatalf("the bounded count must stop at the cap+1, got %d", n)
			}
		}
	})
}
