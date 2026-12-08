// Federation performance reconstruction (ticket #45): how close real fed
// traffic runs to the configured routing ceilings — MaxInflight concurrent
// requests per channel and the tier-3b sustained rate per peer — plus the
// latency and bandwidth the tunnels cost. Everything here is derived from
// existing usage_log rows, so it works retroactively with no new recording:
//
//   - busy window per request: [ts − latency_ms, ts], the same reconstruction
//     BusyByModel (usage.go) uses; the overlap COUNT per bucket is the
//     number of requests concurrently in flight on that peer's channel;
//   - request rate: rows completed per bucket;
//   - latency distribution: latency_ms per bucket (fed-served vs local);
//   - bandwidth estimate: total tokens × 4 B × 4/3 (≈33 % base64 tunnel
//     overhead), the same total-token definition the red limit's tokens unit
//     uses (prompt already contains the cached/cache-write buckets).
//
// Row selection: fed_direction = 'served' AND fed_peer_id > 0 — exactly ONE
// row per request hosted by that peer. The hub's double entry
// writes a 'consumed' row and a mirrored 'served' row for every peer-hosted
// request (proxy.fedMirrorRow, fed.transitMeter) carrying the SAME ts,
// latency_ms and fed_peer_id, so summing both directions would double-count
// every request. The served mirror names the hosting peer (the uniform
// convention), i.e. the channel whose MaxInflight semaphore gated the
// request. Requests a peer sent that the hub's OWN hardware served leave
// fed_peer_id NULL and belong to no peer channel — they stay out by design
// (the ledger attributes them at owner level, which cannot be split per peer
// when one owner runs several peers).
//
// p95 is nearest-rank: sort ascending, take index ceil(0.95·n) − 1. For the
// fed peers it is computed Go-side — those rows are already in memory for
// the overlap sweep, so a per-bucket sort beats any SQL approximation. The
// local overlay never enters Go row-by-row (scan2 #68): its per-bucket
// distribution is fully SQL-computed, exact p95 included, via a
// ROW_NUMBER window pass.
//
// That pass is Θ(rows in the window) and it is the heaviest read in the
// backend. #192 measured the ways out and kept the shape: collapsing the two
// window sorts into one changes nothing (~1 %), the per-bucket LIMIT/OFFSET
// walk is a wash (slower at 1 d, ~14 % faster all-time), and a Go histogram
// fold buys ~1.4x only by streaming up to one row per usage row back into Go
// — the materialization this paragraph exists to forbid. What bounds the work
// is fedPerfMaxWindowRows; what speeds it up is the covering index migration
// 0048 added, which takes the 30-day pass from ~119 ms to ~70 ms by making the
// rowid fetch disappear (EXPLAIN: SEARCH usage_log USING COVERING INDEX
// idx_usage_local_ts_lat). Numbers: fedperf192_bench_test.go for the shapes,
// fedperf207_bench_test.go for the index and what it costs the write path.
//
// The index is partial on `fed_direction = ”`, so this query has to keep writing
// that term: a partial index is only eligible when the planner can prove the query
// implies the predicate, and losing it would put the overlay back on idx_usage_ts
// and the rowid fetch back on every plain row.
//
// Window bounds follow the fed stats convention (fedstats.go): `since` is
// the inclusive UTC RFC3339 lower bound, `until` the optional exclusive
// upper bound ("" = open-ended). The bucket width is the caller's choice
// (the API downsamples adaptively: minute ≤ 24 h, hour ≤ 31 d, day beyond);
// the bucket axis spans exactly the buckets that carry data, so an idle
// window costs nothing on the wire.
package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"
)

// fedPerfMaxBuckets bounds the reconstructed axis (a memory guard against a
// pathological all-time window with rows spread over years; normal retention
// keeps this far below the cap).
const fedPerfMaxBuckets = 200_000

// fedPerfMaxRows bounds the Go-side materialization of the fed leg
// (scan2 #67): the axis guard bounds BUCKETS, not rows — all=1 with day
// buckets stays under fedPerfMaxBuckets while the row set itself is
// unbounded, so a huge ledger used to materialize hundreds of MB before
// any guard applied. The per-peer concurrency sweep genuinely needs the
// per-row busy windows (no SQL formulation for peak simultaneous overlap),
// so the fed leg keeps streaming and this guard aborts with the same
// honest "window too large" error before memory runs away. Budget honesty
// (ocr round): peak heap at the cap is roughly 3× the row count — acc.rows
// (~64 B/row), fedPerfConcurrency's event slice (2 events/row), and the
// per-bucket latency values all coexist — so the cap sits at 200k rows
// (~150 MB worst case, still far above any real per-window fed volume)
// rather than 1 M (~750 MB). The local overlay needs no such guard: it is
// fully SQL-aggregated (see FedPerf). A var so tests can shrink the bound.
var fedPerfMaxRows = 200_000

// fedPerfMaxWindowRows bounds the rows a window may hand to either pass
// (#192). The fed leg has had a row guard since scan2 #67 because it
// materializes; the local overlay materializes nothing — it aggregates in SQL
// — so it carried no bound at all, and its cost turned out to be Θ(rows in the
// window), not the "double sort" the ticket blamed: measured on a 135 k-row
// ledger, collapsing the two window sorts into one changes the runtime by
// ~1 %, and the ticket's own per-bucket LIMIT/OFFSET walk is a wash (slower at
// 1 d, ~14 % faster all-time). See fedperf192_bench_test.go for the harness.
// What does bound it is the window itself, and with retention defaulting to
// forever an all-time window grows without limit, so the endpoint needs a
// ceiling on the work one drawer load may ask for. The count in front of the
// passes touches no column outside idx_usage_ts, so it is index-only —
// measured at ~0.5 % of the reconstruction it fronts (2.5 ms against 490 ms).
// 1 M rows is the same order of work the existing 200 k-row fed guard already
// admits (a hub whose fed share is ~20 % hits that guard at ~1 M total rows),
// and above it the honest answer is the same ErrFedPerfWindow the row guard
// raises: a 400 telling the operator to narrow the range, not a multi-second
// query nobody chose to wait for. A var so tests can shrink the bound.
var fedPerfMaxWindowRows = 1_000_000

// fedPerfWindowGuardSQL builds #192's window-row guard statement: how many
// rows the window covers, counted through a subquery bounded to maxRows+1.
//
// That bound is the guard's own cost (#213). A bare COUNT(*) has to visit
// every index entry in the window even after the answer is known to exceed the
// cap, so a ledger past the cap paid a full covering-index walk of everything
// it retains on every drawer load and *then* got the 400 — the guard's scan
// was the entire cost of the refused request, and the "~0.5 % of the
// reconstruction it fronts" figure only holds near the cap. Counting a capped
// subquery keeps the same index-only walk and lets SQLite stop the coroutine
// at the cap: on a 300 k-row ledger with an all-time window the refused load
// went from 5.17 ms to 1.42 ms at a 50 k cap and 0.065 ms at a 1 k cap — the
// refused cost now tracks the cap instead of the window
// (fedperf213_bench_test.go). The plan is unchanged in kind (still
// idx_usage_ts, never 0048's partial overlay, which excludes rows the guard
// must count — pinned by TestMigrate0048WindowGuardStaysOnUsageTs).
//
// The answer is exact up to maxRows+1 and never larger, which is all the guard
// asks of it: it only ever compares the count against maxRows, so no window's
// verdict changes.
func fedPerfWindowGuardSQL(since, until string, maxRows int) (string, []any) {
	where := `ts >= ?`
	args := []any{since}
	uClause, uArgs := untilBound("ts", until)
	where += uClause
	args = append(args, uArgs...)
	// One row past the cap: "more than maxRows" has to stay a difference the
	// guard can see, and a window sitting exactly on the cap must still pass.
	args = append(args, maxRows+1)
	return `SELECT COUNT(*) FROM (SELECT 1 FROM usage_log WHERE ` + where + ` LIMIT ?)`, args
}

// ErrFedPerfWindow is the honest "window too large" refusal (ocr round):
// a client-caused condition (window too wide for the ledger behind it), so
// the API layer maps it to a 4xx with an actionable message instead of an
// opaque logged-500. Returned by the row guard, the bucket-axis guard and the
// window-row guard (#192).
var ErrFedPerfWindow = errors.New("fed perf window too large to reconstruct")

// FedPerfBucketLayout is the format FedPerf mints its bucket-axis labels
// with ("YYYY-MM-DDTHH:MM", UTC-aligned). Exported (#68) because the API
// layer parses the first label back out of the axis to anchor its
// live-telemetry folds: two private copies of this string in two packages
// could drift silently, and a drift drops both folds without a trace.
// Mint and parse through this one constant.
const FedPerfBucketLayout = "2006-01-02T15:04"

// FedPerfLatency is one bucket's latency distribution over the rows that
// completed in it. P95 is nearest-rank (see package comment).
type FedPerfLatency struct {
	Min int64 `json:"min"`
	Avg int64 `json:"avg"`
	P95 int64 `json:"p95"`
	Max int64 `json:"max"`
	N   int64 `json:"n"`
}

// FedPerfPeer is one peer's performance series set. Every slice is aligned
// with FedPerfData.Buckets (same length, same order); Latency entries are
// nil for buckets with no completed request.
type FedPerfPeer struct {
	PeerID   int64  `json:"peer_id"`
	Peer     string `json:"peer"`
	Requests int64  `json:"requests"`
	// Peak is the highest simultaneous in-flight count seen in any bucket —
	// the number to read against the per-channel MaxInflight ceiling.
	Peak        int64             `json:"peak_concurrency"`
	Concurrency []int64           `json:"concurrency"`
	ReqPerMin   []float64         `json:"req_per_min"`
	Bandwidth   []int64           `json:"bandwidth_bytes"`
	Latency     []*FedPerfLatency `json:"latency"`
	// LinkLatency is the pong round-trip distribution per bucket — true
	// link latency on the peer's live tunnel channel, measured from the WS
	// keepalive (ticket #54). Unlike Latency (reconstructed from usage
	// rows) it comes from the hub's in-memory ring, which the API layer
	// folds in after this call; the field is declared here so the JSON
	// shape stays one aligned series per peer. Empty buckets are nil —
	// a gap, never a zero.
	LinkLatency []*FedPerfLatency `json:"link_latency"`
	// LinkLive reports whether the peer's tunnel channel is online RIGHT NOW
	// (#61) — a live reading of the hub's channel registry, no new recording.
	// The page captions "history begins after the last restart" when the
	// tunnel is live but the ring holds no samples yet, so a fresh restart is
	// distinguishable from a broken measurement. Set API-side, like LinkLatency.
	LinkLive bool `json:"link_live"`
}

// FedPerfData is the reconstructed window: the bucket axis (UTC labels
// "YYYY-MM-DDTHH:MM", bucket-aligned), one entry per peer that carried
// traffic, and the local-traffic latency overlay (fed_direction = ”).
type FedPerfData struct {
	Buckets      []string          `json:"buckets"`
	Peers        []FedPerfPeer     `json:"peers"`
	LocalLatency []*FedPerfLatency `json:"local_latency"`
}

// fedPerfRow is one reconstructed request: its busy window and payload.
type fedPerfRow struct {
	start, end time.Time
	latency    int64
	tokens     int64
}

// fedPerfPeerAcc accumulates one peer's rows before the series are built.
type fedPerfPeerAcc struct {
	name string
	rows []fedPerfRow
}

// fedPerfLocalWhereBase is the local overlay's row filter, kept as a constant so
// the plan pin (fedperf207_internal_test.go) can EXPLAIN the statement FedPerf
// actually runs instead of a copy that could drift.
//
// Both terms are load-bearing, for different reasons. `fed_direction = ”` is what
// makes migration 0048's partial index eligible at all: a partial index is only
// usable when the planner can prove the query implies its predicate.
// `unixepoch(ts) IS NOT NULL` is #192's junk-ts guard: a ts SQLite cannot date has
// no bucket, and dropping the term folds those rows into the axis instead of
// dropping them.
const fedPerfLocalWhereBase = `fed_direction = '' AND ts >= ? AND unixepoch(ts) IS NOT NULL`

// fedPerfLocalSQL builds the local overlay statement for one window. Extracted
// from FedPerf verbatim so the plan pin and the query cannot drift apart.
func fedPerfLocalSQL(bucketSecs int64, since, until string) (string, []any) {
	where := fedPerfLocalWhereBase
	args := []any{bucketSecs, since}
	uClause, uArgs := untilBound("ts", until)
	where += uClause
	args = append(args, uArgs...)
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

// FedPerf reconstructs the per-peer performance series over [since, until).
// bucketMinutes is the bucket width in minutes (≥1). An empty window yields
// empty slices, not nil — the UI renders that as "no fed traffic".
//
// ctx bounds both passes (#187): the fed pass is a range scan and the local
// overlay is a window-function pass over every plain row in the window —
// the heaviest read on this page. A viewer who navigates away must release
// the pooled connection instead of finishing a reconstruction nobody
// reads, and the handler's window-too-large guards keep their meaning: a
// cancelled ctx surfaces as `context.Canceled`, never as ErrFedPerfWindow.
// Three guards bound the work before it starts: the window-row guard (#192,
// every row in the window), the fed row guard (scan2 #67) and the bucket-axis
// guard.
func FedPerf(ctx context.Context, db *sql.DB, since, until string, bucketMinutes int) (*FedPerfData, error) {
	if bucketMinutes < 1 {
		bucketMinutes = 1
	}
	// since comes from fedWindow and always parses; a foreign caller's junk
	// is an error, not a silent full scan.
	sinceT, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return nil, err
	}
	sinceT = sinceT.UTC()
	bucketDur := time.Duration(bucketMinutes) * time.Minute
	bucketSecs := int64(bucketDur / time.Second)
	idx := func(t time.Time) int64 { return t.Truncate(bucketDur).Unix() / bucketSecs }
	label := func(i int64) string {
		return time.Unix(i*bucketSecs, 0).UTC().Format(FedPerfBucketLayout)
	}

	axisMin, axisMax := int64(0), int64(-1) // empty until first row
	grow := func(i int64) {
		if axisMax < axisMin || i < axisMin {
			axisMin = i
		}
		if i > axisMax {
			axisMax = i
		}
	}

	// ---- window-row guard (#192): one index-only count in front of both ----
	// passes. It counts EVERY row the window covers, not only the plain ones
	// the local overlay reads: that is the conservative bound (it caps the
	// fed leg's range scan too), and it is what keeps the count index-only —
	// no column outside idx_usage_ts is touched, so the table is never read.
	// The count runs through a subquery capped at the guard's own bound, so a
	// window that is already known to be too wide stops costing the whole
	// window (#213 — see fedPerfWindowGuardSQL).
	// A cancelled ctx surfaces here as context.Canceled, never as
	// ErrFedPerfWindow (#187: the handler must still be able to tell a
	// viewer who navigated away from a ledger that is genuinely too wide).
	guardSQL, guardArgs := fedPerfWindowGuardSQL(since, until, fedPerfMaxWindowRows)
	var windowRows int64
	if err := db.QueryRowContext(ctx, guardSQL, guardArgs...).Scan(&windowRows); err != nil {
		return nil, err
	}
	if windowRows > int64(fedPerfMaxWindowRows) {
		return nil, ErrFedPerfWindow
	}

	// ---- fed rows: one per peer-hosted request (see package comment) ----
	// fed_peer_id > 0: NULL is the documented "hub hardware served" state and
	// 0 is its defensive twin (no peer row has id 0) — neither names a peer.
	where := `u.fed_direction = 'served' AND u.fed_peer_id > 0 AND u.ts >= ?`
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	rows, err := db.QueryContext(ctx, `SELECT u.ts, u.latency_ms, u.fed_peer_id, COALESCE(p.name,'(deleted peer)'),
			u.prompt_tokens + u.completion_tokens
		FROM usage_log u LEFT JOIN peers p ON p.id = u.fed_peer_id
		WHERE `+where+` ORDER BY u.fed_peer_id, u.ts`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byPeer := map[int64]*fedPerfPeerAcc{}
	scanned := 0
	for rows.Next() {
		var tsStr, name string
		var peerID, latency, tokens int64
		if err := rows.Scan(&tsStr, &latency, &peerID, &name, &tokens); err != nil {
			return nil, err
		}
		end, perr := time.Parse(time.RFC3339, tsStr)
		if perr != nil {
			continue // malformed row: nothing sensible to place (BusyByModel idiom)
		}
		scanned++
		if scanned > fedPerfMaxRows {
			return nil, ErrFedPerfWindow
		}
		end = end.UTC()
		if latency < 0 {
			latency = 0
		}
		start := end.Add(-time.Duration(latency) * time.Millisecond)
		if start.Before(sinceT) {
			start = sinceT // a row can only overlap the window if it completed inside it
		}
		acc, ok := byPeer[peerID]
		if !ok {
			acc = &fedPerfPeerAcc{name: name}
			byPeer[peerID] = acc
		}
		acc.rows = append(acc.rows, fedPerfRow{start: start, end: end, latency: latency, tokens: tokens})
		grow(idx(end))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// ---- local overlay: plain rows' latency distribution, bucketed IN SQL ----
	// (scan2 #68): the old shape pulled every plain row's latency into Go on
	// every call — on a hub, non-fed traffic dominates usage_log, so an
	// all-time window was a full retained-ledger materialization per admin
	// poll. SQL aggregates per bucket instead: count/sum/min/max are GROUP BY
	// math, and the exact nearest-rank p95 rides a window-function pass
	// (ROW_NUMBER over each bucket's sorted latencies), so SQLite sorts in
	// its own sorter and exactly ONE row per bucket crosses into Go. The
	// bucket index is epoch-aligned (unixepoch / bucket seconds) — identical
	// to idx() for every bucket width the API uses (minute/hour/day).
	lq, largs := fedPerfLocalSQL(bucketSecs, since, until)
	lrows, err := db.QueryContext(ctx, lq, largs...)
	if err != nil {
		return nil, err
	}
	defer lrows.Close()
	localVals := map[int64]*FedPerfLatency{}
	for lrows.Next() {
		var i, lo, hi, total, n, p95 int64
		if err := lrows.Scan(&i, &lo, &hi, &total, &n, &p95); err != nil {
			return nil, err
		}
		localVals[i] = &FedPerfLatency{
			Min: lo,
			Avg: (total + n/2) / n, // round to nearest ms (FedPerfLatencyStats idiom)
			P95: p95,
			Max: hi,
			N:   n,
		}
		grow(i)
	}
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	out := &FedPerfData{Buckets: []string{}, Peers: []FedPerfPeer{}, LocalLatency: []*FedPerfLatency{}}
	if axisMax < axisMin {
		return out, nil // nothing in the window: empty axis
	}
	if axisMax-axisMin+1 > fedPerfMaxBuckets {
		return nil, ErrFedPerfWindow
	}
	n := int(axisMax-axisMin) + 1
	out.Buckets = make([]string, n)
	for i := 0; i < n; i++ {
		out.Buckets[i] = label(axisMin + int64(i))
	}
	out.LocalLatency = make([]*FedPerfLatency, n)
	for i, st := range localVals {
		out.LocalLatency[int(i-axisMin)] = st
	}

	// ---- per-peer series ----
	ids := make([]int64, 0, len(byPeer))
	for id := range byPeer {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		acc := byPeer[id]
		peer := FedPerfPeer{
			PeerID:      id,
			Peer:        acc.name,
			Requests:    int64(len(acc.rows)),
			Concurrency: make([]int64, n),
			ReqPerMin:   make([]float64, n),
			Bandwidth:   make([]int64, n),
			Latency:     make([]*FedPerfLatency, n),
			LinkLatency: make([]*FedPerfLatency, n), // filled API-side from the pong ring
		}
		reqs := map[int64]int64{}
		bw := map[int64]int64{}
		latVals := map[int64][]int64{}
		for _, r := range acc.rows {
			i := idx(r.end)
			reqs[i]++
			bw[i] += r.tokens * 16 / 3 // 4 B/token × 4/3 base64 overhead
			latVals[i] = append(latVals[i], r.latency)
		}
		for i, c := range reqs {
			peer.ReqPerMin[int(i-axisMin)] = float64(c) / float64(bucketMinutes)
		}
		for i, b := range bw {
			peer.Bandwidth[int(i-axisMin)] = b
		}
		for i, vals := range latVals {
			peer.Latency[int(i-axisMin)] = FedPerfLatencyStats(vals)
		}
		peer.Concurrency, peer.Peak = fedPerfConcurrency(acc.rows, axisMin, bucketDur, n)
		out.Peers = append(out.Peers, peer)
	}
	return out, nil
}

// fedPerfConcurrency sweeps the requests' start/end events and returns the
// peak SIMULTANEOUS in-flight count per bucket (axis-aligned, length n) plus
// the overall peak. A count-based peak is the honest comparison against the
// per-channel MaxInflight semaphore (which counts requests, not busy time);
// summing overlap durations would only give a bucket-average that hides
// short bursts under the cap. Zero-latency rows contribute no busy window
// (BusyByModel idiom). Events at the same instant process ends before starts
// — a completing request frees its slot for the next one.
func fedPerfConcurrency(rows []fedPerfRow, axisMin int64, bucketDur time.Duration, n int) ([]int64, int64) {
	type event struct {
		t time.Time
		d int
	}
	evs := make([]event, 0, len(rows)*2)
	for _, r := range rows {
		if r.latency <= 0 {
			continue
		}
		evs = append(evs, event{r.start, +1}, event{r.end, -1})
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if !evs[i].t.Equal(evs[j].t) {
			return evs[i].t.Before(evs[j].t)
		}
		return evs[i].d < evs[j].d // ends (-1) before starts (+1)
	})
	series := make([]int64, n)
	var running, peak, lastIdx int64
	haveLast := false
	for _, e := range evs {
		b := e.t.Truncate(bucketDur).Unix() / int64(bucketDur/time.Second)
		if b < axisMin {
			b = axisMin // busy window clipped before the axis start
		}
		if haveLast && b > lastIdx && running > 0 {
			// the count held across every empty bucket in between
			for k := lastIdx + 1; k < b; k++ {
				if i := int(k - axisMin); running > series[i] {
					series[i] = running
				}
			}
		}
		i := int(b - axisMin)
		if running > series[i] {
			series[i] = running
		}
		running += int64(e.d)
		if running > series[i] {
			series[i] = running
		}
		if running > peak {
			peak = running
		}
		lastIdx, haveLast = b, true
	}
	return series, peak
}

// FedPerfLatencyStats folds one bucket's latency values (ms) into the
// summary. Exported for the API layer's link-latency fold (#54) so the
// pong series and the usage-row series share one definition.
// P95 is nearest-rank: sort ascending, take index ceil(0.95·n) − 1 (SQLite
// has no percentile aggregate — see the package comment for why the sort
// lives here instead of in SQL). Avg rounds to nearest millisecond.
func FedPerfLatencyStats(vals []int64) *FedPerfLatency {
	if len(vals) == 0 {
		return nil
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	var sum int64
	for _, v := range vals {
		sum += v
	}
	k := (95*int64(len(vals)) + 99) / 100 // ceil(0.95·n), ≥ 1 for n ≥ 1
	if k < 1 {
		k = 1
	}
	return &FedPerfLatency{
		Min: vals[0],
		Avg: (sum + int64(len(vals))/2) / int64(len(vals)),
		P95: vals[k-1],
		Max: vals[len(vals)-1],
		N:   int64(len(vals)),
	}
}
