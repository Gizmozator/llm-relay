// Ticket #163: a stored group member weight of >= 1e21 made the whole group
// uneditable — the web number parser refuses a value whose fixed spelling names
// a different double (#140's refusal, which stays), and the member PATCH
// replaces the ENTIRE member list, so one such weight blocked every membership
// edit. The fix bounds the value where it is created: the API refuses a weight
// (or a bench_tok_per_s, which a blank weight seeds from) above
// store.MaxMemberWeight (#166 moved the bound out of the api package so the
// federation wire path enforces the same number — one ceiling, not two).
//
// The ceiling lives at the doors that create the value, never in the parser —
// see web/src/numinput.ts.
package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// patchGroup sends a member PATCH and hands back the status + error message.
func patchGroup(t *testing.T, e *testEnv, tok string, groupID int64, members string) (int, string) {
	t.Helper()
	resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", groupID), `{"members":`+members+`}`, tok)
	code := resp.StatusCode
	msg := errMessage(t, resp)
	return code, msg
}

// memberWeights reads back the stored weights of one group, keyed by model id.
func memberWeights(t *testing.T, e *testEnv, tok string, groupID int64) map[int64]float64 {
	t.Helper()
	code, g := getGroup(t, e, tok, groupID)
	if code != http.StatusOK {
		t.Fatalf("get group = %d, want 200", code)
	}
	out := map[int64]float64{}
	for _, m := range g.Members {
		out[m.ModelID] = m.Weight
	}
	return out
}

// A weight at or below the ceiling is accepted and stored verbatim; above it is
// refused with a message that names the bound and the seed alternative.
func TestAdminGroupMemberWeightCeiling(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "ceiling-model")
	g := createGroup(t, e, tok, "ceiling")

	for _, body := range []string{`[{"model_id":%d,"weight":1000000000000}]`,
		`[{"model_id":%d,"weight":1e12}]`,
		`[{"model_id":%d,"weight":1}]`,
		`[{"model_id":%d,"weight":0.5}]`} {
		code, msg := patchGroup(t, e, tok, g.ID, fmt.Sprintf(body, m.ID))
		if code != http.StatusOK {
			t.Errorf("weight %s = %d (%s), want 200", body, code, msg)
		}
	}
	if w := memberWeights(t, e, tok, g.ID)[m.ID]; w != 0.5 {
		t.Errorf("stored weight = %v, want the accepted 0.5", w)
	}

	// Above the ceiling: refused, and the refusal says what to do instead.
	// 1000000000001 is the smallest integer past it; 1e21/1e23 are the values
	// the editor cannot spell back — the ones this ticket is about.
	for _, bad := range []string{"1000000000001", "1e13", "1e21", "1.5e21", "1e23"} {
		code, msg := patchGroup(t, e, tok, g.ID,
			fmt.Sprintf(`[{"model_id":%d,"weight":%s}]`, m.ID, bad))
		if code != http.StatusBadRequest {
			t.Errorf("weight %s = %d, want 400", bad, code)
			continue
		}
		if !strings.Contains(msg, "out of range") || !strings.Contains(msg, "1e12") {
			t.Errorf("weight %s message = %q, want the named range error", bad, msg)
		}
		if !strings.Contains(msg, fmt.Sprintf("model %d", m.ID)) {
			t.Errorf("weight %s message = %q, want it to name the member", bad, msg)
		}
	}
	// A refused PATCH writes nothing: the group keeps the last accepted weight
	// (the whole list is replaced only when the whole list is valid).
	if w := memberWeights(t, e, tok, g.ID)[m.ID]; w != 0.5 {
		t.Errorf("stored weight after refusals = %v, want the untouched 0.5", w)
	}

	// One bad member blocks the whole replace-set — but it is refused with the
	// range error, so the operator learns which row to fix instead of finding
	// an unspellable weight stored on return.
	m2 := newCatalogModel(t, e, "node-b", "ceiling-model-b")
	code, msg := patchGroup(t, e, tok, g.ID,
		fmt.Sprintf(`[{"model_id":%d,"weight":2},{"model_id":%d,"weight":1e21}]`, m.ID, m2.ID))
	if code != http.StatusBadRequest || !strings.Contains(msg, fmt.Sprintf("model %d", m2.ID)) {
		t.Errorf("mixed members = %d %q, want 400 naming the absurd row", code, msg)
	}
	if got := memberWeights(t, e, tok, g.ID); len(got) != 1 {
		t.Errorf("members after refusal = %v, want the original single member", got)
	}
}

// 0 and negative keep their meaning: "seed this member from the model's
// benchmark speed" (#163 must not change that). The seeded value is bounded too,
// so a bench speed that is itself absurd cannot create an unspellable weight.
func TestAdminGroupWeightSeedStaysWithinCeiling(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	fast := newCatalogModel(t, e, "node-a", "seed-fast")
	legacy := newCatalogModel(t, e, "node-b", "seed-legacy")
	plain := newCatalogModel(t, e, "node-c", "seed-plain")
	// fast: a bench speed exactly at the ceiling; legacy: the absurd speed a row
	// written before this bound (or straight into the store) can hold; plain:
	// never measured, so its seed falls back to 1.
	if err := store.UpdateModelMeta(e.db, fast.ID, nil, nil, nil, ptrF(1e12), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateModelMeta(e.db, legacy.ID, nil, nil, nil, ptrF(1e21), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	g := createGroup(t, e, tok, "seed")

	// The absurd seed is refused even though the request sent no weight at all:
	// the guard runs on the EFFECTIVE weight, not only the submitted one.
	code, msg := patchGroup(t, e, tok, g.ID, fmt.Sprintf(`[{"model_id":%d}]`, legacy.ID))
	if code != http.StatusBadRequest || !strings.Contains(msg, "out of range") {
		t.Errorf("bench-seeded 1e21 = %d %q, want 400 out of range", code, msg)
	}

	// A bench speed at the ceiling seeds fine, and 0 / negative still mean
	// "seed from the benchmark" — the fallback to 1 included.
	for _, body := range []string{
		`[{"model_id":%d},{"model_id":%d,"weight":-3}]`,
		`[{"model_id":%d},{"model_id":%d,"weight":0}]`,
	} {
		code, msg = patchGroup(t, e, tok, g.ID, fmt.Sprintf(body, fast.ID, plain.ID))
		if code != http.StatusOK {
			t.Fatalf("seeded members %s = %d %q, want 200", body, code, msg)
		}
		got := memberWeights(t, e, tok, g.ID)
		if got[fast.ID] != 1e12 {
			t.Errorf("bench-seeded weight = %v, want 1e12", got[fast.ID])
		}
		if got[plain.ID] != 1 {
			t.Errorf("weight seeded from a 0 bench = %v, want 1", got[plain.ID])
		}
	}
}

// A JSON body cannot carry an infinite weight (no Infinity literal, and a number
// too large for a float64 fails to decode), so the non-finite guard is about
// values a Go caller or a bad seed can produce — pinned in the internal test.
// Either way the request is refused with 400 and nothing is written.
func TestAdminGroupWeightNonFiniteRefused(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "inf-model")
	g := createGroup(t, e, tok, "inf")
	if code, _ := patchGroup(t, e, tok, g.ID,
		fmt.Sprintf(`[{"model_id":%d,"weight":7}]`, m.ID)); code != http.StatusOK {
		t.Fatalf("baseline member = %d, want 200", code)
	}
	resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", g.ID),
		fmt.Sprintf(`{"members":[{"model_id":%d,"weight":1e999}]}`, m.ID), tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("infinite weight = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	if w := memberWeights(t, e, tok, g.ID)[m.ID]; w != 7 {
		t.Errorf("weight after the refused body = %v, want the untouched 7", w)
	}
}

// The model PATCH that writes bench_tok_per_s is the other door a weight can be
// seeded through, so it carries the same ceiling. bench_pp_tok_per_s is a
// display/range column that never seeds a weight, so it keeps only its old
// negative guard — pinned here so the boundary is explicit, not accidental.
func TestAdminModelBenchSpeedCeiling(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "bench-model")
	patch := func(body string) (int, string) {
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok)
		return resp.StatusCode, errMessage(t, resp)
	}

	if code, msg := patch(`{"bench_tok_per_s":1e12}`); code != http.StatusOK {
		t.Errorf("bench at the ceiling = %d (%s), want 200", code, msg)
	}
	for _, bad := range []string{`{"bench_tok_per_s":1e13}`, `{"bench_tok_per_s":1e21}`} {
		code, msg := patch(bad)
		if code != http.StatusBadRequest || !strings.Contains(msg, "out of range") {
			t.Errorf("%s = %d %q, want 400 out of range", bad, code, msg)
		}
	}
	// The refusal left the accepted value alone.
	if code, msg := patch(`{"bench_tok_per_s":-1}`); code != http.StatusBadRequest ||
		!strings.Contains(msg, "negative") {
		t.Errorf("negative bench = %d %q, want the existing negative refusal", code, msg)
	}
	if code, msg := patch(`{"bench_pp_tok_per_s":1e21}`); code != http.StatusOK {
		t.Errorf("huge bench_pp_tok_per_s = %d %q, want 200 (it seeds no weight)", code, msg)
	}
}
