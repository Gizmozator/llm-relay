package config

// #254 overflow-clamp pins for the env-supplied seconds knobs that feed
// time.Duration(x)*time.Second conversions (this package's AdmissionKnobs
// and RateLimits, and cmd/llm-relay's edge-proxy timeouts). Pre-fix the
// knobs are plain `int` fields and caarlos0/env parses those at bit size
// 32: values past 2^31-1 die in the parser (unnamed "value out of range"),
// so the ONLY thing keeping the Duration product from wrapping negative is
// an accident of the dependency — invisible, undocumented, and gone on any
// upgrade that widens int parsing. A negative value in range silently
// disables protections (negative lockout Base kills the login-lockout
// tier; negative queue waits expire everyone on arrival).
//
// Fail-first discipline: the bound is recomputed here independently from
// MaxInt64 arithmetic (no production symbol), so these pins compile and
// run on the pristine tree. RED pre-fix: the exactly-at-boundary value
// (9223372036, safely representable) is REFUSED by the parser accident,
// and the past-boundary refusals that do happen never name the knob.

import (
	"math"
	"strings"
	"testing"
	"time"
)

// clamp254Bound is the largest whole-seconds count whose
// seconds*time.Second product still fits an int64 Duration:
// MaxInt64 / 1e9 = 9223372036 (~292 years).
const clamp254Bound = int64(math.MaxInt64) / int64(time.Second)

func TestClamp254SecondsKnobUpperBounds(t *testing.T) {
	type knob struct {
		env  string
		kind string // "admission:<field>" | "lockbase" | "field:<name>"
	}
	knobs := []knob{
		{"RATELIMIT_LOGIN_LOCK_SECONDS", "lockbase"},
		{"FASTPASS_IDLE_WINDOW", "admission:IdleWindow"},
		{"FASTPASS_HOLD_SECONDS", "admission:Holdback"},
		{"QUEUE_MAX_WAIT_SECONDS", "admission:MaxWait"},
		{"QUEUE_RETRY_AFTER_SECONDS", "admission:RetryAfter"},
		{"PROXY_HEAD_TIMEOUT_SECONDS", "field:ProxyHeadTimeoutSec"},
		{"PROXY_BODY_IDLE_TIMEOUT_SECONDS", "field:ProxyBodyIdleTimeoutSec"},
		{"PROXY_MAX_RESPONSE_SECONDS", "field:ProxyMaxResponseSec"},
	}
	load := func(t *testing.T) {
		t.Helper()
		t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	}
	checkDerived := func(t *testing.T, c *Config, k knob) {
		t.Helper()
		switch {
		case k.kind == "lockbase":
			if got := c.RateLimits().Lockout.Base; got != time.Duration(clamp254Bound)*time.Second {
				t.Errorf("Lockout.Base = %v, want the unwrapped boundary duration", got)
			}
		case strings.HasPrefix(k.kind, "admission:"):
			kn := c.AdmissionKnobs()
			var got time.Duration
			switch k.kind[len("admission:"):] {
			case "IdleWindow":
				got = kn.IdleWindow
			case "Holdback":
				got = kn.Holdback
			case "MaxWait":
				got = kn.MaxWait
			case "RetryAfter":
				got = kn.RetryAfter
			}
			if got != time.Duration(clamp254Bound)*time.Second {
				t.Errorf("%s knob derived %v, want the unwrapped boundary duration", k.env, got)
			}
		case strings.HasPrefix(k.kind, "field:"):
			// The raw field must survive the parse unwrapped.
			v, ok := fieldOf(c, k.kind[len("field:"):])
			if !ok {
				t.Fatalf("unknown field kind %q", k.kind)
			}
			if v != clamp254Bound {
				t.Errorf("%s parsed to %d, want %d", k.env, v, clamp254Bound)
			}
		}
	}
	for _, k := range knobs {
		t.Run(k.env+"/boundary-accepted-unwrapped", func(t *testing.T) {
			load(t)
			t.Setenv(k.env, "9223372036") // == clamp254Bound, exactly at the horizon
			c, err := Load()
			if err != nil {
				t.Fatalf("exactly-at-bound value refused: %v", err)
			}
			checkDerived(t, c, k)
		})
		t.Run(k.env+"/one-past-rejected", func(t *testing.T) {
			load(t)
			t.Setenv(k.env, "9223372037") // one past: the *Second product wraps negative
			_, err := Load()
			if err == nil {
				t.Fatal("one past the Duration-safe bound must be refused at boot")
			}
			if !strings.Contains(err.Error(), k.env) {
				t.Errorf("refusal must name the knob %s, got %v", k.env, err)
			}
		})
		t.Run(k.env+"/extreme-rejected", func(t *testing.T) {
			load(t)
			// 2^62: still a representable int64 (env.Parse accepts it) but
			// any seconds*time.Second product is astronomically out of range.
			t.Setenv(k.env, "4611686018427387904")
			if _, err := Load(); err == nil {
				t.Fatal("2^62 seconds must be refused — it wraps a time.Duration negative")
			}
		})
	}
}

// Sign-completeness (#254 fix-forward): the >=0 sign list and the horizon
// list were maintained as TWO enumerations and had ALREADY drifted —
// RATELIMIT_LOGIN_LOCK_SECONDS sat in the horizon list while missing from
// the sign list, so RATELIMIT_LOGIN_LOCK_SECONDS=-30 booted with the
// login-lockout tier SILENTLY OFF (Lockout.enabled() requires Base > 0,
// and Locked/Record/Clear all short-circuit on it) — the exact sign-typo
// class the sibling knobs are refused for, and a hazard the horizon list's
// own comment cites ("a negative lockout Base silently disables the
// login-lockout tier"). RATELIMIT_LOGIN_LOCK_AFTER feeds Lockout.Threshold
// through the same wiring and was in NEITHER list; a negative Threshold is
// the same silent-off. Zero must STAY legal for both: configuration.md
// documents "0 disables the lockout". The #257 precedent
// (signidle257_test.go) is the identical omission one list over.
func TestClamp254SignCompletenessLockoutKnobs(t *testing.T) {
	load := func(t *testing.T) {
		t.Helper()
		t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	}
	for _, tc := range []struct{ env, val string }{
		{"RATELIMIT_LOGIN_LOCK_SECONDS", "-30"},
		{"RATELIMIT_LOGIN_LOCK_AFTER", "-3"},
	} {
		t.Run(tc.env+"/negative-refused-named", func(t *testing.T) {
			load(t)
			t.Setenv(tc.env, tc.val)
			_, err := Load()
			if err == nil {
				t.Fatalf("%s=%s must be refused at boot — a negative silently disables the login-lockout tier (the two-list layout let it drift past the sign check)", tc.env, tc.val)
			}
			if !strings.Contains(err.Error(), tc.env) || !strings.Contains(err.Error(), ">= 0") {
				t.Errorf("refusal must mirror the sibling sign-check shape (key named + >= 0 rule), got %v", err)
			}
		})
	}
	// Contrast leg, GREEN pre-fix BY DESIGN: a knob the old sign list did
	// cover refuses identically before and after — proves the mechanism
	// existed and only the lockout entries were missing from it.
	t.Run("QUEUE_MAX_WAIT_SECONDS/negative-refused-contrast", func(t *testing.T) {
		load(t)
		t.Setenv("QUEUE_MAX_WAIT_SECONDS", "-1")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "QUEUE_MAX_WAIT_SECONDS") {
			t.Errorf("sibling contrast: QUEUE_MAX_WAIT_SECONDS=-1 must stay refused and named, got %v", err)
		}
	})
	// Zero legs, GREEN pre-fix AND post-fix BY DESIGN: the documented
	// "0 disables the lockout" escape (configuration.md) must survive the
	// sign check untouched.
	t.Run("RATELIMIT_LOGIN_LOCK_SECONDS/zero-accepted-documented-off", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_LOGIN_LOCK_SECONDS", "0")
		c, err := Load()
		if err != nil {
			t.Fatalf("RATELIMIT_LOGIN_LOCK_SECONDS=0 must stay legal (the documented off value): %v", err)
		}
		if got := c.RateLimits().Lockout.Base; got != 0 {
			t.Errorf("Lockout.Base = %v, want 0", got)
		}
	})
	t.Run("RATELIMIT_LOGIN_LOCK_AFTER/zero-accepted-documented-off", func(t *testing.T) {
		load(t)
		t.Setenv("RATELIMIT_LOGIN_LOCK_AFTER", "0")
		c, err := Load()
		if err != nil {
			t.Fatalf("RATELIMIT_LOGIN_LOCK_AFTER=0 must stay legal (the documented off value): %v", err)
		}
		if got := c.RateLimits().Lockout.Threshold; got != 0 {
			t.Errorf("Lockout.Threshold = %d, want 0", got)
		}
	})
}

// fieldOf reads a seconds-valued config field for the boundary-equality
// checks above (the int64() conversion keeps this compiling before AND
// after #254 retypes the knobs — the parser's accidental 32-bit int cap
// must not carry the safety story).
func fieldOf(c *Config, name string) (int64, bool) {
	switch name {
	case "ProxyHeadTimeoutSec":
		return int64(c.ProxyHeadTimeoutSec), true
	case "ProxyBodyIdleTimeoutSec":
		return int64(c.ProxyBodyIdleTimeoutSec), true
	case "ProxyMaxResponseSec":
		return int64(c.ProxyMaxResponseSec), true
	}
	return 0, false
}
