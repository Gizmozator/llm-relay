// Federation performance endpoint (ticket #45): how much routing capacity
// is still free — per-peer concurrency against the per-channel MaxInflight
// cap, request rate against the tier-3b sustained ceiling, latency (fed vs
// local) and an estimated tunnel bandwidth series. All series are
// reconstructed from existing usage rows (store.FedPerf); the endpoint is
// hub-side only, matching where fed_peer_id names a hosting peer.
package api

import (
	"errors"
	"log"
	"net/http"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// fedPerfReqPerMinCeiling is the tier-3b sustained per-peer request ceiling
// expressed per minute: the default RATELIMIT_V1_KEY_RATE of 50/s × 60 s.
// A policy number quoted by the docs, not a live reading — the configured
// rate is env-level and the relay does not expose it.
const fedPerfReqPerMinCeiling = 3000

// AdminFedPerf serves GET /api/admin/federation/perf?days=N|month=YYYY-MM
// |week=YYYY-Www|all=1 (same window grammar as the fed stats routes, see
// fedWindow) — the hub-side routing-headroom view:
//
//	{"role":"hub","since":…,"until":…,"bucket":"minute"|"hour"|"day",
//	 "max_inflight":16,"req_per_min_ceiling":3000,
//	 "buckets":["2026-11-28T10:00",…],
//	 "peers":[{"peer_id":3,"peer":"spoke-a","requests":42,"peak_concurrency":5,
//	           "concurrency":[…],"req_per_min":[…],"bandwidth_bytes":[…],
//	           "latency":[{"min":…,"avg":…,"p95":…,"max":…,"n":…}|null,…}],
//	 "local_latency":[{…}|null,…]}
//	{"role":"spoke"|"standalone"}
//
// Every per-peer series array is aligned with "buckets". "bucket" is the
// adaptive width (ocr #45): minute for windows up to 24 h, hour up to 31 days
// (calendar months stay hourly), DAY beyond — so days=90 ships ~90 buckets,
// not ~2160, and all=1 stays bounded by retention instead of by truncation
// (coarser buckets, never dropped points). The latency caveat: for streamed
// requests latency_ms is the full stream wall time including queue wait, so
// the fed-vs-local p95 gap is effectively the WAN+tunnel cost. Concurrency
// counts one row per peer-hosted request (the 'served' mirror; see
// store/fedperf.go for why not both double-entry halves).
func (s *Server) AdminFedPerf(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	since, until, err := fedWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	role := store.FedRoleStandalone
	if s.Fed != nil {
		role = s.Fed.Role()
	}
	if role != store.FedRoleHub {
		// Hub-side view only (ticket scope): a spoke's rows carry no
		// fed_peer_id to group by, so there is nothing to reconstruct here.
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
		return
	}
	// Adaptive width (ocr #45): minute ≤ 24 h, hour ≤ 31 d (calendar months
	// stay hourly), day beyond — the response stays bounded by the window
	// divided by a width that grows with it, never by truncating points. The
	// one-minute tolerance absorbs the skew between fedWindow's "now" (when
	// the rolling bound was computed) and this measurement — days=1 is a
	// one-day window even when the clock ticked between the two.
	const tol = time.Minute
	bucketMinutes, bucket := 1440, "day"
	if span, ok := fedPerfSpan(since, until); ok {
		switch {
		case span <= 24*time.Hour+tol:
			bucketMinutes, bucket = 1, "minute"
		case span <= 31*24*time.Hour+tol:
			bucketMinutes, bucket = 60, "hour"
		}
	}
	data, err := store.FedPerf(s.DB, since, until, bucketMinutes)
	if err != nil {
		// The window-too-large guards are client-caused (ocr round): say
		// so with an actionable 400 instead of an opaque silent 500 — a
		// hub whose all-time served rows exceed the row cap used to get a
		// blank page and nothing in the log.
		if errors.Is(err, store.ErrFedPerfWindow) {
			writeErr(w, http.StatusBadRequest, "fed perf window too large — narrow the time range")
			return
		}
		log.Printf("api: fed perf reconstruction failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"role": role, "since": since, "until": until, "bucket": bucket,
		"max_inflight": fed.MaxInflight, "req_per_min_ceiling": fedPerfReqPerMinCeiling,
		"buckets": data.Buckets, "peers": data.Peers, "local_latency": data.LocalLatency,
	})
}

// fedPerfSpan is the resolved window's width: bounded windows measure
// since→until, rolling ones measure since→now. ok=false only on unparseable
// bounds (fedWindow always produces parseable ones).
func fedPerfSpan(since, until string) (time.Duration, bool) {
	s, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return 0, false
	}
	if until != "" {
		u, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return 0, false
		}
		return u.Sub(s), true
	}
	return time.Now().UTC().Sub(s), true
}
