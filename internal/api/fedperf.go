// Federation performance endpoint (ticket #45): how much routing capacity
// is still free — per-peer concurrency against the per-channel MaxInflight
// cap, request rate against the tier-3b sustained ceiling, latency (fed vs
// local) and an estimated tunnel bandwidth series. All series are
// reconstructed from existing usage rows (store.FedPerf); the endpoint is
// hub-side only, matching where fed_peer_id names a hosting peer.
//
// Ticket #54 extends the payload with two live-telemetry series that are
// NOT usage-row reconstructions: "link_latency" per peer (pong round-trip
// on the live WS tunnel, folded from the hub's in-memory ring) and "host"
// (this container's own cgroup CPU %/RAM, folded from the hoststats ring).
// Both share the bucket axis; a bucket with no sample is null — a gap in
// the chart, never a zero.
package api

import (
	"context"
	"errors"
	"log"
	"math"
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
//	           "latency":[{"min":…,"avg":…,"p95":…,"max":…,"n":…}|null,…],
//	           "link_latency":[{…}|null,…],"link_live":bool}],
//	 "local_latency":[{…}|null,…],
//	 "host":{"available":bool,"reason":…|null,"reason_kind":…|null,"note":…|null,
//	         "mem_limit_bytes":…|null,"cpu_pct":[…|null,…],"mem_bytes":[…|null,…]}}
//	{"role":"spoke"|"standalone"}
//
// Every per-peer series array is aligned with "buckets". "bucket" is the
// adaptive width (ocr #45): minute for windows up to 24 h, hour up to 31 days
// (calendar months stay hourly), DAY beyond — so days=90 ships ~90 buckets,
// not ~2160, and all=1 stays bounded by retention instead of by truncation
// (coarser buckets, never dropped points). The latency caveat: for streamed
// requests latency_ms is the full stream wall time including queue wait, so
// the fed-vs-local p95 gap is effectively the WAN+tunnel cost — which is why
// #54 renamed the chart "Request latency" and added "Link latency": the
// per-peer "link_latency" is pong round-trip on the live tunnel channel
// (the WS keepalive, zero extra traffic), folded from the hub's in-memory
// ring. "link_live" is a live reading of whether that peer's tunnel channel
// is connected right now (#61, no new recording) — the page captions
// "history begins after the last restart" while it is true but the ring is
// still empty. "host" is this container's own cgroup CPU %/RAM (peak per bucket),
// folded from the hoststats ring; "available" means there is something to
// draw — at least one sample landed inside this window's axis — and a
// transient sampler failure rides along as a "reason" warning beside the
// series instead of hiding the ring's history (#69). Both are gaps (null),
// never zeros, where no sample exists.
// Concurrency counts one row per peer-hosted request (the 'served' mirror;
// see store/fedperf.go for why not both double-entry halves).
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
	data, err := store.FedPerf(r.Context(), s.DB, since, until, bucketMinutes)
	if err != nil {
		// The window-too-large guards are client-caused (ocr round): say
		// so with an actionable 400 instead of an opaque silent 500 — a
		// hub whose all-time served rows exceed the row cap used to get a
		// blank page and nothing in the log. Since #192 there is a third
		// guard behind the same message (the window itself may not hand
		// either pass more than fedPerfMaxWindowRows rows), and it reaches
		// the operator the same way: this 400, which the drawer shows in its
		// failed-refresh banner rather than rendering a truncated chart.
		if errors.Is(err, store.ErrFedPerfWindow) {
			writeErr(w, http.StatusBadRequest, "fed perf window too large — narrow the time range")
			return
		}
		// #187: this is the one call site that must tell a cancellation
		// apart, because it is the one that talks to the operator. A
		// cancelled ctx here means the viewer navigated away mid-
		// reconstruction — nothing failed, the ledger is intact, and a log
		// line per departure would bury real failures in noise. The other
		// federation stats handlers have no log line, so their generic 500
		// (unread by a disconnected client) is already the whole story.
		//
		// Writing nothing means an untouched ResponseWriter, i.e. an empty
		// 200 to whoever is left holding the connection. Today the only way
		// to get here is the disconnect itself, so nobody reads it. If this
		// handler ever grows a server-side deadline (or shutdown starts
		// cancelling in-flight requests), this branch must split again: a
		// cancellation that is NOT the client leaving is a real failure and
		// owes a 5xx and a log line, not silence.
		if errors.Is(err, context.Canceled) {
			return
		}
		log.Printf("api: fed perf reconstruction failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Live telemetry folds (#54). The bucket axis is UTC-aligned by
	// construction, so axisMin parses straight back out of the first
	// label; an empty axis (no rows at all in the window) folds to
	// nothing.
	bucketDur := time.Duration(bucketMinutes) * time.Minute
	axisMin, axisErr := fedPerfAxis(data.Buckets)
	if axisErr == nil && s.Fed != nil {
		// Bound the ring copy by the AXIS, not the window (#135): axisMin
		// is the first bucket label the fold can emit, so a sample older
		// than axisMin can never contribute to any point — regardless of
		// whether axisMin sits before or after `since` (a partial first
		// bucket starts before the window bound). For all=1 (window bound
		// = year 0) the old since-based bound copied every peer's entire
		// ring out of rttStore on every poll just to discard it again.
		samples := s.Fed.PeerRTTSamples(axisMin)
		for i := range data.Peers {
			data.Peers[i].LinkLatency = linkLatencySeries(
				samples[data.Peers[i].PeerID], axisMin, bucketDur, len(data.Buckets))
			// #61: live-channel reading (no new recording) — the page
			// captions "collecting history" when this is true but the
			// ring above is still empty (fresh restart).
			data.Peers[i].LinkLive = s.Fed.Online(data.Peers[i].PeerID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"role": role, "since": since, "until": until, "bucket": bucket,
		"max_inflight": s.Fed.InflightLimit(), "req_per_min_ceiling": fedPerfReqPerMinCeiling,
		"buckets": data.Buckets, "peers": data.Peers, "local_latency": data.LocalLatency,
		"host": s.fedPerfHost(axisMin, axisErr == nil, bucketDur, len(data.Buckets)),
	})
}

// fedPerfAxis parses the axis start back out of the first store-minted
// bucket label. The layout is the store's exported constant (#68): two
// private copies of the format string drifted in silence, and a drift drops
// both live-telemetry folds — so a label the shared layout cannot parse on
// a NON-empty axis (drift, not just an empty window) is logged, never
// swallowed.
func fedPerfAxis(buckets []string) (time.Time, error) {
	first := firstBucket(buckets)
	axis, err := time.Parse(store.FedPerfBucketLayout, first)
	if err != nil && len(buckets) > 0 {
		log.Printf("api: fed perf axis label %q does not parse as %q (%v) — live-telemetry folds skipped", first, store.FedPerfBucketLayout, err)
	}
	return axis, err
}

// fedPerfHost folds the hoststats ring into the perf bucket axis (#54):
// per bucket the PEAK CPU % and PEAK RAM bytes sampled inside it (peak is
// the headroom signal — an averaged minute hides the burst that matters).
// Buckets with no sample are null. available means there is something to
// draw (#69, ocr round): at least one sample landed INSIDE this window's
// axis — ring existence is not enough, the ring only holds ~7 days and a
// past calendar window would otherwise render two invisible charts. The
// reason explains what is missing and reason_kind classes it for the page
// (unwired | sampler | axis | window | startup, null when healthy) so only
// a machine-side cause earns the cgroup remediation. The kinds are exclusive
// and ordered unwired > sampler > axis/window/startup (#81): the cause the
// operator can actually act on wins, even when the window is empty too.
// A sampler failure with
// data in the window rides along as a warning BESIDE the series — a
// one-minute cgroup read blip never hides valid history (the sampler's own
// contract is "the ring keeps its honest gaps", hoststats/sampler.go).
// The #261 degraded-memory fallback never enters this classification
// (#306): a definition change is not a missing-data cause, so it is
// neither a reason nor a kind — the sampler carries it on Reading.Note and
// it ships as the host object's separate "note" key, an informational
// caption beside whatever the axes say. The split also restores #81's
// premise: "reason != \"\" means a wired sampler is failing" is true again,
// because a degraded-but-chartable reading can no longer occupy Reason.
func (s *Server) fedPerfHost(axisMin time.Time, axisOK bool, bucketDur time.Duration, n int) map[string]any {
	out := map[string]any{
		"available": false, "reason": "host sampling is not enabled on this relay",
		"reason_kind": "unwired", "note": nil,
		"cpu_pct": []any{}, "mem_bytes": []any{}, "mem_limit_bytes": nil,
	}
	if s.HostStats == nil {
		return out
	}
	r := s.HostStats.Reading()
	cpu := make([]*float64, n)
	mem := make([]*int64, n)
	type peak struct {
		cpu float64
		mem int64
		any bool
	}
	peaks := map[int64]*peak{}
	if axisOK && n > 0 {
		for _, sm := range r.Samples {
			i := int64(sm.At.UTC().Truncate(bucketDur).Sub(axisMin) / bucketDur)
			if i < 0 || i >= int64(n) {
				continue
			}
			p := peaks[i]
			if p == nil {
				p = &peak{}
				peaks[i] = p
			}
			if !p.any || sm.CPUPct > p.cpu {
				p.cpu = sm.CPUPct
			}
			if !p.any || sm.MemBytes > p.mem {
				p.mem = sm.MemBytes
			}
			p.any = true
		}
		for i, p := range peaks {
			v := math.Round(p.cpu*10) / 10
			cpu[int(i)] = &v
			m := p.mem
			mem[int(i)] = &m
		}
	}
	// drawn: the fold put at least one sample inside the axis. Availability
	// is window-scoped, not ring-wide (ocr): "available" must never promise
	// an all-null chart with no reason.
	drawn := len(peaks) > 0
	reason, kind := r.Reason, ""
	switch {
	case reason != "":
		// A wired sampler that is failing is the machine-side cause, and it
		// outranks every window-shaped message below (#81): at n == 0 the
		// axis message used to overwrite it, and the page then advised
		// widening a window that cannot fix a broken cgroup read.
		kind = "sampler"
	case n == 0:
		reason, kind = "no time axis in this window to align samples to", "axis"
	case !axisOK:
		reason, kind = "the bucket axis could not be parsed", "axis"
	case !drawn && len(r.Samples) > 0:
		reason, kind = "no host samples fall inside this window", "window"
	case len(r.Samples) == 0:
		reason, kind = "host sampling started; the first sample lands within a minute", "startup"
	}
	out["available"] = drawn
	out["reason"] = reasonOrNull(reason)
	out["reason_kind"] = reasonOrNull(kind)
	// #306: the #261 metric-definition caption rides its own key —
	// informational, never classified, never a remediation trigger. It is
	// set from Reading.Note regardless of the failure classification
	// above: a hard failure outranks the note channel, it does not
	// silence it (the landed samples' definition stays visible).
	out["note"] = reasonOrNull(r.Note)
	out["cpu_pct"] = cpu
	out["mem_bytes"] = mem
	if r.MemLimit > 0 {
		out["mem_limit_bytes"] = r.MemLimit
	}
	return out
}

func reasonOrNull(reason string) any {
	if reason == "" {
		return nil
	}
	return reason
}

// linkLatencySeries folds pong-RTT samples (the hub's live-channel ring)
// into the perf bucket axis (#54): each bucket gets the same distribution
// shape the usage-row latency uses (min/avg/p95/max/n, ms), and buckets
// with no pong sample stay nil — the chart shows a gap, never a zero.
// Sub-millisecond LAN round-trips round to 0 ms honestly (nearest ms);
// that is a real measurement, not a fabricated gap filler.
func linkLatencySeries(samples []fed.RTTSample, axisMin time.Time, bucketDur time.Duration, n int) []*store.FedPerfLatency {
	out := make([]*store.FedPerfLatency, n)
	vals := map[int64][]int64{}
	for _, sm := range samples {
		if sm.RTT < 0 {
			continue
		}
		i := int64(sm.At.UTC().Truncate(bucketDur).Sub(axisMin) / bucketDur)
		if i < 0 || i >= int64(n) {
			continue
		}
		ms := (int64(sm.RTT) + int64(time.Millisecond)/2) / int64(time.Millisecond)
		vals[i] = append(vals[i], ms)
	}
	for i, v := range vals {
		out[int(i)] = store.FedPerfLatencyStats(v)
	}
	return out
}

func firstBucket(buckets []string) string {
	if len(buckets) == 0 {
		return ""
	}
	return buckets[0]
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
