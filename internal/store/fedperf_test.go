// Store-level tests for the fed performance reconstruction (ticket #45):
// the busy-window overlap sweep (multi-peer, window edges, double-entry
// mirror guard), the req/min + bandwidth buckets, and p95 correctness on
// known distributions. Fixed timestamps throughout — bucket boundaries are
// exact.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestFedPerfReconstruction(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf.db")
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
	peerA, _, err := store.CreatePeer(d, "spoke-a", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	peerB, _, err := store.CreatePeer(d, "spoke-b", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	seed := func(ts string, latency, peerID, prompt, completion int64, dir string) {
		ev := &store.UsageEvent{
			TS: ts, Endpoint: "chat", LatencyMS: latency,
			Prompt: prompt, Completion: completion, Status: 200,
		}
		if dir != "" {
			ev.FedDirection = dir
			if peerID != 0 {
				p := peerID
				ev.FedPeerID = &p
			}
		}
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}

	const since = "2026-11-28T14:00:00Z"
	const until = "2026-11-28T15:00:00Z"

	// peer A, bucket 14:00: two overlapping 30–40 s requests, both starting
	// before the window (clipped to since) → peak 2 simultaneous.
	seed("2026-11-28T14:00:30Z", 40_000, peerA.ID, 100, 0, "served")
	seed("2026-11-28T14:00:20Z", 30_000, peerA.ID, 100, 0, "served")
	// peer A, bucket 14:01–14:02: one 10 s request spanning the boundary.
	seed("2026-11-28T14:02:00Z", 10_000, peerA.ID, 60, 30, "served")
	// The double-entry mirror of the row above: SAME ts/latency/peer,
	// direction 'consumed'. It must NOT be counted again — if the query ever
	// takes both directions, Requests and the 14:01/14:02 concurrency double.
	seed("2026-11-28T14:02:00Z", 10_000, peerA.ID, 60, 30, "consumed")
	// peer A, bucket 14:03: zero-latency row — no busy window, but it still
	// counts as a request and enters the latency stats.
	seed("2026-11-28T14:03:00Z", 0, peerA.ID, 0, 0, "served")
	// peer B: one isolated request in 14:00 (multi-peer separation).
	seed("2026-11-28T14:00:10Z", 5_000, peerB.ID, 30, 10, "served")
	// Excluded rows: a hub-hardware serve (served, no peer), a plain local
	// row inside the window (feeds the overlay only), and rows outside it.
	seed("2026-11-28T14:00:40Z", 9_000, 0, 50, 50, "served")
	seed("2026-11-28T14:00:05Z", 100, 0, 0, 0, "")
	seed("2026-11-28T14:00:06Z", 200, 0, 0, 0, "")
	seed("2026-11-28T13:59:00Z", 60_000, peerA.ID, 999, 999, "served") // before since
	seed("2026-11-28T15:00:00Z", 60_000, peerA.ID, 999, 999, "served") // at until (exclusive)

	data, err := store.FedPerf(context.Background(), d, since, until, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantBuckets := []string{
		"2026-11-28T14:00", "2026-11-28T14:01", "2026-11-28T14:02", "2026-11-28T14:03",
	}
	if len(data.Buckets) != len(wantBuckets) {
		t.Fatalf("buckets = %v, want %v", data.Buckets, wantBuckets)
	}
	for i := range wantBuckets {
		if data.Buckets[i] != wantBuckets[i] {
			t.Errorf("bucket %d = %q, want %q", i, data.Buckets[i], wantBuckets[i])
		}
	}
	if len(data.Peers) != 2 {
		t.Fatalf("peers = %d, want 2: %+v", len(data.Peers), data.Peers)
	}
	a, b := data.Peers[0], data.Peers[1]
	if a.PeerID != peerA.ID || a.Peer != "spoke-a" || b.PeerID != peerB.ID || b.Peer != "spoke-b" {
		t.Fatalf("peer identity/order wrong: %+v %+v", a, b)
	}

	// Mirror guard: 4 served rows for A (the consumed twin and the out-of-
	// window rows must not appear).
	if a.Requests != 4 {
		t.Errorf("A requests = %d, want 4 (mirror/out-of-window leaked)", a.Requests)
	}
	wantConcA := []int64{2, 1, 1, 0}
	if a.Peak != 2 {
		t.Errorf("A peak = %d, want 2", a.Peak)
	}
	for i, want := range wantConcA {
		if a.Concurrency[i] != want {
			t.Errorf("A concurrency[%d] = %d, want %d", i, a.Concurrency[i], want)
		}
	}
	wantReqA := []float64{2, 0, 1, 1}
	for i, want := range wantReqA {
		if a.ReqPerMin[i] != want {
			t.Errorf("A req/min[%d] = %v, want %v", i, a.ReqPerMin[i], want)
		}
	}
	// bandwidth = tokens × 4 B × 4/3: 100 tok → 533 B ×2 in 14:00; 90 tok → 480 B.
	wantBwA := []int64{1066, 0, 480, 0}
	for i, want := range wantBwA {
		if a.Bandwidth[i] != want {
			t.Errorf("A bandwidth[%d] = %d, want %d", i, a.Bandwidth[i], want)
		}
	}
	// latency 14:00: [40000, 30000] → min 30000, avg 35000, p95 (n=2,
	// nearest-rank ceil(1.9)=2) = 40000.
	la := a.Latency[0]
	if la == nil || la.Min != 30_000 || la.Avg != 35_000 || la.P95 != 40_000 || la.Max != 40_000 || la.N != 2 {
		t.Errorf("A latency[0] = %+v, want {30000 35000 40000 40000 2}", la)
	}
	if a.Latency[1] != nil {
		t.Errorf("A latency[1] = %+v, want nil (no completion in bucket)", a.Latency[1])
	}
	if la := a.Latency[3]; la == nil || la.N != 1 || la.Max != 0 {
		t.Errorf("A latency[3] = %+v, want the zero-latency row", la)
	}

	if b.Requests != 1 || b.Peak != 1 {
		t.Errorf("B = req %d peak %d, want 1/1", b.Requests, b.Peak)
	}
	wantConcB := []int64{1, 0, 0, 0}
	for i, want := range wantConcB {
		if b.Concurrency[i] != want {
			t.Errorf("B concurrency[%d] = %d, want %d", i, b.Concurrency[i], want)
		}
	}

	// local overlay: the two plain rows in 14:00 only.
	ll := data.LocalLatency[0]
	if ll == nil || ll.N != 2 || ll.Min != 100 || ll.Max != 200 || ll.Avg != 150 || ll.P95 != 200 {
		t.Errorf("local latency[0] = %+v, want {100 150 200 200 2}", ll)
	}
	for i := 1; i < 4; i++ {
		if data.LocalLatency[i] != nil {
			t.Errorf("local latency[%d] should be nil", i)
		}
	}
}

func TestFedPerfP95KnownDistribution(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf2.db")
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
	// 100 requests in one bucket with latencies 1..100 ms (inserted in a
	// scrambled order so a missing sort cannot hide behind insertion order).
	for i := 0; i < 100; i++ {
		latency := int64((i*37)%100 + 1)
		ev := &store.UsageEvent{
			TS: "2026-11-28T14:00:30Z", Endpoint: "chat", LatencyMS: latency,
			FedDirection: "served", FedPeerID: &peer.ID, Status: 200,
		}
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	data, err := store.FedPerf(context.Background(), d, "2026-11-28T14:00:00Z", "2026-11-28T14:01:00Z", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Peers) != 1 || len(data.Buckets) != 1 {
		t.Fatalf("shape = %d peers, %d buckets", len(data.Peers), len(data.Buckets))
	}
	la := data.Peers[0].Latency[0]
	// nearest-rank p95 of 1..100 = the 95th value = 95; avg = 50.5 → 51.
	if la == nil || la.Min != 1 || la.Max != 100 || la.P95 != 95 || la.N != 100 || la.Avg != 51 {
		t.Errorf("latency = %+v, want {1 51 95 100 100}", la)
	}
}

// Day buckets (the >31d downsampling tier, ocr #45): the axis aligns to UTC
// midnights and each request lands in the bucket of its completion day.
func TestFedPerfDayBuckets(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf4.db")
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
	seed := func(ts string, latency int64) {
		ev := &store.UsageEvent{TS: ts, Endpoint: "chat", LatencyMS: latency,
			FedDirection: "served", FedPeerID: &peer.ID, Status: 200}
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	seed("2026-11-27T23:59:00Z", 60_000)  // day 27
	seed("2026-11-28T12:00:00Z", 90_000)  // day 28, starts on day 28
	seed("2026-11-29T00:00:30Z", 120_000) // day 29, busy window reaches back into day 28

	data, err := store.FedPerf(context.Background(), d, "2026-11-26T00:00:00Z", "2026-11-30T00:00:00Z", 1440)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2026-11-27T00:00", "2026-11-28T00:00", "2026-11-29T00:00"}
	if len(data.Buckets) != len(want) {
		t.Fatalf("buckets = %v, want %v", data.Buckets, want)
	}
	for i := range want {
		if data.Buckets[i] != want[i] {
			t.Errorf("bucket %d = %q, want %q", i, data.Buckets[i], want[i])
		}
	}
	p := data.Peers[0]
	// Day 29's request overlaps into day 28 (120 s ending 00:00:30) → both
	// days see one concurrent request; day 27 has its own single.
	if p.Concurrency[0] != 1 || p.Concurrency[1] != 1 || p.Concurrency[2] != 1 {
		t.Errorf("concurrency = %v, want [1 1 1]", p.Concurrency)
	}
	if p.Peak != 1 {
		t.Errorf("peak = %d, want 1", p.Peak)
	}
}

func TestFedPerfEmptyWindow(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf3.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	data, err := store.FedPerf(context.Background(), d, "2026-11-28T14:00:00Z", "2026-11-28T15:00:00Z", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Buckets) != 0 || len(data.Peers) != 0 || len(data.LocalLatency) != 0 {
		t.Errorf("empty window must yield empty slices, got %+v", data)
	}
}

// scan2 #68: the local overlay is computed fully in SQL (per-bucket
// window-function pass) instead of streaming every plain row into Go. This
// pins the SQL path against the known-distribution contract the fed side
// already proves: exact nearest-rank p95, min/max, avg rounded to nearest,
// negative latencies clamped to 0 (same as the old Go clamp), and junk
// timestamps dropped (unixepoch IS NOT NULL — the old Go parse-skip).
func TestFedPerfLocalP95KnownDistribution(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf-local.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 100 plain (non-fed) rows in one bucket, latencies 1..100 scrambled,
	// plus one negative row (clamps to 0 → Min) and one junk-ts row (dropped).
	for i := 0; i < 100; i++ {
		ev := &store.UsageEvent{
			TS: "2026-11-28T14:00:30Z", Endpoint: "chat",
			LatencyMS: int64((i*37)%100 + 1), Status: 200,
		}
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-11-28T14:00:31Z", Endpoint: "chat", LatencyMS: -50, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "not-a-timestamp", Endpoint: "chat", LatencyMS: 9999, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}

	data, err := store.FedPerf(context.Background(), d, "2026-11-28T14:00:00Z", "2026-11-28T14:01:00Z", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.LocalLatency) != 1 {
		t.Fatalf("local buckets = %d, want 1", len(data.LocalLatency))
	}
	ll := data.LocalLatency[0]
	// 101 rows (100 + clamped negative): nearest-rank p95 = ceil(.95·101)
	// = 96th smallest of {0,1..100} = 95; min 0; max 100 (the junk row's
	// 9999 must not appear); avg = (5050+0)/101 = 50.
	if ll == nil || ll.Min != 0 || ll.Max != 100 || ll.P95 != 95 || ll.N != 101 || ll.Avg != 50 {
		t.Errorf("local latency = %+v, want {0 50 95 100 101}", ll)
	}
}
