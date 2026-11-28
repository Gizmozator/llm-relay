// API-level tests for GET /api/admin/federation/perf (ticket #45): admin
// auth, the fed-stats window grammar, the role gate, the bucket rule and
// the response shape. The reconstruction itself is proven store-side
// (store/fedperf_test.go); this proves the endpoint contract around it.
package api_test

import (
	"net/http"
	"testing"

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
		PeerID   int64  `json:"peer_id"`
		Peer     string `json:"peer"`
		Requests int64  `json:"requests"`
		Peak     int64  `json:"peak_concurrency"`
	} `json:"peers"`
	LocalLatency []*fedPerfLatJSON `json:"local_latency"`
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
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub"}`, tok); resp.StatusCode != 200 {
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
}
