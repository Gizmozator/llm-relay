// Scan-2 hardening batch (#48): fail-fast port shape, normalized clash
// detection, JWT_SECRET trimming, the TLS_ADDR="0" trap, and the
// half-set admin bootstrap pair.
package config

import (
	"strings"
	"testing"
)

const hardenSecret = "0123456789abcdef0123456789abcdef"

// [23] PORT/ADMIN_PORT get the same boot-time shape check TLS_PORT already
// had: PORT=80800 must not fail late inside net.Listen after the relay
// half-started, and PORT=0 silently binding a random port is never meant.
func TestLoadRejectsBadPortShape(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ key, val string }{
		{"PORT", "80800"}, {"PORT", "abc"}, {"PORT", "0"}, {"PORT", "-1"},
		{"ADMIN_PORT", "80800"}, {"ADMIN_PORT", "0"},
	} {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q must be refused at boot", tc.key, tc.val)
			}
		})
	}
	// Boundary values pass.
	t.Setenv("PORT", "1")
	t.Setenv("ADMIN_PORT", "65535")
	if _, err := Load(); err != nil {
		t.Fatalf("valid boundary ports refused: %v", err)
	}
}

// A connector binds nothing, so the port shape rule (like the clash rule)
// must stay moot there — a stale server env file must not refuse the boot.
func TestLoadHeadlessIgnoresPortShape(t *testing.T) {
	headlessEnv(t)
	t.Setenv("PORT", "80800")
	if _, err := Load(); err != nil {
		t.Fatalf("headless with a stale out-of-range PORT rejected: %v", err)
	}
}

// [ocr #48-low3] PORT/ADMIN_PORT are dead config once LISTEN_ADDR/ADMIN_ADDR
// override them: a stale non-numeric value behind an override must not
// refuse boot (it has no effect), while the OVERRIDE itself gets the
// fail-fast check (":0" / "80800" would otherwise fail late in
// ListenAndServe after the relay already bound). A service-name port
// (":http") stays legal — net.Listen resolves it.
func TestLoadPortShapeScopesToUsedValue(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Run("dead PORT behind an override", func(t *testing.T) {
		t.Setenv("PORT", "80800")
		t.Setenv("ADMIN_PORT", "abc")
		t.Setenv("LISTEN_ADDR", ":9000")
		t.Setenv("ADMIN_ADDR", ":9001")
		if _, err := Load(); err != nil {
			t.Fatalf("unused out-of-range ports refused: %v", err)
		}
	})
	t.Run("override typo refused", func(t *testing.T) {
		t.Setenv("ADMIN_ADDR", ":0")
		if _, err := Load(); err == nil {
			t.Fatal(`ADMIN_ADDR=":0" (random port) must be refused at boot`)
		}
	})
	t.Run("override out-of-range refused", func(t *testing.T) {
		t.Setenv("LISTEN_ADDR", ":80800")
		if _, err := Load(); err == nil {
			t.Fatal("LISTEN_ADDR with an out-of-range port must be refused")
		}
	})
	t.Run("override not host:port refused", func(t *testing.T) {
		t.Setenv("LISTEN_ADDR", "80800")
		if _, err := Load(); err == nil {
			t.Fatal(`LISTEN_ADDR="80800" (no host part) must be refused`)
		}
	})
	t.Run("service name allowed", func(t *testing.T) {
		t.Setenv("LISTEN_ADDR", ":http-alt")
		t.Setenv("ADMIN_ADDR", ":http")
		if _, err := Load(); err != nil {
			t.Fatalf("service-name ports (net.Listen resolves these) refused: %v", err)
		}
	})
}

// [ocr #48-low5] The clash rule models what net.Listen conflicts on, not
// spelling equality: a wildcard host and a specific host on one port name
// the same socket (binding 127.0.0.1:8080 after 0.0.0.0:8080 is EADDRINUSE).
func TestLoadClashWildcardVsSpecific(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ listen, admin string }{
		{"0.0.0.0:8080", "127.0.0.1:8080"},
		{"127.0.0.1:8080", "0.0.0.0:8080"},
		{"[::]:8080", "127.0.0.1:8080"},
	} {
		t.Run(tc.listen+"~"+tc.admin, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", tc.listen)
			t.Setenv("ADMIN_ADDR", tc.admin)
			if _, err := Load(); err == nil {
				t.Fatalf("%s + %s cannot both bind and must be refused", tc.listen, tc.admin)
			}
		})
	}
	// The TLS clash check has the same rule.
	t.Setenv("LISTEN_ADDR", "127.0.0.1:8443")
	t.Setenv("ADMIN_ADDR", ":8081")
	t.Setenv("TLS_ADDR", "0.0.0.0:8443")
	if _, err := Load(); err == nil {
		t.Fatal("TLS wildcard over the relay's specific host must be refused")
	}
}

// [24] The clash rule compares NORMALIZED addresses: LISTEN_ADDR=0.0.0.0:8080
// and ADMIN_PORT=8080 bind the same socket, and the exact-string check let
// that through into the async "address already in use" the rule exists to
// prevent.
func TestLoadClashNormalizesWildcardHosts(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ listen, admin string }{
		{"0.0.0.0:8080", ":8080"},
		{":8080", "0.0.0.0:8080"},
		{"[::]:8080", ":8080"},
	} {
		t.Run(tc.listen+"~"+tc.admin, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", tc.listen)
			t.Setenv("ADMIN_ADDR", tc.admin)
			if _, err := Load(); err == nil {
				t.Fatalf("%s and %s bind the same socket and must be refused", tc.listen, tc.admin)
			}
		})
	}
	// Distinct hosts on one port are distinct sockets and must pass.
	t.Setenv("LISTEN_ADDR", "127.0.0.1:8080")
	t.Setenv("ADMIN_ADDR", "127.0.0.2:8080")
	if _, err := Load(); err != nil {
		t.Fatalf("distinct hosts on one port refused: %v", err)
	}
	// The TLS clash check normalizes too.
	t.Setenv("LISTEN_ADDR", "0.0.0.0:8080")
	t.Setenv("ADMIN_ADDR", ":8081")
	t.Setenv("TLS_ADDR", "0.0.0.0:8081")
	if _, err := Load(); err == nil {
		t.Fatal("TLS listener on the admin socket via a wildcard host must be refused")
	}
}

// [25] JWT_SECRET is trimmed before the length check: a padded value passes
// the check today and the padding silently joins the key; a whitespace-only
// value becomes a zero-entropy HS256 key. After trimming, whitespace-only
// collapses to empty — required for a server, allowed (unused) for a
// connector.
func TestLoadTrimsJWTSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "  "+hardenSecret+"\n")
	c, err := Load()
	if err != nil {
		t.Fatalf("padded valid secret rejected: %v", err)
	}
	if c.JWTSecret != hardenSecret {
		t.Errorf("JWTSecret not trimmed: %q", c.JWTSecret)
	}
	t.Setenv("JWT_SECRET", strings.Repeat(" ", 40))
	if _, err := Load(); err == nil {
		t.Fatal("whitespace-only JWT_SECRET must not boot a server (zero-entropy key)")
	}
	headlessEnv(t)
	t.Setenv("JWT_SECRET", strings.Repeat(" ", 40))
	if _, err := Load(); err != nil {
		t.Fatalf("headless never signs a JWT, an empty-after-trim secret is fine: %v", err)
	}
}

// [26 → ocr #48-low4/6] config.Load TRIMS the admin pair (a whitespace-only
// value is the classic env-file typo and must not count as "set") but no
// longer enforces the pair itself: that rule only matters while the users
// table is empty, which only bootstrapAdmin can see (TestBootstrapAdmin…
// in the main package covers the enforcement).
func TestLoadTrimsAdminPair(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "")
	if _, err := Load(); err != nil {
		t.Fatalf("half-set pair must boot (bootstrapAdmin decides): %v", err)
	}
	t.Setenv("ADMIN_USERNAME", " \t ")
	t.Setenv("ADMIN_PASSWORD", "hunter2hunter2")
	c, err := Load()
	if err != nil {
		t.Fatalf("whitespace username rejected: %v", err)
	}
	if c.AdminUsername != "" {
		t.Errorf("ADMIN_USERNAME not trimmed: %q", c.AdminUsername)
	}
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "  ")
	c, err = Load()
	if err != nil {
		t.Fatalf("whitespace password rejected: %v", err)
	}
	if c.AdminPassword != "" {
		t.Errorf("ADMIN_PASSWORD not trimmed: %q", c.AdminPassword)
	}
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "hunter2hunter2")
	if _, err := Load(); err != nil {
		t.Fatalf("complete admin pair refused: %v", err)
	}
	// Neither set stays legal (no bootstrap, dashboard created another way).
	t.Setenv("ADMIN_USERNAME", "")
	t.Setenv("ADMIN_PASSWORD", "")
	if _, err := Load(); err != nil {
		t.Fatalf("empty admin pair (no bootstrap) refused: %v", err)
	}
	// A connector never bootstraps an admin: the pair is moot there.
	headlessEnv(t)
	t.Setenv("ADMIN_USERNAME", "root")
	if _, err := Load(); err != nil {
		t.Fatalf("headless with a stray ADMIN_USERNAME rejected: %v", err)
	}
}

// [22] The disable sentinel is TLS_PORT=0. TLS_ADDR="0" is the confusing
// trap (it becomes an opaque listen failure on "0"); refuse it and point at
// the documented spelling. When the listener IS disabled, the derived
// TLSListenAddr must not linger as ":0" (a random port) for a consumer to
// pick up.
func TestLoadTLSPortSentinel(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Setenv("TLS_ADDR", "0")
	if _, err := Load(); err == nil {
		t.Fatal(`TLS_ADDR="0" must be refused (the sentinel is TLS_PORT=0)`)
	}
	t.Setenv("TLS_ADDR", "")
	t.Setenv("TLS_PORT", "0")
	c, err := Load()
	if err != nil {
		t.Fatalf("TLS_PORT=0 rejected: %v", err)
	}
	if c.TLSListenAddr != "" {
		t.Errorf("disabled TLS listener left TLSListenAddr=%q, want empty", c.TLSListenAddr)
	}
}
