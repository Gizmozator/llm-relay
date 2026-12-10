// Package config loads all runtime configuration from environment variables.
package config

import (
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"llm-relay/internal/admission"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/tlscert"
)

type Config struct {
	ListenAddr      string `env:"LISTEN_ADDR"`
	Port            string `env:"PORT" envDefault:"8080"`
	AdminListenAddr string `env:"ADMIN_ADDR"`
	AdminPort       string `env:"ADMIN_PORT" envDefault:"8081"`
	DBPath          string `env:"DB_PATH" envDefault:"/data/llm-relay.db"`
	JWTSecret       string `env:"JWT_SECRET"`
	// JWTTTLRemember is the dashboard JWT lifetime for a remember-me login
	// (ticket #57): one year by default, so a checked "remember me" survives
	// weeks between visits. Revocation is the per-user token epoch
	// (users.tokens_valid_after), not the expiry: password/role change or an
	// admin sign-out-all kills such a token at the next request. Must be
	// positive; a Go duration ("8760h", "720h30m").
	JWTTTLRemember    time.Duration `env:"JWT_TTL_REMEMBER" envDefault:"8760h"`
	AdminUsername     string        `env:"ADMIN_USERNAME"`
	AdminPassword     string        `env:"ADMIN_PASSWORD"`
	TrustProxyHeaders bool          `env:"TRUST_PROXY_HEADERS" envDefault:"false"`
	// URLs advertised in the dashboard copy buttons and interpolated into
	// the agent guide, so users copy the right endpoints (behind a reverse
	// proxy these differ from the listen ports). Used verbatim — include the
	// scheme; a hostname or a plain IP:port both work (direct LAN hosting:
	// http://192.0.2.10:8080). PUBLIC_RELAY_URL is the server ROOT (e.g.
	// https://llm.example.com, no /v1); the dashboard appends /v1 where the
	// OpenAI-style base URL is shown, and the agent endpoints link off the
	// root.
	PublicRelayURL     string `env:"PUBLIC_RELAY_URL"`
	PublicDashboardURL string `env:"PUBLIC_DASHBOARD_URL"`

	// InstanceName is this relay's display name on every machine channel:
	// the federation hello/hello_ack identity (fed.Options.InstanceName) and
	// the remote-backend registry name. Peers and the version banner show it
	// instead of a raw hostname. Empty (the default) falls back to the
	// hostname, and a Docker short container ID (a bare 12-hex hostname) to
	// "llm-relay" — see version.DisplayInstance (#123). Bare-name convention
	// (no prefix), like JWT_SECRET.
	InstanceName string `env:"INSTANCE_NAME"`

	// TLS listener for machine channels (plan 2026-11-24-remote-tls-v1):
	// the relay mux is ALSO served over TLS on this port using the
	// dashboard-generated (or installed) self-signed certificate; peers pin
	// its fingerprint. The disable sentinel is TLS_PORT=0 (e.g. when a
	// reverse proxy terminates TLS instead) — an explicit TLS_ADDR="0" is
	// refused at boot. The plain relay port is untouched.
	TLSListenAddr string `env:"TLS_ADDR"`
	TLSPort       string `env:"TLS_PORT" envDefault:"8443"`

	// Headless connector mode (plan 2026-11-24-remote-backend-v1): the box
	// binds nothing and runs one job — dial a relay's /remote/v1/connect
	// and expose ENGINE_URL through it as a remote backend. When
	// HEADLESS=true, RELAY_URL, RELAY_TOKEN and ENGINE_URL are required
	// (fail-fast at config.Load); when false (the default) every var in
	// this block is ignored and behavior is unchanged. A headless box
	// needs no JWT_SECRET — it never serves the admin surface.
	// RELAY_PIN (plan 2026-11-24-remote-tls-v1) is the optional
	// sha256 fingerprint the relay cert must match — required in practice
	// for self-signed relays, empty for a CA-issued cert (proxy case).
	Headless    bool   `env:"HEADLESS" envDefault:"false"`
	RelayURL    string `env:"RELAY_URL"`
	RelayToken  string `env:"RELAY_TOKEN"`
	RelayPin    string `env:"RELAY_PIN"`
	EngineURL   string `env:"ENGINE_URL"`
	EngineToken string `env:"ENGINE_TOKEN"`
	// ProxyListen (ticket #17) opts the connector into a local edge proxy:
	// a /v1/* listener that forwards client traffic over the channel to
	// the relay (the relay authenticates each request's sk- key itself).
	// Empty (the default) keeps the connector's "binds nothing" invariant.
	// A bare port or ":port" binds 127.0.0.1; only an explicit host binds
	// elsewhere — see remote.NewEdge and the README warning.
	ProxyListen string `env:"PROXY_LISTEN"`
	// ProxyHeadTimeoutSec (ticket #62) bounds how long an edge-forwarded
	// request waits for the relay's response HEAD. The relay's proxy
	// client has no response-header timeout on purpose (non-streaming
	// generations legitimately run 10+ min), so a stalled-but-alive
	// upstream would otherwise pin the request and one of the tunnel's
	// 16 in-flight slots forever — 16 stalls wedge the backend's channel.
	// The default (15 min) sits above the longest legitimate generation;
	// 0 disables the bound (wait forever, the pre-#62 behavior). The
	// envDefault must match remote.DefaultEdgeHeadTimeout (a test guards
	// the pairing, same idiom as the rate-limit tiers). int64 + the
	// boot-time horizon bound in Load (#254): the value feeds a
	// time.Duration(x)*time.Second conversion, and the env library's
	// accidental 32-bit int cap must not carry that safety.
	ProxyHeadTimeoutSec int64 `env:"PROXY_HEAD_TIMEOUT_SECONDS" envDefault:"900"`
	// ProxyBodyIdleTimeoutSec (ticket #79) bounds silence BETWEEN body
	// bytes of an edge-forwarded response, and arms only after the first
	// byte has been forwarded: pre-first-byte silence is a legitimate
	// long non-streaming generation and stays unbounded, but a stream
	// that had started and then froze would otherwise pin one of the
	// tunnel's 16 in-flight slots forever (SSE keepalives flow every
	// 20 s at worst, non-streaming bodies arrive in one burst, so the
	// default 5 min only a true stall reaches). 0 disables the bound.
	// The envDefault must match remote.DefaultEdgeBodyIdleTimeout (a test
	// guards the pairing). int64 + Load horizon bound as above (#254).
	ProxyBodyIdleTimeoutSec int64 `env:"PROXY_BODY_IDLE_TIMEOUT_SECONDS" envDefault:"300"`
	// ProxyMaxResponseSec (ticket #79) is the hard TOTAL cap on one
	// edge-forwarded response — head wait plus body pump together. It
	// bounds what the other two cannot: an engine that sends headers
	// then freezes before the first body byte forever, and a slow-drip
	// stream that keeps resetting the idle timer. The default 1 h sits
	// above any honest generation; 0 disables the cap. The envDefault
	// must match remote.DefaultEdgeMaxResponse (a test guards the
	// pairing). int64 + Load horizon bound as above (#254).
	ProxyMaxResponseSec int64 `env:"PROXY_MAX_RESPONSE_SECONDS" envDefault:"3600"`

	// Abuse/DDoS protection tiers (ticket #18): one rate/burst pair per
	// tier plus the login lockout and the global in-flight cap. Every
	// default is non-zero and sized so normal traffic never sees a
	// 429/503; setting a tier's rate or burst to 0 turns that tier off
	// (the dev/LAN escape). The envDefault strings below must match
	// ratelimit.DefaultConfig — TestRateLimitDefaultsMatchesPackage
	// guards the pairing so the two lists cannot drift.
	RateLoginRate       float64 `env:"RATELIMIT_LOGIN_RATE" envDefault:"0.2"`
	RateLoginBurst      float64 `env:"RATELIMIT_LOGIN_BURST" envDefault:"10"`
	RateConnectRate     float64 `env:"RATELIMIT_CONNECT_RATE" envDefault:"0.2"`
	RateConnectBurst    float64 `env:"RATELIMIT_CONNECT_BURST" envDefault:"10"`
	RateV1IPRate        float64 `env:"RATELIMIT_V1_IP_RATE" envDefault:"100"`
	RateV1IPBurst       float64 `env:"RATELIMIT_V1_IP_BURST" envDefault:"200"`
	RateV1KeyRate       float64 `env:"RATELIMIT_V1_KEY_RATE" envDefault:"50"`
	RateV1KeyBurst      float64 `env:"RATELIMIT_V1_KEY_BURST" envDefault:"100"`
	RateRemoteChanRate  float64 `env:"RATELIMIT_REMOTE_CHANNEL_RATE" envDefault:"100"`
	RateRemoteChanBurst float64 `env:"RATELIMIT_REMOTE_CHANNEL_BURST" envDefault:"200"`
	RateAdminRate       float64 `env:"RATELIMIT_ADMIN_RATE" envDefault:"100"`
	RateAdminBurst      float64 `env:"RATELIMIT_ADMIN_BURST" envDefault:"200"`
	RateLockAfter       int     `env:"RATELIMIT_LOGIN_LOCK_AFTER" envDefault:"5"`
	// RateLockSeconds feeds Lockout.Base through a time.Duration(x)*time.Second
	// conversion, so it is int64 + horizon-bounded in Load (#254) rather than
	// riding the env library's accidental 32-bit int cap.
	RateLockSeconds int64 `env:"RATELIMIT_LOGIN_LOCK_SECONDS" envDefault:"30"`
	RateGlobalMax   int64 `env:"RATELIMIT_GLOBAL_MAX_INFLIGHT" envDefault:"1024"`

	// Peering (ticket #46): the per-link cap on concurrent tunneled
	// requests over one hub↔hub peering channel, enforced in BOTH
	// directions — the requests this box opens toward the partner
	// (Conn.OpenRequest) AND the requests the partner sends to this box
	// (inbound serve slots). Each partner org gets its own semaphore, so
	// this bounds one partner's in-flight load on this box as well as this
	// box's outbound load. 0 or negative falls back to the federation
	// default (fed.MaxInflight = 16); it is NOT an on/off switch (unlike the
	// rate knobs) — there is no "disable", set the number you want.
	PeerMaxInflight int `env:"RELAY_PEER_MAX_INFLIGHT" envDefault:"16"`

	// Self-service backends (ticket #35): how many backends one user may
	// own through /api/backends (the user_backends admin toggle gates the
	// surface itself; this caps a user who has it on). Negative = unlimited.
	// The toggle's own state lives in the settings table (admin Settings
	// page), not here — it is runtime config, not deployment config.
	UserBackendsMax int `env:"USER_BACKENDS_MAX" envDefault:"5"`

	// Per-model admission queue (ticket #33): the gate lives on model rows
	// that set concurrency_limit / fastpass_limit; these knobs size the
	// waiting behavior and the fast-pass windows for every gated row. The
	// envDefault strings must match admission.DefaultKnobs (a test guards
	// the pairing, same idiom as the rate-limit tiers). The four
	// seconds-valued knobs are int64 + horizon-bounded in Load (#254):
	// each feeds a time.Duration(x)*time.Second conversion, and the env
	// library's accidental 32-bit int cap must not carry that safety.
	FastpassIdleWindowSec int64 `env:"FASTPASS_IDLE_WINDOW" envDefault:"300"`
	FastpassHoldSec       int64 `env:"FASTPASS_HOLD_SECONDS" envDefault:"5"`
	QueueMaxWaiting       int64 `env:"QUEUE_MAX_WAITING" envDefault:"0"`
	QueueMaxWaitSec       int64 `env:"QUEUE_MAX_WAIT_SECONDS" envDefault:"300"`
	QueueRetryAfterSec    int64 `env:"QUEUE_RETRY_AFTER_SECONDS" envDefault:"10"`

	// Update check (ticket #86): the dashboard banner that a newer release is
	// on GitHub. UPDATE_CHECK=0 turns the outbound check off entirely (the
	// checker never runs); UPDATE_CHECK_INTERVAL is how often it re-checks.
	// The envDefault strings must match updatecheck.DefaultEnabled /
	// updatecheck.DefaultInterval (a test guards the pairing, same idiom as
	// the rate-limit tiers). The check sends no instance data (see
	// internal/updatecheck); a dev/describe build skips it regardless.
	UpdateCheck         bool          `env:"UPDATE_CHECK" envDefault:"true"`
	UpdateCheckInterval time.Duration `env:"UPDATE_CHECK_INTERVAL" envDefault:"12h"`

	// Dashboard chat page (ticket #87): the ephemeral backend-testing
	// playground. CHAT_PAGE=0/false turns the whole surface off: the chat
	// endpoints answer 404 like they do not exist and the dashboard hides
	// the page. Conversations are browser-only either way — the switch
	// exists for deployments that want no chat surface at all.
	ChatPage bool `env:"CHAT_PAGE" envDefault:"true"`
}

// AdmissionKnobs assembles the resolved queue sizing (ticket #33).
func (c *Config) AdmissionKnobs() admission.Knobs {
	return admission.Knobs{
		IdleWindow: time.Duration(c.FastpassIdleWindowSec) * time.Second,
		Holdback:   time.Duration(c.FastpassHoldSec) * time.Second,
		MaxWaiting: c.QueueMaxWaiting,
		MaxWait:    time.Duration(c.QueueMaxWaitSec) * time.Second,
		RetryAfter: time.Duration(c.QueueRetryAfterSec) * time.Second,
	}
}

// RateLimits assembles the resolved tier configuration from the environment.
// Values are passed through verbatim: a zero rate/burst (or zero global cap)
// means "tier off", which only the operator can set — Load's envDefaults
// guarantee the shipped defaults are never zero.
func (c *Config) RateLimits() ratelimit.Config {
	d := ratelimit.DefaultConfig()
	return ratelimit.Config{
		Login:         ratelimit.Rate{Rate: c.RateLoginRate, Burst: c.RateLoginBurst},
		Connect:       ratelimit.Rate{Rate: c.RateConnectRate, Burst: c.RateConnectBurst},
		V1IP:          ratelimit.Rate{Rate: c.RateV1IPRate, Burst: c.RateV1IPBurst},
		V1Key:         ratelimit.Rate{Rate: c.RateV1KeyRate, Burst: c.RateV1KeyBurst},
		RemoteChannel: ratelimit.Rate{Rate: c.RateRemoteChanRate, Burst: c.RateRemoteChanBurst},
		Admin:         ratelimit.Rate{Rate: c.RateAdminRate, Burst: c.RateAdminBurst},
		Lockout: ratelimit.Lockout{
			Threshold: c.RateLockAfter,
			Base:      time.Duration(c.RateLockSeconds) * time.Second,
			// Escalation cap and idle reset are not env-tunable: they
			// are safety shape, not sizing.
			Max:        d.Lockout.Max,
			IdleTTL:    d.Lockout.IdleTTL,
			MaxEntries: d.Lockout.MaxEntries,
		},
		GlobalMax: c.RateGlobalMax,
	}
}

// Load parses the environment and resolves the effective listen addresses.
func Load() (*Config, error) {
	c := &Config{}
	if err := env.Parse(c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// Trim the raw listen addresses before anything reads them (#137): a
	// padded value passes the empty check, then fails late in ListenAndServe
	// after the other listener already bound — the half-start these boot
	// checks exist to prevent — and addrClash degrades to exact-string
	// comparison for addresses SplitHostPort cannot parse.
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	c.AdminListenAddr = strings.TrimSpace(c.AdminListenAddr)
	// The effective listen address: LISTEN_ADDR/ADMIN_ADDR override
	// PORT/ADMIN_PORT entirely, so only the value that is actually used
	// gets the fail-fast shape check — a stale non-numeric PORT left in an
	// env file behind an override is dead config and must not refuse boot
	// (ocr #48-low3). The override itself is checked too: a typo there
	// (":0", "80800") would otherwise fail late in ListenAndServe after
	// the relay listener already bound.
	if c.ListenAddr == "" {
		c.ListenAddr = ":" + c.Port
		if !c.Headless && !validPort(c.Port) {
			return nil, fmt.Errorf("config: PORT must be a port number 1-65535 (got %q)", c.Port)
		}
	} else if !c.Headless {
		if err := checkAddrShape("LISTEN_ADDR", c.ListenAddr); err != nil {
			return nil, err
		}
	}
	if c.AdminListenAddr == "" {
		c.AdminListenAddr = ":" + c.AdminPort
		if !c.Headless && !validPort(c.AdminPort) {
			return nil, fmt.Errorf("config: ADMIN_PORT must be a port number 1-65535 (got %q)", c.AdminPort)
		}
	} else if !c.Headless {
		if err := checkAddrShape("ADMIN_ADDR", c.AdminListenAddr); err != nil {
			return nil, err
		}
	}
	// JWT_SECRET signs the dashboard/admin session tokens. A headless box
	// never binds the admin listener, so it never signs or parses a JWT and
	// needs no secret at all; a full server must have a real one. When set in
	// any mode it must clear the HS256 floor (RFC 7518: key ≥ hash output =
	// 32 bytes) — a short secret is offline-bruteforceable. Trim first: a
	// padded value passes the length check and the padding silently joins
	// the key (a trailing newline from an echo'd secret is the classic), and
	// a whitespace-only value would become a zero-entropy HS256 key. Same
	// normalization the headless block applies to its required vars.
	// INSTANCE_NAME (#123): same trim normalization as every other operator
	// string — this value rides the hello frame verbatim, and a trailing
	// newline from an echo'd .env line would render as broken chrome in
	// every peer UI (and make two operators' "hub-1" not match).
	c.InstanceName = strings.TrimSpace(c.InstanceName)
	c.JWTSecret = strings.TrimSpace(c.JWTSecret)
	// The advertised public URLs get the same trim (#137): a padded
	// PUBLIC_RELAY_URL breaks every dashboard copy button and the
	// agent-guide URL interpolation (the web only strips trailing slashes,
	// not whitespace).
	c.PublicRelayURL = strings.TrimSpace(c.PublicRelayURL)
	c.PublicDashboardURL = strings.TrimSpace(c.PublicDashboardURL)
	// Shape, same as the headless block's RELAY_URL/ENGINE_URL siblings
	// (#227 C.103): a scheme-less advertised URL boots silently and then
	// breaks every copy button and the agent-guide interpolation — the
	// exact late failure a boot check exists to prevent. The pair is
	// OPTIONAL (unset = not configured), so the rule fires only on a set
	// value; severity mirrors the siblings: refused at boot.
	for _, u := range []struct {
		key string
		val string
	}{
		{"PUBLIC_RELAY_URL", c.PublicRelayURL}, {"PUBLIC_DASHBOARD_URL", c.PublicDashboardURL},
	} {
		if u.val != "" && !strings.HasPrefix(u.val, "http://") && !strings.HasPrefix(u.val, "https://") {
			return nil, fmt.Errorf("config: %s must start with http:// or https:// (got %q)", u.key, u.val)
		}
	}
	if c.JWTSecret != "" && len(c.JWTSecret) < 32 {
		return nil, fmt.Errorf("config: JWT_SECRET must be at least 32 characters (openssl rand -hex 32)")
	}
	if !c.Headless && c.JWTSecret == "" {
		return nil, fmt.Errorf("config: JWT_SECRET is required (openssl rand -hex 32)")
	}
	// Remember-me token lifetime (#57): must be a positive duration — 0 or
	// negative would mint an instantly-expired token on the one login path
	// that promises the longest session. A malformed value already fails in
	// env.Parse (time.Duration parse error).
	if c.JWTTTLRemember <= 0 {
		return nil, fmt.Errorf("config: JWT_TTL_REMEMBER must be a positive duration (got %s)", c.JWTTTLRemember)
	}
	// Numeric-knob validation (#137 sign checks + #254 horizon bounds,
	// consolidated into ONE table in #254's fix-forward). Two hazard
	// classes, checked per knob in a single pass:
	//
	//   - SIGN: a negative value is always a typo that would reach real
	//     behavior instead of failing at boot — negative QUEUE_MAX_WAIT
	//     expires every waiter on arrival, negative FASTPASS_* make the
	//     priority window/held slot read as already elapsed (silently
	//     disabling fast-pass protection), negative PROXY_*_SECONDS are
	//     indistinguishable from 0 downstream (dropping the tunnel-slot
	//     bounds), and a negative lockout Base or Threshold silently
	//     disables the login-lockout tier (Lockout.enabled() requires
	//     both > 0). Zero stays legal wherever it is the documented
	//     "off" value.
	//   - HORIZON (bounded entries): each bounded knob feeds a
	//     time.Duration(x)*time.Second conversion downstream — this
	//     package's AdmissionKnobs/RateLimits and cmd/llm-relay's
	//     edge-proxy timeouts. Above maxSafeDurationSec the product
	//     overflows int64 and wraps NEGATIVE. Nothing capped them before;
	//     the only thing keeping the wrap out of reach was caarlos0/env
	//     parsing Go `int` fields at bit size 32 — an accident of the
	//     dependency (past 2^31-1 values died unnamed in the parser, and
	//     safely-representable values in between were refused too). The
	//     knobs are int64-typed and the horizon is checked here, named
	//     per knob, fail-fast: the bound is now the conversion's own, not
	//     the library's.
	//
	// Why ONE table: the two classes used to live in separate lists and
	// the lists DRIFTED — #257 had to add PROXY_BODY_IDLE_TIMEOUT_SECONDS
	// to the sign list after the fact, and #254's own review found
	// RATELIMIT_LOGIN_LOCK_SECONDS riding the horizon list while missing
	// from the sign list (a negative booted with the lockout tier
	// silently off). In a single enumeration a knob lands once and cannot
	// miss the second check. Count-only knobs — no Duration product
	// downstream — set bounded=false and keep the sign check alone:
	// QUEUE_MAX_WAITING since #137, RATELIMIT_LOGIN_LOCK_AFTER (a failure
	// count, still `int`-typed: its only hazard is the silent-off sign
	// class, and a huge-but-representable Threshold is harmless) since
	// this consolidation, and RATELIMIT_GLOBAL_MAX_INFLIGHT (#302 — the
	// table's last missing numeric rate-limit knob; a negative booted with
	// the server-wide shed pass-through, tier 6 silently off). Precedence
	// note: within one broken config the
	// named knob follows this table's order (the old split lists named
	// sign violations before horizon ones regardless of position).
	const maxSafeDurationSec = int64(math.MaxInt64) / int64(time.Second) // 9223372036 s ≈ 292 y
	for _, k := range []struct {
		key     string
		val     int64
		bounded bool // the value multiplies into a time.Duration downstream
	}{
		{"RATELIMIT_LOGIN_LOCK_SECONDS", c.RateLockSeconds, true},
		{"RATELIMIT_LOGIN_LOCK_AFTER", int64(c.RateLockAfter), false},
		// Count-only (#302): RateGlobalMax caps ratelimit.NewShed's in-flight
		// counter — never a time.Duration product — so NO horizon bound is owed
		// (a huge-but-representable cap is harmless; both legs pinned in
		// signshed302_test.go). The negative was the silent-off typo class:
		// NewShed(max<=0) passes every request through, and main wraps BOTH
		// muxes with that one shed (tier 6). Zero stays legal — the documented
		// off value (configuration.md, fairness.md).
		{"RATELIMIT_GLOBAL_MAX_INFLIGHT", c.RateGlobalMax, false},
		{"FASTPASS_IDLE_WINDOW", c.FastpassIdleWindowSec, true},
		{"FASTPASS_HOLD_SECONDS", c.FastpassHoldSec, true},
		{"QUEUE_MAX_WAITING", c.QueueMaxWaiting, false},
		{"QUEUE_MAX_WAIT_SECONDS", c.QueueMaxWaitSec, true},
		{"QUEUE_RETRY_AFTER_SECONDS", c.QueueRetryAfterSec, true},
		{"PROXY_HEAD_TIMEOUT_SECONDS", c.ProxyHeadTimeoutSec, true},
		{"PROXY_BODY_IDLE_TIMEOUT_SECONDS", c.ProxyBodyIdleTimeoutSec, true},
		{"PROXY_MAX_RESPONSE_SECONDS", c.ProxyMaxResponseSec, true},
	} {
		if k.val < 0 {
			return nil, fmt.Errorf("config: %s must be >= 0 (got %d)", k.key, k.val)
		}
		if k.bounded && k.val > maxSafeDurationSec {
			return nil, fmt.Errorf("config: %s must be <= %d seconds (got %d; larger values overflow a time.Duration)", k.key, maxSafeDurationSec, k.val)
		}
	}
	// A headless box has no dashboard to fix a typo in: every var the
	// connector needs must be present and non-empty at parse time, or it
	// would boot into a half-configured state it can never escape.
	if c.Headless {
		// Trim in place: a padded value passes the non-empty check but
		// would otherwise be used verbatim, surfacing later as a confusing
		// dial/probe failure. A headless box has no dashboard to fix the
		// typo, so normalize here.
		for _, req := range []struct {
			key string
			val *string
		}{
			{"RELAY_URL", &c.RelayURL}, {"RELAY_TOKEN", &c.RelayToken},
			{"ENGINE_URL", &c.EngineURL},
		} {
			v := strings.TrimSpace(*req.val)
			*req.val = v
			if v == "" {
				return nil, fmt.Errorf("config: %s is required when HEADLESS=true", req.key)
			}
		}
		// Shape, not just presence: a scheme-less URL ("localhost:8080")
		// would pass the empty check and then fail per request inside the
		// connector — the exact confusing late failure this block exists
		// to prevent.
		for _, u := range []struct {
			key string
			val string
		}{
			{"RELAY_URL", c.RelayURL}, {"ENGINE_URL", c.EngineURL},
		} {
			if !strings.HasPrefix(u.val, "http://") && !strings.HasPrefix(u.val, "https://") {
				return nil, fmt.Errorf("config: %s must start with http:// or https:// (got %q)", u.key, u.val)
			}
		}
		// Hard TLS rule (plan 2026-11-24-remote-tls-v1): the connect token
		// and all tunneled traffic ride this URL — cleartext is never
		// acceptable, and there is deliberately no opt-out. ENGINE_URL may
		// stay http: that hop is the box's own LAN/loopback.
		if !strings.HasPrefix(c.RelayURL, "https://") {
			return nil, fmt.Errorf("config: RELAY_URL must be https:// — remote connections require TLS (got %q)", c.RelayURL)
		}
		// Validate the pin at boot: a typo in a fingerprint on a box with
		// no dashboard would otherwise surface as an endless
		// handshake-failure redial loop.
		c.RelayPin = strings.TrimSpace(c.RelayPin)
		if c.RelayPin != "" {
			if _, err := tlscert.ParsePin(c.RelayPin); err != nil {
				return nil, fmt.Errorf("config: RELAY_PIN: %w", err)
			}
		}
		c.EngineToken = strings.TrimSpace(c.EngineToken)
		// The edge listener address is optional; trimmed so a padded value
		// does not fail NewEdge's host:port parse with a confusing message
		// at boot on a box nobody can open a dashboard on.
		c.ProxyListen = strings.TrimSpace(c.ProxyListen)
	}
	if !c.Headless {
		// A connector binds no listeners at all, so the clash rule is moot
		// there — refusing boot over a stale server env file's identical
		// addresses would be refusing for an irrelevant reason.
		// Comparison models what net.Listen actually conflicts on, not
		// spelling equality: same port with either side a wildcard host
		// (or the same host) cannot both bind, and the old normalized-equal
		// check let 0.0.0.0:8080 + 127.0.0.1:8080 slip through into the
		// async "address already in use" from the admin goroutine — the
		// half-started state this rule exists to prevent (ocr #48-low5).
		if addrClash(c.ListenAddr, c.AdminListenAddr) {
			return nil, fmt.Errorf("config: relay and admin listeners must not share an address (%s vs %s)", c.ListenAddr, c.AdminListenAddr)
		}
		// The bootstrap pair, trimmed like JWT_SECRET: a whitespace-only
		// value is the classic env-file typo and must not count as "set" —
		// bootstrapAdmin only tests empty, so untrimmed it would create an
		// admin literally named " " (ocr #48-low4). The half-set RULE lives
		// in bootstrapAdmin: it only matters while the users table is empty
		// (#48-low6), which config.Load cannot see.
		c.AdminUsername = strings.TrimSpace(c.AdminUsername)
		c.AdminPassword = strings.TrimSpace(c.AdminPassword)
		// TLS listener (server modes only): TLS_PORT=0 disables; anything
		// else must be a real port, checked at boot rather than at first
		// handshake. An explicit TLS_ADDR gets the same shape check the
		// other listener overrides get (#137): ":0" would silently bind a
		// random port while the boot log claims the listener is up, and a
		// port-less value ("8443", "1.2.3.4") would only fail inside the
		// TLS goroutine — the half-start these checks prevent.
		c.TLSListenAddr = strings.TrimSpace(c.TLSListenAddr)
		explicitTLS := c.TLSListenAddr != ""
		if c.TLSListenAddr == "" {
			c.TLSListenAddr = ":" + c.TLSPort
		}
		if c.TLSPort == "0" {
			// The documented disable sentinel is TLS_PORT=0. Clear the
			// derived address so no consumer can bind a leftover ":0"
			// (a random port) while believing the listener is on.
			c.TLSListenAddr = ""
		} else {
			if c.TLSListenAddr == "0" {
				return nil, fmt.Errorf(`config: TLS_ADDR must not be "0" — disable the TLS listener with TLS_PORT=0`)
			}
			if explicitTLS {
				if err := checkAddrShape("TLS_ADDR", c.TLSListenAddr); err != nil {
					return nil, err
				}
			}
			p, err := strconv.Atoi(c.TLSPort)
			if err != nil || p < 1 || p > 65535 {
				return nil, fmt.Errorf("config: TLS_PORT must be 0 (off) or a port number (got %q)", c.TLSPort)
			}
			tls := c.TLSListenAddr
			if addrClash(tls, c.ListenAddr) || addrClash(tls, c.AdminListenAddr) {
				return nil, fmt.Errorf("config: TLS listener must not share an address (%s)", c.TLSListenAddr)
			}
		}
	}
	return c, nil
}

// validPort reports whether s is a plain port number 1-65535 (the shape
// required of PORT/ADMIN_PORT when they actually build the listen address:
// there is no disable sentinel for these two — 0 silently binds a random
// port, which is never what an operator meant).
func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// checkAddrShape validates an explicit LISTEN_ADDR/ADMIN_ADDR override: it
// must parse as host:port, and a NUMERIC port must be 1-65535 (":0" silently
// binds a random port, "80800" fails late in ListenAndServe after the relay
// already bound — the half-started state the boot checks exist to prevent).
// A non-numeric port is a service name (":http"), which net.Listen resolves
// via the services database — deliberately left alone.
func checkAddrShape(key, addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("config: %s must be host:port (got %q)", key, addr)
	}
	if n, err := strconv.Atoi(port); err == nil && (n < 1 || n > 65535) {
		return fmt.Errorf("config: %s must use a port 1-65535 (got %q)", key, addr)
	}
	return nil
}

// isWildcardHost reports the hosts that bind every interface: the empty
// host (":8080"), IPv4 INADDR_ANY and IPv6 ANY (both bracket spellings as
// SplitHostPort returns them included).
func isWildcardHost(h string) bool {
	switch h {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}

// isLoopbackHost reports the spellings that name the loopback interface.
// They fold into one clash bucket (#137): "localhost" resolves to
// 127.0.0.1 or ::1 depending on the host and resolver order, so
// localhost:8080 + 127.0.0.1:8080 is the same async EADDRINUSE half-start
// the wildcard rule exists to catch (or, when Go falls through to the other
// family, an admin listener silently bound somewhere else than intended).
// The deliberate cost: 127.0.0.1 + [::1] are distinct sockets this rule
// refuses anyway — an exotic split no operator writes on purpose, and a
// visible boot error beats the async failure mode.
func isLoopbackHost(h string) bool {
	switch h {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return false
}

// addrClash reports two addresses that cannot both be bound: the same port
// with either the same host or a wildcard host on one side — after
// 0.0.0.0:8080 holds the port, binding 127.0.0.1:8080 returns EADDRINUSE.
// Distinct specific hosts on one port (127.0.0.1 vs 127.0.0.2) are distinct
// sockets and must NOT clash — except the loopback spellings, which are one
// bucket (see isLoopbackHost). An address SplitHostPort cannot parse clashes
// only with its exact string (net.Listen reports it honestly later).
func addrClash(a, b string) bool {
	ha, pa, ea := net.SplitHostPort(a)
	hb, pb, eb := net.SplitHostPort(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return pa == pb && (ha == hb || isWildcardHost(ha) || isWildcardHost(hb) ||
		(isLoopbackHost(ha) && isLoopbackHost(hb)))
}
