package config

import (
	"os"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/admission"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/remote"
	"llm-relay/internal/updatecheck"
)

func TestLoadValidatesSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "short")
	if _, err := Load(); err == nil {
		t.Fatal("short JWT_SECRET must be rejected")
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcde") // 31 chars
	if _, err := Load(); err == nil {
		t.Fatal("31-char JWT_SECRET must be rejected (HS256 floor is 32)")
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")
	if _, err := Load(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

// #123: INSTANCE_NAME is the display name this relay advertises on every
// machine channel (fed hello/hello_ack + the remote registry). It parses into
// Config.InstanceName verbatim; unset stays empty (the caller then falls back
// to the hostname, container-ID-safe).
func TestLoadInstanceName(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("INSTANCE_NAME", " hub-1\n") // padded like an echo'd .env line
	c, err := Load()
	if err != nil {
		t.Fatalf("config with INSTANCE_NAME rejected: %v", err)
	}
	if c.InstanceName != "hub-1" {
		t.Errorf("InstanceName = %q, want %q (trimmed like every operator string)", c.InstanceName, "hub-1")
	}
	// Unset: empty, so the hostname fallback still applies downstream.
	t.Setenv("INSTANCE_NAME", "")
	c, err = Load()
	if err != nil {
		t.Fatalf("config without INSTANCE_NAME rejected: %v", err)
	}
	if c.InstanceName != "" {
		t.Errorf("InstanceName = %q, want empty when unset", c.InstanceName)
	}
}

// A full server signs dashboard/admin session JWTs, so it must have a real
// secret; an unset one is refused.
func TestLoadRequiresJWTForServer(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("JWT_SECRET must be required when HEADLESS=false")
	}
}

// A headless box never binds the admin listener, so it never signs or parses a
// JWT — JWT_SECRET is not required there.
func TestLoadHeadlessNoJWTNeeded(t *testing.T) {
	headlessEnv(t) // deliberately sets no JWT_SECRET
	c, err := Load()
	if err != nil {
		t.Fatalf("headless config without JWT_SECRET rejected: %v", err)
	}
	if c.JWTSecret != "" {
		t.Errorf("JWTSecret = %q, want empty", c.JWTSecret)
	}
}

// If a headless box DOES set JWT_SECRET it must still clear the HS256 floor —
// a short secret is never acceptable, even if it happens to go unused.
func TestLoadHeadlessRejectsShortJWT(t *testing.T) {
	headlessEnv(t)
	t.Setenv("JWT_SECRET", "tooshort")
	if _, err := Load(); err == nil {
		t.Fatal("short JWT_SECRET must be rejected even when HEADLESS=true")
	}
}

func TestLoadRejectsSharedAddr(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("LISTEN_ADDR", ":9000")
	t.Setenv("ADMIN_ADDR", ":9000")
	if _, err := Load(); err == nil {
		t.Fatal("relay and admin on the same address must be rejected")
	}
}

// headlessEnv is a complete, valid HEADLESS=true environment; each
// subtest breaks one required var. Note it sets NO JWT_SECRET: a headless
// box never serves the admin surface, so it needs none (see below).
func headlessEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HEADLESS", "true")
	t.Setenv("RELAY_URL", "https://relay.example.fi")
	t.Setenv("RELAY_TOKEN", "rb-secret-token")
	t.Setenv("ENGINE_URL", "http://localhost:8080")
}

func TestLoadHeadlessRequiresVars(t *testing.T) {
	for _, key := range []string{"RELAY_URL", "RELAY_TOKEN", "ENGINE_URL"} {
		t.Run(key+"_empty", func(t *testing.T) {
			headlessEnv(t)
			t.Setenv(key, "")
			if _, err := Load(); err == nil {
				t.Fatalf("%s must be required when HEADLESS=true", key)
			}
		})
		t.Run(key+"_whitespace", func(t *testing.T) {
			headlessEnv(t)
			t.Setenv(key, "  ")
			if _, err := Load(); err == nil {
				t.Fatalf("whitespace-only %s must be rejected when HEADLESS=true", key)
			}
		})
	}
}

func TestLoadHeadlessValid(t *testing.T) {
	headlessEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if !c.Headless || c.RelayURL != "https://relay.example.fi" ||
		c.RelayToken != "rb-secret-token" || c.EngineURL != "http://localhost:8080" {
		t.Fatalf("parsed config wrong: %+v", c)
	}
	// ENGINE_TOKEN is the only optional var in the block.
	if c.EngineToken != "" {
		t.Errorf("EngineToken = %q, want empty", c.EngineToken)
	}
	t.Setenv("ENGINE_TOKEN", "eng-key")
	c, err = Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if c.EngineToken != "eng-key" {
		t.Errorf("EngineToken = %q, want eng-key", c.EngineToken)
	}
}

// Padded required values are trimmed in place (not just for the empty check),
// so a stray space in the env does not surface later as a dial failure.
func TestLoadHeadlessTrimsRequired(t *testing.T) {
	headlessEnv(t)
	t.Setenv("RELAY_URL", "  https://relay.example.fi  ")
	t.Setenv("RELAY_TOKEN", " rb-secret-token ")
	t.Setenv("ENGINE_URL", "\thttp://localhost:8080 ")
	c, err := Load()
	if err != nil {
		t.Fatalf("padded headless config rejected: %v", err)
	}
	if c.RelayURL != "https://relay.example.fi" ||
		c.RelayToken != "rb-secret-token" ||
		c.EngineURL != "http://localhost:8080" {
		t.Errorf("values not trimmed: %q %q %q", c.RelayURL, c.RelayToken, c.EngineURL)
	}
}

// HEADLESS=false (the default) must ignore the whole headless block: an env
// without any of the new vars parses exactly as before.
func TestLoadHeadlessOffIgnoresBlock(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	c, err := Load()
	if err != nil {
		t.Fatalf("config without headless vars rejected: %v", err)
	}
	if c.Headless {
		t.Error("HEADLESS must default to false")
	}
}

// A scheme-less URL passes the non-empty check but then fails per request
// inside the connector (unsupported protocol scheme) — Load must reject the
// shape, not just the absence, because a headless box has no dashboard to
// fix the typo in.
func TestLoadHeadlessRejectsBadURLShape(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"RELAY_URL", "relay.example.fi"},
		{"RELAY_URL", "ws://relay.example.fi"},
		{"ENGINE_URL", "localhost:8080"},
		{"ENGINE_URL", "https:/relay.example.fi"},
	} {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			headlessEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q must be rejected", tc.key, tc.val)
			}
		})
	}
}

// A connector binds no listeners at all: a server env file whose relay and
// admin addresses collide must not refuse the connector boot.
func TestLoadHeadlessIgnoresAddressClash(t *testing.T) {
	headlessEnv(t)
	t.Setenv("LISTEN_ADDR", ":8080")
	t.Setenv("ADMIN_ADDR", ":8080")
	if _, err := Load(); err != nil {
		t.Fatalf("headless with colliding addresses rejected: %v", err)
	}
}

// Hard TLS rule (plan 2026-11-24-remote-tls-v1): the connector never dials
// cleartext — no opt-out exists, so an http:// RELAY_URL must refuse boot
// (the shape check alone would happily accept it).
func TestLoadHeadlessRequiresHTTPS(t *testing.T) {
	headlessEnv(t)
	t.Setenv("RELAY_URL", "http://relay.example.fi")
	if _, err := Load(); err == nil {
		t.Fatal("http:// RELAY_URL must be refused")
	}
}

// A fingerprint typo on a dashboard-less box would otherwise loop forever
// on handshake failures — ParsePin validates at boot.
func TestLoadHeadlessPinValidation(t *testing.T) {
	headlessEnv(t)
	t.Setenv("RELAY_PIN", "sha256:"+strings.Repeat("ab", 32))
	if _, err := Load(); err != nil {
		t.Fatalf("valid pin refused: %v", err)
	}
	t.Setenv("RELAY_PIN", "sha256:not-hex")
	if _, err := Load(); err == nil {
		t.Fatal("malformed RELAY_PIN must be refused")
	}
}

// TLS_PORT: 0 (off) or a real port, and never colliding with the other
// listeners — checked at boot, not at first handshake.
func TestLoadTLSPort(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.TLSPort != "8443" || c.TLSListenAddr != ":8443" {
		t.Fatalf("default TLS = %s / %s, want 8443", c.TLSPort, c.TLSListenAddr)
	}
	t.Setenv("TLS_PORT", "0")
	if c, err := Load(); err != nil || c.TLSPort != "0" {
		t.Fatalf("TLS_PORT=0: (%v, %v)", c, err)
	}
	for _, bad := range []string{"abc", "-1", "70000"} {
		t.Setenv("TLS_PORT", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("TLS_PORT=%q must be refused", bad)
		}
	}
	t.Setenv("TLS_PORT", "8080")
	if _, err := Load(); err == nil {
		t.Fatal("TLS port colliding with the relay port must be refused")
	}
}

// The envDefault strings on the RATELIMIT_* fields must equal
// ratelimit.DefaultConfig: the package owns the sizing, the env block owns
// the plumbing, and a silent drift between them would ship defaults nobody
// reviewed. This test loads a clean environment (every RATELIMIT_* var
// unset) and compares the assembled config field by field.
func TestRateLimitDefaultsMatchesPackage(t *testing.T) {
	for _, key := range []string{
		"RATELIMIT_LOGIN_RATE", "RATELIMIT_LOGIN_BURST",
		"RATELIMIT_CONNECT_RATE", "RATELIMIT_CONNECT_BURST",
		"RATELIMIT_V1_IP_RATE", "RATELIMIT_V1_IP_BURST",
		"RATELIMIT_V1_KEY_RATE", "RATELIMIT_V1_KEY_BURST",
		"RATELIMIT_REMOTE_CHANNEL_RATE", "RATELIMIT_REMOTE_CHANNEL_BURST",
		"RATELIMIT_ADMIN_RATE", "RATELIMIT_ADMIN_BURST",
		"RATELIMIT_LOGIN_LOCK_AFTER", "RATELIMIT_LOGIN_LOCK_SECONDS",
		"RATELIMIT_GLOBAL_MAX_INFLIGHT",
	} {
		if old, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { os.Setenv(key, old) })
		}
		os.Unsetenv(key)
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got, want := c.RateLimits(), ratelimit.DefaultConfig(); got != want {
		t.Errorf("env defaults drifted from ratelimit.DefaultConfig:\n got %+v\nwant %+v", got, want)
	}
}

// The admission env defaults must equal the package defaults (ticket #33):
// the queue behaves identically whether tuned by env or by the built-in
// defaults, so the two sources may never drift apart silently.
func TestAdmissionDefaultsMatchesPackage(t *testing.T) {
	for _, key := range []string{
		"FASTPASS_IDLE_WINDOW", "FASTPASS_HOLD_SECONDS",
		"QUEUE_MAX_WAITING", "QUEUE_MAX_WAIT_SECONDS", "QUEUE_RETRY_AFTER_SECONDS",
	} {
		if old, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { os.Setenv(key, old) })
		}
		os.Unsetenv(key)
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got, want := c.AdmissionKnobs(), admission.DefaultKnobs(); got != want {
		t.Errorf("admission env defaults drifted from admission.DefaultKnobs:\n got %+v\nwant %+v", got, want)
	}
}

// Explicit zeros must reach the config as zeros (0 = tier off).
func TestRateLimitZeroDisables(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")
	t.Setenv("RATELIMIT_LOGIN_RATE", "0")
	t.Setenv("RATELIMIT_GLOBAL_MAX_INFLIGHT", "0")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	lim := c.RateLimits()
	if lim.Login.Rate != 0 {
		t.Errorf("RATELIMIT_LOGIN_RATE=0 did not reach config: %+v", lim.Login)
	}
	if lim.GlobalMax != 0 {
		t.Errorf("RATELIMIT_GLOBAL_MAX_INFLIGHT=0 did not reach config: %d", lim.GlobalMax)
	}
}

// PROXY_HEAD_TIMEOUT_SECONDS (#62): the edge head-wait bound must reach the
// value main hands to remote.NewEdge, and the shipped envDefault must
// equal remote.DefaultEdgeHeadTimeout — the same pairing-guard idiom as
// TestRateLimitDefaultsMatchesPackage (drift would ship an unreviewed
// default for the one timer standing between a stalled engine and a
// wedged tunnel).
func TestEdgeHeadTimeoutKnob(t *testing.T) {
	if old, ok := os.LookupEnv("PROXY_HEAD_TIMEOUT_SECONDS"); ok {
		t.Cleanup(func() { os.Setenv("PROXY_HEAD_TIMEOUT_SECONDS", old) })
	}
	os.Unsetenv("PROXY_HEAD_TIMEOUT_SECONDS")
	headlessEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if got := time.Duration(c.ProxyHeadTimeoutSec) * time.Second; got != remote.DefaultEdgeHeadTimeout {
		t.Errorf("env default %v drifted from remote.DefaultEdgeHeadTimeout %v",
			got, remote.DefaultEdgeHeadTimeout)
	}
	t.Setenv("PROXY_HEAD_TIMEOUT_SECONDS", "42")
	c, err = Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if c.ProxyHeadTimeoutSec != 42 {
		t.Errorf("PROXY_HEAD_TIMEOUT_SECONDS=42 did not reach config: %d", c.ProxyHeadTimeoutSec)
	}
	// 0 is the documented escape hatch (no head bound) and must survive.
	t.Setenv("PROXY_HEAD_TIMEOUT_SECONDS", "0")
	c, err = Load()
	if err != nil {
		t.Fatalf("PROXY_HEAD_TIMEOUT_SECONDS=0 rejected: %v", err)
	}
	if c.ProxyHeadTimeoutSec != 0 {
		t.Errorf("PROXY_HEAD_TIMEOUT_SECONDS=0 did not reach config: %d", c.ProxyHeadTimeoutSec)
	}
}

// PROXY_BODY_IDLE_TIMEOUT_SECONDS (#79): the edge inter-chunk idle bound
// must reach the value main hands to remote.NewEdge, and the shipped
// envDefault must equal remote.DefaultEdgeBodyIdleTimeout — same
// pairing-guard idiom as TestEdgeHeadTimeoutKnob.
func TestEdgeBodyIdleTimeoutKnob(t *testing.T) {
	if old, ok := os.LookupEnv("PROXY_BODY_IDLE_TIMEOUT_SECONDS"); ok {
		t.Cleanup(func() { os.Setenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS", old) })
	}
	os.Unsetenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS")
	headlessEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if got := time.Duration(c.ProxyBodyIdleTimeoutSec) * time.Second; got != remote.DefaultEdgeBodyIdleTimeout {
		t.Errorf("env default %v drifted from remote.DefaultEdgeBodyIdleTimeout %v",
			got, remote.DefaultEdgeBodyIdleTimeout)
	}
	t.Setenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS", "42")
	c, err = Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if c.ProxyBodyIdleTimeoutSec != 42 {
		t.Errorf("PROXY_BODY_IDLE_TIMEOUT_SECONDS=42 did not reach config: %d", c.ProxyBodyIdleTimeoutSec)
	}
	// 0 is the documented escape hatch (no idle bound) and must survive.
	t.Setenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS", "0")
	c, err = Load()
	if err != nil {
		t.Fatalf("PROXY_BODY_IDLE_TIMEOUT_SECONDS=0 rejected: %v", err)
	}
	if c.ProxyBodyIdleTimeoutSec != 0 {
		t.Errorf("PROXY_BODY_IDLE_TIMEOUT_SECONDS=0 did not reach config: %d", c.ProxyBodyIdleTimeoutSec)
	}
}

// PROXY_MAX_RESPONSE_SECONDS (#79): the edge whole-response cap must
// reach the value main hands to remote.NewEdge, and the shipped
// envDefault must equal remote.DefaultEdgeMaxResponse — same
// pairing-guard idiom.
func TestEdgeMaxResponseKnob(t *testing.T) {
	if old, ok := os.LookupEnv("PROXY_MAX_RESPONSE_SECONDS"); ok {
		t.Cleanup(func() { os.Setenv("PROXY_MAX_RESPONSE_SECONDS", old) })
	}
	os.Unsetenv("PROXY_MAX_RESPONSE_SECONDS")
	headlessEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if got := time.Duration(c.ProxyMaxResponseSec) * time.Second; got != remote.DefaultEdgeMaxResponse {
		t.Errorf("env default %v drifted from remote.DefaultEdgeMaxResponse %v",
			got, remote.DefaultEdgeMaxResponse)
	}
	t.Setenv("PROXY_MAX_RESPONSE_SECONDS", "42")
	c, err = Load()
	if err != nil {
		t.Fatalf("valid headless config rejected: %v", err)
	}
	if c.ProxyMaxResponseSec != 42 {
		t.Errorf("PROXY_MAX_RESPONSE_SECONDS=42 did not reach config: %d", c.ProxyMaxResponseSec)
	}
	// 0 is the documented escape hatch (no total cap) and must survive.
	t.Setenv("PROXY_MAX_RESPONSE_SECONDS", "0")
	c, err = Load()
	if err != nil {
		t.Fatalf("PROXY_MAX_RESPONSE_SECONDS=0 rejected: %v", err)
	}
	if c.ProxyMaxResponseSec != 0 {
		t.Errorf("PROXY_MAX_RESPONSE_SECONDS=0 did not reach config: %d", c.ProxyMaxResponseSec)
	}
}

// UPDATE_CHECK / UPDATE_CHECK_INTERVAL (#86): the shipped envDefaults must
// equal updatecheck.DefaultEnabled / DefaultInterval — the same pairing-guard
// idiom as the rate-limit tiers, so the two sources can never drift apart
// silently. Explicit values must reach the config verbatim (0/false turns the
// check off; a shorter interval re-checks sooner).
func TestUpdateCheckKnobs(t *testing.T) {
	for _, key := range []string{"UPDATE_CHECK", "UPDATE_CHECK_INTERVAL"} {
		if old, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { os.Setenv(key, old) })
		}
		os.Unsetenv(key)
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")

	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.UpdateCheck != updatecheck.DefaultEnabled {
		t.Errorf("UPDATE_CHECK default %v drifted from updatecheck.DefaultEnabled %v",
			c.UpdateCheck, updatecheck.DefaultEnabled)
	}
	if c.UpdateCheckInterval != updatecheck.DefaultInterval {
		t.Errorf("UPDATE_CHECK_INTERVAL default %v drifted from updatecheck.DefaultInterval %v",
			c.UpdateCheckInterval, updatecheck.DefaultInterval)
	}

	// Explicit off + a shorter interval must reach the config verbatim.
	t.Setenv("UPDATE_CHECK", "0")
	t.Setenv("UPDATE_CHECK_INTERVAL", "6h")
	c, err = Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.UpdateCheck {
		t.Error("UPDATE_CHECK=0 did not reach config (still enabled)")
	}
	if c.UpdateCheckInterval != 6*time.Hour {
		t.Errorf("UPDATE_CHECK_INTERVAL=6h did not reach config: %v", c.UpdateCheckInterval)
	}
}

// CHAT_PAGE (#87): the dashboard chat page ships ON — the documented default
// in configuration.md is "true", and this test is the pairing guard for that
// number. Explicit off (0/false) must reach the config so the chat endpoints
// answer 404 and the page hides.
func TestChatPageKnob(t *testing.T) {
	if old, ok := os.LookupEnv("CHAT_PAGE"); ok {
		t.Cleanup(func() { os.Setenv("CHAT_PAGE", old) })
	}
	os.Unsetenv("CHAT_PAGE")
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PORT", "8080")
	t.Setenv("ADMIN_PORT", "8081")

	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !c.ChatPage {
		t.Error("CHAT_PAGE default must be true (the documented shipped default)")
	}
	t.Setenv("CHAT_PAGE", "0")
	c, err = Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.ChatPage {
		t.Error("CHAT_PAGE=0 did not reach config (chat page still enabled)")
	}
}
