package ratelimit

import "time"

// Config is the resolved shape of every abuse-protection tier (ticket #18).
// internal/config builds it from the environment; a zero Rate (or a zero
// GlobalMax) turns that tier off — the documented escape hatch for dev/LAN
// deployments. DefaultConfig is what a fresh deployment runs: every tier is
// sized so legitimate traffic never sees a 429/503 (see the per-field
// comments for the sizing argument), so default-config behaviour under
// normal load is identical to the pre-ticket server.
type Config struct {
	// Login is tier 1a: per-source-IP bucket on POST /api/auth/login.
	// Defaults match the pre-existing login limiter exactly (10 burst,
	// one credit per 5 s): a human mistyping a password a few times never
	// drains it, a guesser hits the wall after ten.
	Login Rate
	// Connect is tier 1b: per-source-IP bucket on the machine-channel
	// endpoints (/federation/v1/*, /remote/v1/connect). Same sizing as
	// login: token guessing costs a hash + DB lookup per attempt. Nothing
	// refills it but time (#74) — a successful connect spends a credit like
	// any other attempt, so one valid token cannot subsidize a failed-lookup
	// flood from its own address. The sizing still fits because honest
	// connectors are rare events: each holds one long-lived channel and its
	// dialer backs off (first retry jittered 0.5–1 s, ladder capped at 60 s),
	// so reconnect traffic stays far below 0.2/s sustained.
	Connect Rate
	// V1IP is tier 3a: per-source-IP bucket on the public /v1 surface
	// (pre-auth, so bad-key floods are bounded too). 100 req/s sustained
	// with a 200 burst from ONE client IP is far beyond any honest
	// deployment — LLM requests take seconds each, so even a busy batch
	// client sits in the single digits per second; floods run thousands/s.
	V1IP Rate
	// V1Key is tier 3b: per-identity bucket applied after auth, before
	// proxy work. 50 req/s sustained per API key: honest clients on one
	// key are limited by generation latency, not by this. Tunneled
	// federation traffic does NOT share the synthetic key 0's bucket — it
	// keys per peer (hub) / per hub connection (spoke), see proxy.keyBucket
	// (ticket #34).
	V1Key Rate
	// RemoteChannel is tier 5: per-remote-backend bucket on client
	// requests forwarded over a remote backend's live channel (ticket #17
	// edge proxy). Keyed on the backend id, NOT the socket IP: every
	// client behind one box shares the connector's source address, so a
	// per-IP bucket cannot tell users on the box apart and one abuser
	// would poison the bucket for everyone on it. Sized like tier 3a —
	// one box behaves like one client IP.
	RemoteChannel Rate
	// Admin is tier 4: per-user bucket on the authenticated dashboard API.
	// Deliberately generous — dashboard polling is chatty but human: even
	// a page load firing a dozen parallel fetches every few seconds uses
	// a fraction of 100 req/s sustained.
	Admin Rate
	// Lockout is tier 2: per-(source IP, username) login-failure backoff.
	// Five consecutive wrong passwords lock the pair for 30 s, doubling
	// per additional failure up to 15 min. A human typo streak ends at
	// the first window; a password spray escalates fast.
	Lockout Lockout
	// GlobalMax is tier 6: server-wide in-flight request cap (503 when
	// saturated). Long LLM streams and live WS channels each hold a slot
	// for their whole duration, so the cap must sit far above realistic
	// concurrency; 1024 concurrent requests is a saturated box already.
	GlobalMax int64
}

// DefaultConfig returns the production defaults (see field comments).
func DefaultConfig() Config {
	return Config{
		Login:         Rate{Rate: 0.2, Burst: 10},
		Connect:       Rate{Rate: 0.2, Burst: 10},
		V1IP:          Rate{Rate: 100, Burst: 200},
		V1Key:         Rate{Rate: 50, Burst: 100},
		RemoteChannel: Rate{Rate: 100, Burst: 200},
		Admin:         Rate{Rate: 100, Burst: 200},
		Lockout: Lockout{
			Threshold:  5,
			Base:       30 * time.Second,
			Max:        15 * time.Minute,
			IdleTTL:    15 * time.Minute,
			MaxEntries: StoreMax,
		},
		GlobalMax: 1024,
	}
}
