// #113 effective-online fold: a borrowed row's badge is the health cache's
// per-backend verdict AND the provider's per-row stamp. The truth table
// pins all four combinations (channel × provider).
package api

import "testing"

func TestEffectiveOnlineTruthTable(t *testing.T) {
	cases := []struct {
		channel, provider, want bool
		why                     string
	}{
		{true, true, true, "healthy borrowed row: channel up, provider answers"},
		{true, false, false, "the terom case: tunnel up, provider engine down"},
		{false, true, false, "channel died; a stale online stamp must not claim online"},
		{false, false, false, "both down"},
	}
	for _, c := range cases {
		if got := effectiveOnline(c.channel, c.provider); got != c.want {
			t.Errorf("effectiveOnline(channel=%v, provider=%v) = %v, want %v (%s)",
				c.channel, c.provider, got, c.want, c.why)
		}
	}
}
