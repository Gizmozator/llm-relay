// Ticket #238 (#163 follow-up): the group-weight bound added by #163 refuses
// weights ABOVE the ceiling and non-finite ones, but a positive SUBNORMAL
// (< 2^-1022) is finite and tiny, so it rode straight through the door and
// stored: an enabled member with effectively-zero routing share. These pins
// drive the REAL doors (the same HTTP surfaces #163's pins use): a submitted
// subnormal weight, the seed path from a subnormal bench row, and the
// over-broad guards (the floor itself and a tiny-but-normal weight must
// still store, verbatim). The last function seals the ticket's headline
// class — concurrency limits — which Go's types already protect (every
// concurrency_limit is int64 and encoding/json refuses a float-shaped
// number for an integer field); it is GREEN at base by design, a seal leg
// rather than a regression leg, disclosed as such.
package api_test

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// A submitted subnormal weight is refused at the group door, writes nothing,
// and the lowest LEGITIMATE weights still store verbatim.
func TestAdminGroupMemberWeightSubnormalRefused(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "subnormal-model")
	g := createGroup(t, e, tok, "subnormal")

	// Baseline member, so "a refused PATCH writes nothing" is observable.
	if code, msg := patchGroup(t, e, tok, g.ID,
		fmt.Sprintf(`[{"model_id":%d,"weight":7}]`, m.ID)); code != http.StatusOK {
		t.Fatalf("baseline member = %d (%s), want 200", code, msg)
	}

	// The #238 class. %v is the shortest round-trip spelling, so each request
	// carries the exact double (5e-324, 1e-320, and the ulp below the floor).
	// Pre-fix all three stored (200) — the defect this ticket pins.
	for _, bad := range []float64{
		math.SmallestNonzeroFloat64,
		1e-320,
		math.Float64frombits((1 << 52) - 1),
	} {
		code, msg := patchGroup(t, e, tok, g.ID,
			fmt.Sprintf(`[{"model_id":%d,"weight":%v}]`, m.ID, bad))
		if code != http.StatusBadRequest {
			t.Errorf("subnormal weight %v = %d (%s), want 400", bad, code, msg)
			continue
		}
		if !strings.Contains(msg, "out of range") ||
			!strings.Contains(msg, fmt.Sprintf("model %d", m.ID)) {
			t.Errorf("subnormal weight %v message = %q, want the named range refusal", bad, msg)
		}
	}
	if w := memberWeights(t, e, tok, g.ID)[m.ID]; w != 7 {
		t.Errorf("stored weight after subnormal refusals = %v, want the untouched 7", w)
	}

	// Over-broad guards: the floor itself (the smallest normal float64) and a
	// tiny-but-normal weight are honest numbers an operator can mean and the
	// parser can spell — refusing them would be the #238 fix overshooting.
	for _, good := range []float64{
		math.Float64frombits(1 << 52), // 2^-1022, the floor
		1e-300,                        // tiny but normal
		0.5,
	} {
		code, msg := patchGroup(t, e, tok, g.ID,
			fmt.Sprintf(`[{"model_id":%d,"weight":%v}]`, m.ID, good))
		if code != http.StatusOK {
			t.Errorf("legitimate weight %v = %d (%s), want 200", good, code, msg)
			continue
		}
		if w := memberWeights(t, e, tok, g.ID)[m.ID]; w != good {
			t.Errorf("stored weight = %v, want %v verbatim", w, good)
		}
	}
}

// The seed half of the same door: a bench_tok_per_s that is itself subnormal
// (a legacy row, a straight store write, a door that predates this bound)
// must not become a member weight through a blank-weight PATCH — the guard
// runs on the EFFECTIVE weight (#163). A tiny-but-normal bench still seeds.
func TestAdminGroupSeedFromSubnormalBenchRefused(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	sub := newCatalogModel(t, e, "node-a", "subnormal-bench")
	normal := newCatalogModel(t, e, "node-b", "normal-bench")
	if err := store.UpdateModelMeta(e.db, sub.ID, nil, nil, nil,
		ptrF(math.SmallestNonzeroFloat64), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateModelMeta(e.db, normal.ID, nil, nil, nil,
		ptrF(1e-300), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	g := createGroup(t, e, tok, "seed-subnormal")

	code, msg := patchGroup(t, e, tok, g.ID, fmt.Sprintf(`[{"model_id":%d}]`, sub.ID))
	if code != http.StatusBadRequest || !strings.Contains(msg, "out of range") {
		t.Errorf("seed from a subnormal bench = %d (%s), want 400 out of range", code, msg)
	}

	// Over-broad guard on the seed path: a tiny-but-NORMAL bench is a real
	// (if extreme) speed and still seeds verbatim.
	code, msg = patchGroup(t, e, tok, g.ID, fmt.Sprintf(`[{"model_id":%d}]`, normal.ID))
	if code != http.StatusOK {
		t.Errorf("seed from a 1e-300 bench = %d (%s), want 200", code, msg)
	} else if w := memberWeights(t, e, tok, g.ID)[normal.ID]; w != 1e-300 {
		t.Errorf("seeded weight = %v, want the bench value verbatim", w)
	}
}

// The ticket's headline class — concurrency limits — is sealed by Go's
// types: every concurrency_limit field is int64, and encoding/json refuses a
// float-shaped number (1e-320 included) for an integer field, so a subnormal
// cannot ride that door at all. GREEN at base BY DESIGN (a seal, not a
// regression); the control leg proves the door answers, so the 400 is never
// vacuous. The day a limit widens to float64, this leg goes red instead of
// the store quietly gaining a zombie capacity.
func TestAdminConcurrencyLimitCannotCarrySubnormal(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "concurrency-model")

	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"concurrency_limit":1e-320}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("subnormal concurrency_limit = %d, want 400 (int64 refuses float-shaped JSON)",
			resp.StatusCode)
	}
	resp.Body.Close()

	resp2 := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"concurrency_limit":8}`, tok)
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("honest concurrency_limit = %d, want 200 (the seal must not be a dead door)",
			resp2.StatusCode)
	}
	resp2.Body.Close()
}
