// The p95 exactness differential (ticket #192). The drawer advertises an exact
// nearest-rank p95, and the ticket offered to trade it for a cheaper
// approximation. This file is the proof behind keeping it exact: the shipped
// SQL window pass is compared, bucket for bucket, against a brute-force Go
// reference over a fixture built from the awkward cases — a bucket with one
// row, a bucket of identical latencies, a bucket whose p95 rank lands in the
// middle of a tie group, an empty bucket, a bucket straddling the window edge,
// a row sitting exactly on the lower bound, a negative latency and a junk
// timestamp. It then runs the ticket's own proposed shape (the per-bucket
// LIMIT/OFFSET walk) both ways and reports where it diverges.
package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

const (
	fedPerf192Since = "2026-11-28T10:00:00Z"
	fedPerf192Until = "2026-11-30T00:30:00Z" // mid-bucket: the last bucket straddles it
)

// fedPerf192Row is one fixture row. dir "" is a plain row (the overlay's
// input); "served" is a fed row that must stay out of it.
type fedPerf192Row struct {
	ts   string
	lat  int64
	dir  string
	peer bool
}

func TestFedPerfLocalP95ExactDifferential(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf192-exact.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	hash, _ := auth.HashPassword("pass1234")
	owner, err := store.CreateUser(d, "owner", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	rows := []fedPerf192Row{
		// 10:00 — two rows, one sitting EXACTLY on the lower bound. Widening
		// the inclusive `>=` to `>` changes this bucket's answer, not just its
		// row count. The sum is odd so the round-to-nearest average is
		// observable: (4343+1)/2 = 2172, truncating would say 2171.
		{ts: "2026-11-28T10:00:00Z", lat: 4243},
		{ts: "2026-11-28T10:17:33Z", lat: 100},
		// 15:00 — a single-row bucket: n=1 makes the rank the only row, and a
		// shape that quietly drops n=1 buckets shows up here.
		{ts: "2026-11-28T15:00:00Z", lat: 777},
		// 11:00 — ten identical latencies: every rank in the bucket is a tie.
		{ts: "2026-11-28T11:00:00Z", lat: 500},
		{ts: "2026-11-28T11:00:01Z", lat: 500},
		{ts: "2026-11-28T11:00:02Z", lat: 500},
		{ts: "2026-11-28T11:00:03Z", lat: 500},
		{ts: "2026-11-28T11:00:04Z", lat: 500},
		{ts: "2026-11-28T11:00:05Z", lat: 500},
		{ts: "2026-11-28T11:00:06Z", lat: 500},
		{ts: "2026-11-28T11:00:07Z", lat: 500},
		{ts: "2026-11-28T11:00:08Z", lat: 500},
		{ts: "2026-11-28T11:00:09Z", lat: 500},
		// 12:00 — n=20, rank 19, and the tie group starts at rank 18: the p95
		// index lands in the MIDDLE of a run of equal values. Plus a fed row
		// that must not enter the local overlay at all.
		{ts: "2026-11-28T12:00:00Z", lat: 50},
		{ts: "2026-11-28T12:00:01Z", lat: 50},
		{ts: "2026-11-28T12:00:02Z", lat: 50},
		{ts: "2026-11-28T12:30:00Z", lat: 999_999, dir: "served", peer: true},
		// 13:00 — empty: a gap in the axis, never a zero.
		// 14:00 — a negative latency (clamps to 0) and a junk ts (dropped).
		{ts: "2026-11-28T14:00:00Z", lat: 200},
		{ts: "2026-11-28T14:00:01Z", lat: 300},
		{ts: "2026-11-28T14:00:02Z", lat: 400},
		{ts: "2026-11-28T14:00:03Z", lat: -50},
		{ts: "not-a-timestamp", lat: 88_888},
		// Nov 30 00:00 — straddles `until` (00:30). The three slow rows land
		// AFTER the window and must not reach this bucket's p95.
		{ts: "2026-11-30T00:00:00Z", lat: 10},
		{ts: "2026-11-30T00:01:00Z", lat: 10},
		{ts: "2026-11-30T00:02:00Z", lat: 10},
		{ts: "2026-11-30T00:03:00Z", lat: 10},
		{ts: "2026-11-30T00:04:00Z", lat: 10},
		{ts: "2026-11-30T00:05:00Z", lat: 10},
		{ts: "2026-11-30T00:06:00Z", lat: 10},
		{ts: "2026-11-30T00:07:00Z", lat: 10},
		{ts: "2026-11-30T00:08:00Z", lat: 10},
		{ts: "2026-11-30T00:09:00Z", lat: 10},
		{ts: "2026-11-30T00:10:00Z", lat: 10},
		{ts: "2026-11-30T00:11:00Z", lat: 10},
		{ts: "2026-11-30T00:12:00Z", lat: 10},
		{ts: "2026-11-30T00:13:00Z", lat: 10},
		{ts: "2026-11-30T00:14:00Z", lat: 10},
		{ts: "2026-11-30T00:15:00Z", lat: 10},
		{ts: "2026-11-30T00:16:00Z", lat: 10},
		{ts: "2026-11-30T00:17:00Z", lat: 10},
		{ts: "2026-11-30T00:18:00Z", lat: 10},
		{ts: "2026-11-30T00:45:00Z", lat: 99_999}, // after until
		{ts: "2026-11-30T00:46:00Z", lat: 99_999}, // after until
		{ts: "2026-11-30T00:47:00Z", lat: 99_999}, // after until
	}
	// 12:00 also carries latencies 1..17.
	for i := 1; i <= 17; i++ {
		rows = append(rows, fedPerf192Row{ts: fmt.Sprintf("2026-11-28T12:%02d:00Z", i), lat: int64(i)})
	}
	for _, r := range rows {
		ev := &store.UsageEvent{TS: r.ts, Endpoint: "chat", LatencyMS: r.lat, Status: 200}
		if r.dir != "" {
			ev.FedDirection = r.dir
			if r.peer {
				p := peer.ID
				ev.FedPeerID = &p
			}
		}
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}

	data, err := store.FedPerf(context.Background(), d, fedPerf192Since, fedPerf192Until, 60)
	if err != nil {
		t.Fatal(err)
	}
	ref := fedPerf192BruteForce(t, d, fedPerf192Since, fedPerf192Until, 3600)

	if len(data.Buckets) == 0 {
		t.Fatal("no buckets minted")
	}
	if first, last := data.Buckets[0], data.Buckets[len(data.Buckets)-1]; first != "2026-11-28T10:00" || last != "2026-11-30T00:00" {
		t.Fatalf("axis = %s…%s, want 2026-11-28T10:00…2026-11-30T00:00", first, last)
	}
	if len(data.Buckets) != 39 {
		t.Errorf("axis length = %d, want 39 hourly buckets", len(data.Buckets))
	}

	divergences := 0
	for i, label := range data.Buckets {
		start, perr := time.Parse(store.FedPerfBucketLayout, label)
		if perr != nil {
			t.Fatalf("bucket %q does not parse: %v", label, perr)
		}
		want := ref[start.Unix()]
		got := data.LocalLatency[i]
		switch {
		case want == nil && got != nil:
			divergences++
			t.Errorf("bucket %s: store = %+v, reference = nil (empty bucket must be a gap)", label, *got)
		case want != nil && got == nil:
			divergences++
			t.Errorf("bucket %s: store = nil, reference = %+v (bucket dropped)", label, *want)
		case want != nil && got != nil && *want != *got:
			divergences++
			t.Errorf("bucket %s: store = %+v, reference = %+v", label, *got, *want)
		}
	}
	if divergences == 0 {
		t.Logf("differential clean over %d buckets: min, avg, exact nearest-rank p95, max and n all match the brute-force reference", len(data.Buckets))
	} else {
		t.Errorf("%d bucket(s) diverge from the reference", divergences)
	}

	// Spot-check the awkward buckets by name, so a fixture that quietly stops
	// exercising them cannot pass the loop above by holding nothing.
	byLabel := map[string]*store.FedPerfLatency{}
	for i, label := range data.Buckets {
		byLabel[label] = data.LocalLatency[i]
	}
	checks := []struct {
		label    string
		n, min   int64
		avg, max int64
		p95      int64
		why      string
	}{
		{"2026-11-28T10:00", 2, 100, 2172, 4243, 4243, "row exactly on `since`, odd sum"},
		{"2026-11-28T11:00", 10, 500, 500, 500, 500, "every value identical"},
		{"2026-11-28T12:00", 20, 1, 15, 50, 50, "rank 19 lands mid-tie-group"},
		{"2026-11-28T14:00", 4, 0, 225, 400, 400, "negative clamped, junk ts dropped"},
		{"2026-11-28T15:00", 1, 777, 777, 777, 777, "single-row bucket"},
		{"2026-11-30T00:00", 19, 10, 10, 10, 10, "bucket straddles `until`"},
	}
	for _, c := range checks {
		got := byLabel[c.label]
		if got == nil {
			t.Errorf("%s (%s): store = nil, want {n %d min %d avg %d p95 %d max %d}", c.label, c.why, c.n, c.min, c.avg, c.p95, c.max)
			continue
		}
		if got.N != c.n || got.Min != c.min || got.Avg != c.avg || got.P95 != c.p95 || got.Max != c.max {
			t.Errorf("%s (%s): store = {n %d min %d avg %d p95 %d max %d}, want {n %d min %d avg %d p95 %d max %d}",
				c.label, c.why, got.N, got.Min, got.Avg, got.P95, got.Max, c.n, c.min, c.avg, c.p95, c.max)
		}
	}
	if byLabel["2026-11-28T13:00"] != nil {
		t.Errorf("empty bucket 13:00 = %+v, want nil", byLabel["2026-11-28T13:00"])
	}

	fedPerf192WalkDifferential(t, d, data)
}

// fedPerf192WalkDifferential runs the ticket's per-bucket LIMIT/OFFSET p95
// walk twice: bounded by the bucket alone (as the ticket words it) and bounded
// by the bucket AND the window. Only the second agrees with the store — the
// first pulls the three post-`until` rows into the straddling bucket and
// reports 99999 where the truth is 10.
func fedPerf192WalkDifferential(t *testing.T, d *sql.DB, data *store.FedPerfData) {
	t.Helper()
	const bucketDur = time.Hour
	until, err := time.Parse(time.RFC3339, fedPerf192Until)
	if err != nil {
		t.Fatal(err)
	}
	var naiveBad, boundedBad int
	for i, label := range data.Buckets {
		start, perr := time.Parse(store.FedPerfBucketLayout, label)
		if perr != nil {
			t.Fatal(perr)
		}
		want := data.LocalLatency[i]
		if want == nil {
			continue
		}
		end := start.Add(bucketDur)
		cases := []struct {
			name string
			hi   time.Time
			bad  *int
		}{
			{"naive (bucket bounds only)", end, &naiveBad},
			{"window-bounded", fedPerf192Min(end, until), &boundedBad},
		}
		for _, tc := range cases {
			var n int64
			if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_direction = ''
				AND ts >= ? AND ts < ?`, start.Format(time.RFC3339), tc.hi.Format(time.RFC3339)).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				t.Fatalf("%s: bucket %s has no rows but the store produced one", tc.name, label)
			}
			k := (95*n + 99) / 100
			if k < 1 {
				k = 1
			}
			var p95 int64
			err := d.QueryRow(`SELECT CASE WHEN latency_ms < 0 THEN 0 ELSE latency_ms END
				FROM usage_log WHERE fed_direction = '' AND ts >= ? AND ts < ?
				ORDER BY 1 LIMIT 1 OFFSET ?`,
				start.Format(time.RFC3339), tc.hi.Format(time.RFC3339), k-1).Scan(&p95)
			if err != nil {
				t.Fatal(err)
			}
			if p95 != want.P95 {
				*tc.bad++
				t.Logf("walk[%s] bucket %s: p95 = %d, store = %d", tc.name, label, p95, want.P95)
			}
		}
	}
	if boundedBad != 0 {
		t.Errorf("the window-bounded walk disagrees with the store in %d bucket(s); the exactness claim is at stake", boundedBad)
	}
	if naiveBad == 0 {
		t.Error("the naive walk was expected to diverge at the window edge and did not — the fixture no longer exercises the edge")
	}
}

// fedPerf192BruteForce recomputes every bucket's stats straight from the rows
// with no SQL aggregation at all: read the plain rows in [since, until), drop
// the ones whose ts will not parse, clamp negatives, sort, take the
// nearest-rank index.
func fedPerf192BruteForce(t *testing.T, d *sql.DB, since, until string, bucketSecs int64) map[int64]*store.FedPerfLatency {
	t.Helper()
	rows, err := d.Query(`SELECT ts, latency_ms FROM usage_log WHERE fed_direction = '' AND ts >= ? AND ts < ?`,
		since, until)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	buckets := map[int64][]int64{}
	for rows.Next() {
		var ts string
		var lat int64
		if err := rows.Scan(&ts, &lat); err != nil {
			t.Fatal(err)
		}
		tt, perr := time.Parse(time.RFC3339, ts)
		if perr != nil {
			continue // the same drop the SQL path does with unixepoch IS NOT NULL
		}
		if lat < 0 {
			lat = 0
		}
		b := tt.Unix() / bucketSecs * bucketSecs
		buckets[b] = append(buckets[b], lat)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := map[int64]*store.FedPerfLatency{}
	for b, vals := range buckets {
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		var sum int64
		for _, v := range vals {
			sum += v
		}
		n := int64(len(vals))
		k := (95*n + 99) / 100
		if k < 1 {
			k = 1
		}
		out[b] = &store.FedPerfLatency{
			Min: vals[0],
			Avg: (sum + n/2) / n,
			P95: vals[k-1],
			Max: vals[len(vals)-1],
			N:   n,
		}
	}
	return out
}

func fedPerf192Min(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
