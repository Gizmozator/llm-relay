// Ticket #166: the member-weight ceiling moved out of internal/api into the
// store package (store.MaxMemberWeight + store.MemberWeightInBounds) so the
// admin doors and the federation wire path share ONE bound instead of each
// hand-copying 1e12. This pins the shared rule itself — the ceiling's exact
// edges and the non-finite refusal — so the rule both doors consult cannot
// drift silently.
package store_test

import (
	"math"
	"testing"

	"llm-relay/internal/store"
)

func TestMemberWeightInBounds(t *testing.T) {
	if store.MaxMemberWeight != 1e12 {
		t.Errorf("MaxMemberWeight = %v, want 1e12", store.MaxMemberWeight)
	}
	cases := []struct {
		name string
		w    float64
		want bool
	}{
		{"zero seeds from the benchmark", 0, true},
		{"negative seeds from the benchmark", -3, true},
		{"one", 1, true},
		{"fraction", 0.5, true},
		{"at the ceiling", 1e12, true},
		{"one past the ceiling", 1e12 + 1, false},
		{"the unspellable band", 1e21, false},
		{"far past", 1e300, false},
		{"NaN", math.NaN(), false},
		{"positive infinity", math.Inf(1), false},
		{"negative infinity", math.Inf(-1), false},
	}
	for _, tc := range cases {
		if got := store.MemberWeightInBounds(tc.w); got != tc.want {
			t.Errorf("%s: MemberWeightInBounds(%v) = %v, want %v", tc.name, tc.w, got, tc.want)
		}
	}
}
