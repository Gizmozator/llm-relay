// Ticket #238 (#163 follow-up): the shared member-weight bound refused
// non-finite values and weights above the ceiling, but a positive SUBNORMAL
// (< 2^-1022 — e.g. 1e-320 from a decimal-point typo, or 5e-324 at the very
// bottom of the range) is finite and <= MaxMemberWeight, so it stored happily:
// an ENABLED member whose HRW routing share rounds to zero — a zombie row no
// operator chooses on purpose. The web parser already refuses that band
// client-side (web/src/numinput.ts, MIN_NORMAL), so the open door is the
// server itself: hand-built JSON clients, Go callers and peer frames.
// This pins the LOWER edge of the shared predicate beside the #166 ceiling
// pin — one bound, both doors (admin + federation wire) consult it — and the
// over-broad guards that keep the fix narrow: zero/negative keep their
// "seed from the benchmark" meaning, and a tiny-but-NORMAL weight (full
// precision, an operator's deliberate near-zero share) stays storable.
// Every value below is derived independently of the fix (bit patterns,
// literals), never by referencing the constant under test.
package store_test

import (
	"math"
	"testing"

	"llm-relay/internal/store"
)

func TestMemberWeightInBoundsRejectsSubnormals(t *testing.T) {
	// The band's edges, derived without store.MinMemberWeight:
	//   smallest normal float64 = 2^-1022 = bits 1<<52 (exponent field = 1)
	//   largest  subnormal      = one ulp below that = bits (1<<52)-1
	minNormal := math.Float64frombits(1 << 52)
	maxSubnormal := math.Float64frombits((1 << 52) - 1)

	cases := []struct {
		name string
		w    float64
		want bool
	}{
		// --- the #238 class: positive subnormals are refused ---
		{"smallest subnormal", math.SmallestNonzeroFloat64, false},
		{"largest subnormal, one ulp below the floor", maxSubnormal, false},
		{"decimal-point typo scale", 1e-320, false},
		{"typo scale near the floor", math.Nextafter(maxSubnormal, 0), false},

		// --- over-broad guards: everything else survives exactly as before ---
		{"the floor itself (smallest normal) survives", minNormal, true},
		{"tiny but normal survives", 1e-300, true},
		{"fraction", 0.5, true},
		{"one", 1, true},
		{"at the ceiling", 1e12, true},
		{"zero still seeds from the benchmark", 0, true},
		{"negative zero still seeds", math.Copysign(0, -1), true},
		{"negative still seeds", -3, true},
		{"negative subnormal keeps its seed meaning", -math.SmallestNonzeroFloat64, true},

		// --- the #166 refusals are unchanged by the rewrite ---
		{"one past the ceiling", 1e12 + 1, false},
		{"the unspellable band", 1e21, false},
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

// The exported floor must BE the smallest normal float64, exactly — the
// spelling in fedmaterialize.go is a decimal literal, and a drift here would
// silently move the whole band's lower edge. Rides with the fix (#255's
// forced-inversion pattern, disclosed): store.MinMemberWeight does not
// exist before it, so this leg cannot fail first.
func TestMinMemberWeightConstant(t *testing.T) {
	if store.MinMemberWeight != math.Float64frombits(1<<52) {
		t.Errorf("MinMemberWeight = %v (%#016x), want the smallest normal float64 2^-1022 (%#016x)",
			store.MinMemberWeight, math.Float64bits(store.MinMemberWeight),
			math.Float64bits(math.Float64frombits(1<<52)))
	}
	if !(store.MinMemberWeight > 0 && store.MinMemberWeight < store.MaxMemberWeight) {
		t.Errorf("band inverted: MinMemberWeight %v, MaxMemberWeight %v",
			store.MinMemberWeight, store.MaxMemberWeight)
	}
}
