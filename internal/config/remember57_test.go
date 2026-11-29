// JWT_TTL_REMEMBER (ticket #57): the remember-me token lifetime knob.
package config

import (
	"testing"
	"time"
)

func TestLoadJWT_TTLRemember(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")

	// Unset (empty env falls back to envDefault): one year, matching
	// api.DefaultRememberTTL — the two defaults must not drift.
	t.Setenv("JWT_TTL_REMEMBER", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("default JWT_TTL_REMEMBER rejected: %v", err)
	}
	if c.JWTTTLRemember != 8760*time.Hour {
		t.Errorf("default JWT_TTL_REMEMBER = %v, want 8760h", c.JWTTTLRemember)
	}

	// Any positive Go duration parses verbatim.
	t.Setenv("JWT_TTL_REMEMBER", "720h30m")
	c, err = Load()
	if err != nil {
		t.Fatalf("JWT_TTL_REMEMBER=720h30m rejected: %v", err)
	}
	if c.JWTTTLRemember != 720*time.Hour+30*time.Minute {
		t.Errorf("JWT_TTL_REMEMBER = %v, want 720h30m", c.JWTTTLRemember)
	}

	// Non-positive would mint an instantly-expired "long" token: refused.
	for _, v := range []string{"0", "-1h", "-1ns"} {
		t.Setenv("JWT_TTL_REMEMBER", v)
		if _, err := Load(); err == nil {
			t.Errorf("JWT_TTL_REMEMBER=%s must be rejected", v)
		}
	}

	// Unparseable fails in env.Parse (fail-fast at boot, not per login).
	t.Setenv("JWT_TTL_REMEMBER", "banana")
	if _, err := Load(); err == nil {
		t.Error("JWT_TTL_REMEMBER=banana must be rejected")
	}
}
