// Ticket #163, the half that cannot arrive over HTTP: encoding/json refuses a
// number too large for a float64 and has no spelling for NaN at all, so the
// non-finite branch of the member-weight guard is only reachable from Go — a
// caller that builds store.GroupMemberInput itself, or a bench column that
// somehow holds one. Pinned here as the pure guard it is, together with the
// ceiling's exact edges (at it: accepted; past it: refused) and the fact that
// 0/negative are NOT refusals — they mean "seed from the benchmark".
package api

import (
	"math"
	"strings"
	"testing"
)

func TestMemberWeightErr(t *testing.T) {
	cases := []struct {
		name   string
		weight float64
		want   string // "" = accepted
	}{
		{"one", 1, ""},
		{"fraction", 0.5, ""},
		{"zero seeds from the benchmark", 0, ""},
		{"negative seeds from the benchmark", -3, ""},
		{"at the ceiling", 1e12, ""},
		{"one past the ceiling", 1e12 + 1, "out of range"},
		{"the unspellable band", 1e21, "out of range"},
		{"NaN", math.NaN(), "finite"},
		{"positive infinity", math.Inf(1), "finite"},
		{"negative infinity", math.Inf(-1), "finite"},
	}
	for _, tc := range cases {
		got := memberWeightErr(7, tc.weight)
		if tc.want == "" && got != "" {
			t.Errorf("%s: accepted weight refused: %q", tc.name, got)
		}
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
	// The refusal has to be actionable on its own: which member, what bound, and
	// what to send instead.
	msg := memberWeightErr(42, 1e21)
	for _, want := range []string{"model 42", "1e12", "benchmark"} {
		if !strings.Contains(msg, want) {
			t.Errorf("range refusal %q must name %q", msg, want)
		}
	}
}
