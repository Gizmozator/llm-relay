// Scan-3 hardening batch (#137): sign validation on the queue/proxy int
// knobs, trim normalization for the public URLs and raw listen addresses,
// the TLS_ADDR shape check, and loopback aliases in clash detection.
package config

import "testing"

// [REAL] None of these int knobs were validated for sign, and negative
// values reach real behavior (expired-on-arrival queue deadlines, elapsed
// fast-pass windows, dropped tunnel bounds) instead of failing at boot.
func TestLoadRejectsNegativeKnobs(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ key, val string }{
		{"FASTPASS_IDLE_WINDOW", "-1"},
		{"FASTPASS_HOLD_SECONDS", "-1"},
		{"QUEUE_MAX_WAITING", "-1"},
		{"QUEUE_MAX_WAIT_SECONDS", "-300"},
		{"QUEUE_RETRY_AFTER_SECONDS", "-10"},
		{"PROXY_HEAD_TIMEOUT_SECONDS", "-1"},
		{"PROXY_MAX_RESPONSE_SECONDS", "-1"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%s must be refused at boot", tc.key, tc.val)
			}
		})
	}
	// 0 stays legal (the documented "off" value for several of these).
	t.Setenv("QUEUE_MAX_WAITING", "0")
	t.Setenv("FASTPASS_HOLD_SECONDS", "0")
	if _, err := Load(); err != nil {
		t.Fatalf("zero values must stay legal: %v", err)
	}
}

// [REAL] Trim normalization covered INSTANCE_NAME/JWT_SECRET/admin/headless
// but not the two advertised URLs or the raw listen addresses: a padded
// PUBLIC_RELAY_URL breaks every dashboard copy button, and a padded
// LISTEN_ADDR fails late in ListenAndServe after the other listener bound.
func TestLoadTrimsURLsAndAddrs(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Setenv("PUBLIC_RELAY_URL", " https://relay.example.fi\n")
	t.Setenv("PUBLIC_DASHBOARD_URL", "https://dash.example.fi ")
	t.Setenv("LISTEN_ADDR", " :9100 ")
	t.Setenv("ADMIN_ADDR", " :9101\n")
	c, err := Load()
	if err != nil {
		t.Fatalf("padded values must load after trimming: %v", err)
	}
	if c.PublicRelayURL != "https://relay.example.fi" || c.PublicDashboardURL != "https://dash.example.fi" {
		t.Fatalf("public URLs not trimmed: %q / %q", c.PublicRelayURL, c.PublicDashboardURL)
	}
	if c.ListenAddr != ":9100" || c.AdminListenAddr != ":9101" {
		t.Fatalf("listen addrs not trimmed: %q / %q", c.ListenAddr, c.AdminListenAddr)
	}
}

// [REAL] TLS_ADDR was the only listener address with no shape check: ":0"
// silently bound a random port while the log line claimed the listener was
// up, and a port-less value failed only inside the TLS goroutine.
func TestLoadTLSAddrShape(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ addr, why string }{
		{":0", "random port"},
		{"8443", "missing port"},
		{"1.2.3.4", "missing port"},
		{"1.2.3.4:99999", "port out of range"},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			t.Setenv("TLS_ADDR", tc.addr)
			if _, err := Load(); err == nil {
				t.Fatalf("TLS_ADDR=%q (%s) must be refused at boot", tc.addr, tc.why)
			}
		})
	}
	// A valid explicit address passes and survives.
	t.Setenv("TLS_ADDR", "1.2.3.4:8443")
	c, err := Load()
	if err != nil {
		t.Fatalf("valid TLS_ADDR refused: %v", err)
	}
	if c.TLSListenAddr != "1.2.3.4:8443" {
		t.Fatalf("TLSListenAddr = %q", c.TLSListenAddr)
	}
	// TLS_PORT=0 still disables regardless of TLS_ADDR shape.
	t.Setenv("TLS_PORT", "0")
	t.Setenv("TLS_ADDR", "nonsense")
	c, err = Load()
	if err != nil {
		t.Fatalf("TLS_PORT=0 must disable without shape-checking TLS_ADDR: %v", err)
	}
	if c.TLSListenAddr != "" {
		t.Fatalf("TLS addr = %q, want cleared", c.TLSListenAddr)
	}
}

// [REAL] addrClash treated any non-wildcard host as a distinct socket, so
// localhost/127.0.0.1/::1 aliases slipped through the exact check that
// exists to prevent the async EADDRINUSE half-start.
func TestLoadClashLoopbackAliases(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	for _, tc := range []struct{ a, b string }{
		{"127.0.0.1:8080", "localhost:8080"},
		{"localhost:8080", "127.0.0.1:8080"},
		{"localhost:8080", "[::1]:8080"},
	} {
		t.Run(tc.a+" vs "+tc.b, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", tc.a)
			t.Setenv("ADMIN_ADDR", tc.b)
			if _, err := Load(); err == nil {
				t.Fatalf("%s + %s must clash at boot", tc.a, tc.b)
			}
		})
	}
	// Distinct non-loopback hosts on one port stay legal.
	t.Setenv("LISTEN_ADDR", "127.0.0.1:8080")
	t.Setenv("ADMIN_ADDR", "127.0.0.2:8080")
	if _, err := Load(); err != nil {
		t.Fatalf("distinct loopback-subnet hosts must not clash: %v", err)
	}
}
