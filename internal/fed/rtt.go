// Pong round-trip storage (ticket #54): the perf page's link-latency chart
// reads real tunnel latency — the ping→pong interval on the live WS
// channel the pinger already runs every PingInterval (zero extra traffic).
//
// Storage is an in-memory ring per peer id, deliberately NOT the usage_log
// SQL reconstruction the rest of the perf payload uses: pong samples are
// liveness telemetry, not billing rows — writing one to SQLite every 20 s
// per peer would pollute the metered ledger (retention, row caps, the
// fedPerfMaxRows budget all speak money, not keepalives) for data that is
// only interesting while the channel is live. The ring is bounded twice
// over: rttRingCap samples per peer (7 days at the default 20 s interval)
// and rttPeersCap rings total, oldest-touched evicted — so memory is flat
// no matter how long the hub runs or how many peers churn. A gap in the
// ring (peer offline, hub restarted, window older than the ring) is a gap
// in the chart, never a zero: the endpoint folds only samples that exist.
package fed

import (
	"sync"
	"time"
)

// RTTSample is one pong round-trip observation on a live channel.
type RTTSample struct {
	At  time.Time
	RTT time.Duration
}

// Ring bounds. Vars so tests can shrink them (fedPerfMaxRows idiom).
// rttRingCap covers the perf page's default 7-day window at the default
// 20 s ping interval; a shorter PingInterval simply covers less wall time
// (honest tail, never interpolation). rttPeersCap bounds the ring count so
// heavy peer churn cannot grow memory: the ring whose sample landed
// longest ago is evicted to admit a new peer.
var (
	rttRingCap  = 30240
	rttPeersCap = 32
)

// rttRing is a fixed-capacity FIFO of samples: append-only until full, then
// ring-wrapped so the oldest sample is overwritten first.
type rttRing struct {
	samples []RTTSample
	head    int       // next overwrite slot once full
	last    time.Time // At of the newest sample (eviction order)
}

func (r *rttRing) add(s RTTSample) {
	if len(r.samples) < rttRingCap {
		r.samples = append(r.samples, s)
	} else {
		r.samples[r.head] = s
	}
	r.head = (r.head + 1) % rttRingCap
	r.last = s.At
}

// ordered returns the samples oldest→newest (the ring unwrapped).
func (r *rttRing) ordered() []RTTSample {
	if len(r.samples) < rttRingCap || r.head == 0 {
		return r.samples
	}
	out := make([]RTTSample, 0, len(r.samples))
	out = append(out, r.samples[r.head:]...)
	return append(out, r.samples[:r.head]...)
}

// rttStore owns one ring per peer id. All methods are safe for concurrent
// use: record runs on each channel's read pump, snapshot on admin requests.
type rttStore struct {
	mu    sync.Mutex
	rings map[int64]*rttRing
}

func newRTTStore() *rttStore {
	return &rttStore{rings: map[int64]*rttRing{}}
}

// record appends one sample for a peer, evicting the longest-idle ring if
// the peer cap is reached (a hub with more distinct peers than the cap is
// pathological; the idlest history is the least useful to keep).
func (s *rttStore) record(peerID int64, at time.Time, d time.Duration) {
	if d <= 0 {
		return // never a zero or negative sample (see Conn.recordPongRTT)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rings[peerID]
	if !ok {
		if len(s.rings) >= rttPeersCap {
			var oldestID int64
			var oldest time.Time
			for id, rr := range s.rings {
				if oldestID == 0 || rr.last.Before(oldest) {
					oldestID, oldest = id, rr.last
				}
			}
			delete(s.rings, oldestID)
		}
		r = &rttRing{}
		s.rings[peerID] = r
	}
	r.add(RTTSample{At: at, RTT: d})
}

// snapshotSince copies out every peer's samples at or after since,
// oldest→newest. Peers with no in-window samples are absent.
func (s *rttStore) snapshotSince(since time.Time) map[int64][]RTTSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64][]RTTSample, len(s.rings))
	for id, r := range s.rings {
		var keep []RTTSample
		for _, sm := range r.ordered() {
			if !sm.At.Before(since) {
				keep = append(keep, sm)
			}
		}
		if len(keep) > 0 {
			out[id] = keep
		}
	}
	return out
}
