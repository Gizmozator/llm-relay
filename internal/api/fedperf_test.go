// API-level tests for GET /api/admin/federation/perf (ticket #45): admin
// auth, the fed-stats window grammar, the role gate, the bucket rule and
// the response shape. The reconstruction itself is proven store-side
// (store/fedperf_test.go); this proves the endpoint contract around it.
package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/hoststats"
	"llm-relay/internal/store"
)

type fedPerfLatJSON struct {
	Min int64 `json:"min"`
	Avg int64 `json:"avg"`
	P95 int64 `json:"p95"`
	Max int64 `json:"max"`
	N   int64 `json:"n"`
}

type fedPerfJSON struct {
	Role             string   `json:"role"`
	Bucket           string   `json:"bucket"`
	MaxInflight      int      `json:"max_inflight"`
	ReqPerMinCeiling int      `json:"req_per_min_ceiling"`
	Buckets          []string `json:"buckets"`
	Peers            []struct {
		PeerID      int64             `json:"peer_id"`
		Peer        string            `json:"peer"`
		Requests    int64             `json:"requests"`
		Peak        int64             `json:"peak_concurrency"`
		LinkLatency []*fedPerfLatJSON `json:"link_latency"`
		LinkLive    bool              `json:"link_live"`
	} `json:"peers"`
	LocalLatency []*fedPerfLatJSON `json:"local_latency"`
	Host         struct {
		Available  bool       `json:"available"`
		Reason     *string    `json:"reason"`
		ReasonKind *string    `json:"reason_kind"`
		MemLimit   *int64     `json:"mem_limit_bytes"`
		CPUPct     []*float64 `json:"cpu_pct"`
		MemBytes   []*int64   `json:"mem_bytes"`
	} `json:"host"`
}

func TestFedPerfEndpoint(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")

	// Admin-only: a plain user is refused before anything else runs.
	if code := getJSON(t, e, "/api/admin/federation/perf", alice, nil); code != http.StatusForbidden {
		t.Errorf("user perf = %d, want 403", code)
	}
	// Window grammar (same fedWindow contract as the stats routes):
	// junk bounds are 400 even standalone (validation precedes the role gate).
	for _, q := range []string{"days=0", "days=abc", "days=366", "month=bogus", "month=2026-13", "week=nope"} {
		if code := getJSON(t, e, "/api/admin/federation/perf?"+q, tok, nil); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, code)
		}
	}

	// Standalone: role-only payload, no series.
	var out map[string]any
	if code := getJSON(t, e, "/api/admin/federation/perf?all=1", tok, &out); code != 200 {
		t.Fatalf("standalone perf = %d", code)
	}
	if out["role"] != "standalone" || out["peers"] != nil {
		t.Errorf("standalone payload = %v", out)
	}

	// Spoke: also role-only (hub-side view only).
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"spoke","hub_url":"https://hub.example.fi","hub_token":"fed-x"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("spoke PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	if code := getJSON(t, e, "/api/admin/federation/perf", tok, &out); code != 200 || out["role"] != "spoke" || out["peers"] != nil {
		t.Errorf("spoke payload = %d %v, want role-only spoke", code, out)
	}

	// ---- hub ----
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var adminID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(e.db, "spoke-a", adminID)
	if err != nil {
		t.Fatal(err)
	}
	pid := peer.ID
	// Two overlapping served rows in the last minute (peak 2) + their
	// consumed mirrors (must not double), plus a local row for the overlay.
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedPeerID: &pid,
		LatencyMS: 40_000, Prompt: 100})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedPeerID: &pid,
		LatencyMS: 30_000, Prompt: 100})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "consumed", FedPeerID: &pid,
		LatencyMS: 30_000, Prompt: 100})
	insertFedRow(t, e, &store.UsageEvent{Prompt: 5, LatencyMS: 10}) // local

	var perf fedPerfJSON
	if code := getJSON(t, e, "/api/admin/federation/perf?days=1", tok, &perf); code != 200 {
		t.Fatalf("hub perf = %d", code)
	}
	if perf.Role != "hub" || perf.MaxInflight != 16 || perf.ReqPerMinCeiling != 3000 {
		t.Errorf("perf head = %+v, want hub/16/3000", perf)
	}
	// Adaptive downsampling rule (ocr #45): minute ≤ 24 h, hour ≤ 31 d,
	// day beyond — the bucket count stays bounded by width-scaled buckets.
	if perf.Bucket != "minute" {
		t.Errorf("days=1 bucket = %q, want minute", perf.Bucket)
	}
	for q, want := range map[string]string{"days=30": "hour", "month=2026-03": "hour", "days=90": "day", "all=1": "day"} {
		var wide fedPerfJSON
		if code := getJSON(t, e, "/api/admin/federation/perf?"+q, tok, &wide); code != 200 {
			t.Fatalf("%s perf = %d", q, code)
		}
		if wide.Bucket != want {
			t.Errorf("%s bucket = %q, want %s", q, wide.Bucket, want)
		}
	}
	if len(perf.Peers) != 1 || perf.Peers[0].Peer != "spoke-a" ||
		perf.Peers[0].Requests != 2 || perf.Peers[0].Peak != 2 {
		t.Errorf("perf peers = %+v, want one peer, 2 requests, peak 2", perf.Peers)
	}
	// Every series is aligned with the bucket axis.
	if len(perf.Buckets) == 0 || len(perf.LocalLatency) != len(perf.Buckets) {
		t.Fatalf("axis/overlay misaligned: %d buckets, %d local", len(perf.Buckets), len(perf.LocalLatency))
	}
	// The local overlay has exactly the one local row somewhere in the axis.
	var localN int64
	for _, l := range perf.LocalLatency {
		if l != nil {
			localN += l.N
		}
	}
	if localN != 1 {
		t.Errorf("local overlay n = %d, want 1", localN)
	}
	// A window with no fed traffic: empty peers, empty axis (UI empty state).
	var none fedPerfJSON
	if code := getJSON(t, e, "/api/admin/federation/perf?month=2000-01", tok, &none); code != 200 {
		t.Fatalf("empty month = %d", code)
	}
	if len(none.Peers) != 0 || len(none.Buckets) != 0 {
		t.Errorf("empty window payload = %+v, want empty peers+buckets", none)
	}
	// Unwired host sampler: the section is present, unavailable, with a
	// reason (the page captions instead of charting) — never absent.
	if none.Host.Reason == nil || *none.Host.Reason == "" || none.Host.Available {
		t.Errorf("unwired host payload = %+v, want available=false + reason", none.Host)
	}
	if none.Host.ReasonKind == nil || *none.Host.ReasonKind != "unwired" {
		t.Errorf("unwired host reason_kind = %v, want the unwired kind", none.Host.ReasonKind)
	}
}

// Ticket #54: the perf payload carries per-peer link latency (pong RTT
// folded from the hub's live ring) and the host CPU/RAM headroom (folded
// from the hoststats ring), both aligned to the bucket axis with gaps
// preserved (null, never zero).
func TestFedPerfLinkLatencyAndHost(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var adminID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	peerA, _, err := store.CreatePeer(e.db, "spoke-a", adminID)
	if err != nil {
		t.Fatal(err)
	}
	peerB, _, err := store.CreatePeer(e.db, "spoke-b", adminID)
	if err != nil {
		t.Fatal(err)
	}
	// Anchor rows and samples to one instant (middle of the current minute
	// bucket) so nothing can straddle a bucket edge (flake-proofing).
	mid := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	midStr := mid.Format(time.RFC3339)
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedPeerID: &peerA.ID, LatencyMS: 400, Prompt: 10,
		TS: midStr})
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedPeerID: &peerB.ID, LatencyMS: 500, Prompt: 10,
		TS: midStr})

	// Seed peer A's ring through the same store the live pong hook feeds.
	mgr, ok := e.api.Fed.(*fed.Manager)
	if !ok {
		t.Fatalf("test env Fed is %T, want *fed.Manager", e.api.Fed)
	}
	mgr.RecordPeerRTT(peerA.ID, mid.Add(-10*time.Second), 40*time.Millisecond)
	mgr.RecordPeerRTT(peerA.ID, mid, 60*time.Millisecond)
	mgr.RecordPeerRTT(peerA.ID, mid.Add(10*time.Second), 50*time.Millisecond)
	// A sample far outside the window must not leak into the fold.
	mgr.RecordPeerRTT(peerA.ID, mid.Add(-48*time.Hour), 999*time.Millisecond)

	// Host sampler: fake clock, temp cgroup files, one 50 % minute.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte("20971520\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("inactive_file 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte("max\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clk := mid.Add(-time.Second)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // prime
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1500000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clk = mid // +500 ms CPU over 1 s wall = 50 %
	smp.SampleNow()
	e.api.HostStats = smp

	var perf fedPerfJSON
	if code := getJSON(t, e, "/api/admin/federation/perf?days=1", tok, &perf); code != 200 {
		t.Fatalf("hub perf = %d", code)
	}
	if len(perf.Peers) != 2 || len(perf.Buckets) == 0 {
		t.Fatalf("payload = %+v", perf)
	}
	for _, p := range perf.Peers {
		if len(p.LinkLatency) != len(perf.Buckets) {
			t.Fatalf("peer %s link_latency misaligned: %d vs %d buckets", p.Peer, len(p.LinkLatency), len(perf.Buckets))
		}
		// #61: link_live is a live reading of the hub's channel registry —
		// no channel is connected in this test, so it must be honestly false
		// (the page only captions "collecting history" on a live tunnel).
		if p.LinkLive {
			t.Errorf("peer %s link_live = true, want false (no live channel)", p.Peer)
		}
	}
	// Peer A: exactly the three in-window samples in the last bucket; the
	// out-of-window one is gone. avg(40,60,50) = 50 ms.
	var a, b = perf.Peers[0], perf.Peers[1]
	if a.Peer != "spoke-a" || b.Peer != "spoke-b" {
		t.Fatalf("peer order = %s,%s", a.Peer, b.Peer)
	}
	var nSeen, last int
	var lastB *fedPerfLatJSON
	for i, l := range a.LinkLatency {
		if l != nil {
			nSeen++
			last = i
			lastB = l
		}
	}
	if nSeen != 1 || last != len(a.LinkLatency)-1 {
		t.Fatalf("peer A link buckets = %d at %d, want 1 in the last bucket", nSeen, last)
	}
	if lastB.N != 3 || lastB.Avg != 50 || lastB.Min != 40 || lastB.Max != 60 {
		t.Errorf("peer A link stats = %+v, want n=3 avg=50 min=40 max=60", lastB)
	}
	// Peer B carried traffic but has no pong samples: every bucket is a
	// gap (null), never a zero.
	for i, l := range b.LinkLatency {
		if l != nil {
			t.Errorf("peer B bucket %d = %+v, want null gap", i, l)
		}
	}
	// Host: aligned arrays, the 50 % minute in the last bucket, RAM bytes
	// and the unlimited marker.
	if !perf.Host.Available || perf.Host.Reason != nil {
		t.Fatalf("host = %+v, want available with no reason", perf.Host)
	}
	if len(perf.Host.CPUPct) != len(perf.Buckets) || len(perf.Host.MemBytes) != len(perf.Buckets) {
		t.Fatalf("host series misaligned: %d/%d vs %d buckets",
			len(perf.Host.CPUPct), len(perf.Host.MemBytes), len(perf.Buckets))
	}
	lastCPU := perf.Host.CPUPct[len(perf.Host.CPUPct)-1]
	lastMem := perf.Host.MemBytes[len(perf.Host.MemBytes)-1]
	if lastCPU == nil || *lastCPU < 49.9 || *lastCPU > 50.1 {
		t.Errorf("last cpu_pct = %v, want ~50", lastCPU)
	}
	if lastMem == nil || *lastMem != 20971520 {
		t.Errorf("last mem_bytes = %v, want 20971520", lastMem)
	}
	if perf.Host.MemLimit != nil {
		t.Errorf("mem_limit = %v, want null for unlimited", perf.Host.MemLimit)
	}
	// Gaps before the sample window are nulls, not zeros.
	if len(perf.Host.CPUPct) > 1 {
		for i := 0; i < len(perf.Host.CPUPct)-1; i++ {
			if perf.Host.CPUPct[i] != nil {
				t.Errorf("cpu bucket %d before the sample = %v, want null gap", i, *perf.Host.CPUPct[i])
			}
		}
	}
}

// #69b end-to-end: a transient sampler failure (one unreadable cgroup read)
// must NOT hide the ring's valid history — the endpoint keeps the host
// available with the sampler's reason as a warning beside the series,
// matching the sampler's "the ring keeps its honest gaps" contract.
func TestFedPerfHostBlipKeepsHistory(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	var adminID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(e.db, "spoke-a", adminID)
	if err != nil {
		t.Fatal(err)
	}
	mid := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	insertFedRow(t, e, &store.UsageEvent{FedDirection: "served", FedPeerID: &peer.ID, LatencyMS: 400, Prompt: 10,
		TS: mid.Format(time.RFC3339)})

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte("20971520\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("inactive_file 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte("max\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clk := mid.Add(-time.Second)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // prime
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1500000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clk = mid
	smp.SampleNow() // one sample in the ring
	// The blip: the next read fails; the ring keeps its history.
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	smp.SampleNow()
	e.api.HostStats = smp

	var perf fedPerfJSON
	if code := getJSON(t, e, "/api/admin/federation/perf?days=1", tok, &perf); code != 200 {
		t.Fatalf("hub perf = %d", code)
	}
	if !perf.Host.Available {
		t.Errorf("sampler blip dropped the host history: available=false, reason=%v", perf.Host.Reason)
	}
	if perf.Host.Reason == nil || !strings.Contains(*perf.Host.Reason, "cpu.stat unreadable") {
		t.Errorf("blip reason = %v, want the sampler's warning beside the data", perf.Host.Reason)
	}
	if perf.Host.ReasonKind == nil || *perf.Host.ReasonKind != "sampler" {
		t.Errorf("blip reason_kind = %v, want the sampler kind", perf.Host.ReasonKind)
	}
	var nCPU int
	for _, v := range perf.Host.CPUPct {
		if v != nil {
			nCPU++
		}
	}
	if nCPU == 0 {
		t.Error("blip folded away the samples that landed: cpu_pct has no points")
	}
}
