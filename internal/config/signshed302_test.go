// #302: RATELIMIT_GLOBAL_MAX_INFLIGHT was the ONLY numeric rate-limit knob
// missing from the consolidated validation table in config.Load — a negative
// value (the typo class every sibling is refused for) booted SILENTLY:
// ratelimit.NewShed(max<=0) builds the pass-through shape (Enter/Leave
// short-circuit on max<=0, ratelimit.go), and main wires ONE shed around
// BOTH the relay and admin muxes (tier 6, the server-wide in-flight cap),
// so a minus sign turned the last-resort protection OFF with zero signal.
// Zero must STAY legal: it is the documented off value (configuration.md's
// env matrix, fairness.md's tier table) and TestRateLimitZeroDisables
// (config_test.go) plus TestShedDisabled (ratelimit_test.go) pin both legs.
//
// This file is the #254 sign-completeness family's companion for the shed
// knob (same shape as TestClamp254SignCompletenessLockoutKnobs and the
// #257 signidle257_test.go precedent: drive the public entry with the env
// set, RED on the pristine tree). The runtime probe mirrors the #254
// fix-forward's locked-in proof idiom: not just "Load must error" but the
// silent-off CONSEQUENCE measured on the live consumer — a booted -1 feeds
// NewShed verbatim and its middleware passes every request through.
// Count-only rationale (bounded=false, no horizon bound owed): the value is
// an in-flight COUNTER cap, never a time.Duration product; a huge-but-
// representable cap is harmless, so the huge-value leg fences that decision.
//
// Old API only → compiles and runs on the pristine tree; RED pre-fix.
package config

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/ratelimit"
)

func TestSignCompletenessGlobalShedKnob(t *testing.T) {
	load := func(t *testing.T) {
		t.Helper()
		t.Setenv("JWT_SECRET", hardenSecret)
	}
	// The defect leg: a negative is a typo that must be refused at boot, in
	// the sibling sign-check shape (knob named + ">= 0" rule). RED pre-fix:
	// the knob sat outside the consolidated table, so Load ACCEPTED -1.
	t.Run("RATELIMIT_GLOBAL_MAX_INFLIGHT/negative-refused-named", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_GLOBAL_MAX_INFLIGHT", "-1")
		_, err := Load()
		if err == nil {
			t.Fatal("RATELIMIT_GLOBAL_MAX_INFLIGHT=-1 must be refused at boot — a negative silently disables the server-wide in-flight shed (the knob was the only numeric rate-limit entry missing from the consolidated validation table)")
		}
		if !strings.Contains(err.Error(), "RATELIMIT_GLOBAL_MAX_INFLIGHT") || !strings.Contains(err.Error(), ">= 0") {
			t.Errorf("refusal must mirror the sibling sign-check shape (key named + >= 0 rule), got %v", err)
		}
	})
	// Runtime probe, #254-ff locked-in-proof idiom: measure the silent-off
	// CONSEQUENCE on the live consumer, not just the Load outcome. Pre-fix
	// the whole chain fires — Load accepts -1, RateLimits() carries it
	// verbatim into NewShed, and the middleware (main wraps BOTH muxes with
	// this one shed) passes every request through: tier 6 OFF, no signal.
	// Post-fix the boot refusal closes the door before a shed is ever built.
	t.Run("RATELIMIT_GLOBAL_MAX_INFLIGHT/negative-boot-is-silent-off-runtime-probe", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_GLOBAL_MAX_INFLIGHT", "-1")
		c, err := Load()
		if err != nil {
			// Post-fix: refused at boot — the silent-off state is unreachable.
			return
		}
		if got := c.RateLimits().GlobalMax; got != -1 {
			t.Fatalf("pre-fix config carried GlobalMax = %d, want the raw -1 through to the shed wiring", got)
		}
		shed := ratelimit.NewShed(c.RateLimits().GlobalMax)
		srv := httptest.NewServer(shed.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})))
		defer srv.Close()
		// 64 sequential asks: far past any sane in-flight cap, so a live shed
		// would 503 long before the last one. All-200 IS the defect.
		for i := 0; i < 64; i++ {
			resp, err := http.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("request %d = %d, want the pass-through the negative cap produces", i, resp.StatusCode)
			}
		}
		t.Fatal("RATELIMIT_GLOBAL_MAX_INFLIGHT=-1 booted, RateLimits().GlobalMax=-1 reached NewShed, and its middleware passed all 64 requests through — the server-wide in-flight shed (tier 6) was SILENTLY OFF with no signal")
	})
	// Zero legs, GREEN pre-fix AND post-fix BY DESIGN: 0 is the documented
	// off value (configuration.md, fairness.md) and must survive the sign
	// check untouched — both as a config value and as shed semantics.
	t.Run("RATELIMIT_GLOBAL_MAX_INFLIGHT/zero-accepted-documented-off", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_GLOBAL_MAX_INFLIGHT", "0")
		c, err := Load()
		if err != nil {
			t.Fatalf("RATELIMIT_GLOBAL_MAX_INFLIGHT=0 must stay legal (the documented off value): %v", err)
		}
		if got := c.RateLimits().GlobalMax; got != 0 {
			t.Errorf("RateLimits().GlobalMax = %d, want 0", got)
		}
		if shed := ratelimit.NewShed(0); !shed.Enter() || !shed.Enter() {
			t.Fatal("NewShed(0) must pass through — the 0=off contract the sign check must not over-refuse")
		}
	})
	// Count-only fence, GREEN pre-fix AND post-fix BY DESIGN: the value is an
	// in-flight counter cap with no time.Duration product downstream, so a
	// huge-but-representable cap is harmless and NO horizon bound is owed
	// (bounded=false). This leg kills the over-broad "bounded=true" mutation:
	// with a horizon bound MaxInt64 would be refused as a Duration overflow.
	t.Run("RATELIMIT_GLOBAL_MAX_INFLIGHT/huge-representable-accepted-count-only", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_GLOBAL_MAX_INFLIGHT", "9223372036854775807") // math.MaxInt64
		c, err := Load()
		if err != nil {
			t.Fatalf("a huge-but-representable count-only cap must be accepted (no Duration product, no horizon owed): %v", err)
		}
		if got, want := c.RateLimits().GlobalMax, int64(math.MaxInt64); got != want {
			t.Errorf("RateLimits().GlobalMax = %d, want %d", got, want)
		}
	})
	// Contrast leg, GREEN pre-fix BY DESIGN: the sibling count-only knob
	// QUEUE_MAX_WAITING has been sign-refused since #137 — proves the
	// mechanism existed and only the GLOBAL_MAX_INFLIGHT entry was missing.
	t.Run("QUEUE_MAX_WAITING/negative-refused-contrast", func(t *testing.T) {
		load(t)
		t.Setenv("QUEUE_MAX_WAITING", "-1")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "QUEUE_MAX_WAITING") {
			t.Errorf("sibling contrast: QUEUE_MAX_WAITING=-1 must stay refused and named, got %v", err)
		}
	})
}
