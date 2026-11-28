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

// [26] bootstrapAdmin creates the admin only when BOTH vars are set; a
// half-set pair boots a fully public server with no admin and no dashboard
// path to create one. Refuse the typo at boot.
func TestLoadRejectsHalfSetAdmin(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "")
	if _, err := Load(); err == nil {
		t.Fatal("ADMIN_USERNAME without ADMIN_PASSWORD must be refused")
	}
	t.Setenv("ADMIN_USERNAME", "")
	t.Setenv("ADMIN_PASSWORD", "hunter2hunter2")
	if _, err := Load(); err == nil {
		t.Fatal("ADMIN_PASSWORD without ADMIN_USERNAME must be refused")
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
	// A connector never bootstraps an admin: the pair rule is moot there.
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
