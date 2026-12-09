// #227 C.103: PUBLIC_RELAY_URL / PUBLIC_DASHBOARD_URL were trimmed but never
// shape-checked — a scheme-less advertised URL booted silently and then broke
// every dashboard copy button and the agent-guide interpolation (the file's
// own comment says so). The headless block's RELAY_URL/ENGINE_URL siblings
// already refuse a scheme-less value AT BOOT; the advertised pair mirrors
// that severity: a SET value must start with http:// or https://, unset stays
// legal (not configured).
package config

import "testing"

func TestLoadPublicURLsRequireScheme(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("PUBLIC_RELAY_URL", "")
	t.Setenv("PUBLIC_DASHBOARD_URL", "")

	// Unset stays legal: empty means "not configured".
	if _, err := Load(); err != nil {
		t.Fatalf("unset public URLs must load: %v", err)
	}

	for _, bad := range []string{"relay.example.com", "192.0.2.10:8080", "//relay.example.fi", "ftp://relay.example.fi"} {
		t.Setenv("PUBLIC_RELAY_URL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("PUBLIC_RELAY_URL=%q loaded without a scheme check", bad)
		}
		t.Setenv("PUBLIC_RELAY_URL", "")
		t.Setenv("PUBLIC_DASHBOARD_URL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("PUBLIC_DASHBOARD_URL=%q loaded without a scheme check", bad)
		}
		t.Setenv("PUBLIC_DASHBOARD_URL", "")
	}

	// Both honest schemes load — including the plain-IP LAN shape the docs recommend.
	for _, good := range []string{"https://relay.example.fi", "http://192.0.2.10:8080"} {
		t.Setenv("PUBLIC_RELAY_URL", good)
		t.Setenv("PUBLIC_DASHBOARD_URL", good)
		if _, err := Load(); err != nil {
			t.Fatalf("valid advertised URL %q refused: %v", good, err)
		}
	}
}
