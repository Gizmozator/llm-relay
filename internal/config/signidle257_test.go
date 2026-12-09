// #257 B.52: PROXY_BODY_IDLE_TIMEOUT_SECONDS was missing from the
// non-negative sign-check list in config.Load — its two sibling edge knobs
// (PROXY_HEAD_TIMEOUT_SECONDS, PROXY_MAX_RESPONSE_SECONDS) have been listed
// since #137, and the list's own comment states the rule the omission
// broke: "negative PROXY_*_SECONDS are indistinguishable from 0 downstream,
// dropping the tunnel-slot bounds".
//
// Mechanism verified against the live consumer, not assumed — and the ticket
// body's framing is corrected here: remote.NewEdge arms the idle timer only
// when bodyIdleTimeout > 0 (edge.go), so a negative NEVER fires an
// instantly-ending timer; it silently DISABLES the bound (indistinguishable
// from 0), which is exactly the typo class the #137 list exists to refuse at
// boot. 0 stays legal — the documented "off" value.
//
// Drives the public entry (Load) with the env set, the same shape as
// TestLoadRejectsNegativeKnobs. Old API only → RED on pristine main.
package config

import (
	"strings"
	"testing"
)

func TestLoadRejectsNegativeBodyIdleTimeout(t *testing.T) {
	t.Setenv("JWT_SECRET", hardenSecret)
	t.Setenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS", "-1")
	_, err := Load()
	if err == nil {
		t.Fatal("PROXY_BODY_IDLE_TIMEOUT_SECONDS=-1 must be refused at boot — the sibling sign-check list (#137) covers it, its omission let a silent bound-drop through (#257 B.52)")
	}
	// Same error shape as the siblings: the key named, the >= 0 rule stated.
	if !strings.Contains(err.Error(), "PROXY_BODY_IDLE_TIMEOUT_SECONDS") || !strings.Contains(err.Error(), ">= 0") {
		t.Errorf("refusal must mirror the sibling error shape (key + >= 0 rule): %v", err)
	}
	// 0 stays legal — the documented "disables the bound" value.
	t.Setenv("PROXY_BODY_IDLE_TIMEOUT_SECONDS", "0")
	c, err := Load()
	if err != nil {
		t.Fatalf("PROXY_BODY_IDLE_TIMEOUT_SECONDS=0 must stay legal (the documented off value): %v", err)
	}
	if c.ProxyBodyIdleTimeoutSec != 0 {
		t.Errorf("ProxyBodyIdleTimeoutSec = %d, want 0", c.ProxyBodyIdleTimeoutSec)
	}
}
