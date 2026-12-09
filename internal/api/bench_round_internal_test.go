// Internal test (#161): a measured benchmark speed is stored as whole
// tokens/second. The raw division of a live engine's timing carries ~16
// significant digits of precision the measurement does not have (75.28718696522287),
// those digits seeded group member weights the editor could not save (#160), and
// they cross the federation wire, so a spoke published them too.
//
// Three things are pinned here: the rounding itself (nearest, floored at 1),
// the CEILING (#241 — a buggy or hostile upstream's usage counts cannot push
// the measured rate past the shared store.MaxMemberWeight, and the clamp must
// consult that constant by name, never re-derive 1e12), and that BOTH
// measured numbers — decode (TG) and prefill (PP) — go through it on their way
// into the row. The admin-set path is deliberately not here: it must NOT round
// (see bench_round_api_test.go).
package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestRoundBenchTokPerS(t *testing.T) {
	cases := []struct {
		name string
		in   float64
		want float64
	}{
		// The #160 shape: a real bench reading, rounded down.
		{"rounds down to nearest", 75.28718696522287, 75},
		// Kills a truncating implementation (which would answer 75).
		{"rounds up to nearest", 75.6, 76},
		{"half rounds away from zero", 1850.5, 1851},
		{"prefill magnitude rounds down", 1850.4444, 1850},
		{"prefill magnitude rounds up", 1850.7, 1851},
		{"already whole stays", 42, 42},
		// The floor: 0 is not a neutral value (see the helper's comment), so a
		// sub-half-second reading must never store 0.
		{"sub-half reading floors at 1", 0.4, 1},
		{"exactly half floors at 1", 0.5, 1},
		{"near-zero floors at 1", 0.001, 1},
		{"zero floors at 1", 0, 1},
		{"one stays one", 1, 1},
		// Defensive: neither pass can produce these today (both refuse a
		// non-positive elapsed time, so the division is finite and positive),
		// but the guard is written to be total and this pins that it is.
		{"negative floors at 1", -3.7, 1},
		{"NaN floors at 1", math.NaN(), 1},
		// The ceiling (#241): the numerator is the upstream's OWN usage JSON,
		// so a buggy or hostile engine can drive the computed rate past the
		// shared member-weight ceiling. It clamps to the shared constant —
		// never to a re-derived 1e12 — so the measured door agrees with the
		// typed admin door and the federation wire door. Honest engines sit
		// orders of magnitude below the ceiling, so the clamp cannot touch a
		// real measurement.
		{"above shared ceiling clamps", 2e15, store.MaxMemberWeight},
		{"far above shared ceiling clamps", 1e300, store.MaxMemberWeight},
		{"exactly at shared ceiling stays", store.MaxMemberWeight, store.MaxMemberWeight},
		{"positive infinity clamps", math.Inf(1), store.MaxMemberWeight},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := roundBenchTokPerS(tc.in); got != tc.want {
				t.Errorf("roundBenchTokPerS(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// pacedUpstream streams a token stream with a real gap between the first and
// last delta, so both passes measure something instead of dividing by zero.
// The reported usage is what the handler divides, so the expected rounded value
// is computable from the response's own timings — no timing luck.
func pacedUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		for i := 0; i < 10; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"word%d \",\"role\":\"assistant\"}}]}\n\n", i)
			if f != nil {
				f.Flush()
			}
			time.Sleep(2 * time.Millisecond)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":100}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		if f != nil {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A benchmark run stores whole tokens/second — in the response and in the row
// the catalog, the speed columns and group member weights read.
func TestBenchmarkStoresWholeTokPerS(t *testing.T) {
	d := newHTTPBenchDB(t, pacedUpstream(t).URL)
	rec := runBenchmark(t, d)
	if rec.Code != http.StatusOK {
		t.Fatalf("benchmark = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		BenchTokPerS   float64 `json:"bench_tok_per_s"`
		BenchPPTokPerS float64 `json:"bench_pp_tok_per_s"`
		Completion     int64   `json:"completion_tokens"`
		Seconds        float64 `json:"seconds"`
		Prompt         int64   `json:"prompt_tokens"`
		PPSeconds      float64 `json:"pp_seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	// The handler's own arithmetic, recomputed from the timings it reported:
	// decode spans completion-1 token intervals (min 1), prefill is prompt
	// tokens over request→first token.
	tgN := out.Completion - 1
	if tgN < 1 {
		tgN = 1
	}
	checkRounded(t, "bench_tok_per_s", out.BenchTokPerS, float64(tgN)/out.Seconds)
	checkRounded(t, "bench_pp_tok_per_s", out.BenchPPTokPerS, float64(out.Prompt)/out.PPSeconds)

	ms, err := store.ListModels(d)
	if err != nil || len(ms) == 0 {
		t.Fatalf("models: %v", err)
	}
	got := ms[0]
	if got.BenchTokPerS != out.BenchTokPerS || got.BenchPPTokPerS != out.BenchPPTokPerS {
		t.Errorf("stored row = %v/%v, response = %v/%v, want them equal",
			got.BenchTokPerS, got.BenchPPTokPerS, out.BenchTokPerS, out.BenchPPTokPerS)
	}
	if got.BenchAt == "" {
		t.Error("bench_at empty: a measured run must stamp it")
	}
}

// checkRounded asserts stored == max(1, round(raw)) — and refuses to pass
// vacuously: if the raw measurement happened to land on a whole number, this
// run proves nothing about rounding and says so instead of going green.
func checkRounded(t *testing.T, field string, stored, raw float64) {
	t.Helper()
	if raw <= 0 {
		t.Fatalf("%s: raw measurement %v is not a usable measurement", field, raw)
	}
	if raw == math.Round(raw) {
		t.Fatalf("%s: raw measurement %v is already whole — this run cannot show rounding", field, raw)
	}
	want := math.Max(1, math.Round(raw))
	if stored != want {
		t.Errorf("%s = %v, want %v (whole, rounded from %v)", field, stored, want, raw)
	}
	if stored != math.Trunc(stored) || stored < 1 {
		t.Errorf("%s = %v, want a whole number >= 1", field, stored)
	}
}

// hostileBenchUpstream is pacedUpstream's lying sibling (#241): the same
// token-stream shape — two deltas ~2 ms apart — but the usage block claims
// 2e12 tokens for BOTH counters. Each pass then divides a huge numerator by a
// millisecond-scale span and lands around 1e15 tok/s, far past the shared
// member-weight ceiling: the TG rate from completion_tokens, the PP rate from
// prompt_tokens. One benchmark run drives BOTH passes past the ceiling.
func hostileBenchUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		for i := 0; i < 2; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"word%d \",\"role\":\"assistant\"}}]}\n\n", i)
			if f != nil {
				f.Flush()
			}
			time.Sleep(2 * time.Millisecond)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000000000000,\"completion_tokens\":2000000000000}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		if f != nil {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// #241: the measured door was the outlier of the three doors that create a
// storable speed. Typed admin input is refused past store.MaxMemberWeight
// (the model PATCH), the federation wire path quarantines it at
// materialization — while the benchmark's own arithmetic stored whatever the
// upstream's usage JSON claimed, verbatim. An absurd stored bench seeds blank
// group member weights that every blank-weight AdminUpdateGroup then refuses
// (#166) until someone re-benchmarks or edits the DB. Both passes must clamp
// to the shared ceiling, in the response AND in the row the catalog, the
// speed columns and the group weights read.
func TestBenchmarkClampsHostileUsageToCeiling(t *testing.T) {
	d := newHTTPBenchDB(t, hostileBenchUpstream(t).URL)
	rec := runBenchmark(t, d)
	if rec.Code != http.StatusOK {
		t.Fatalf("benchmark = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		BenchTokPerS   float64 `json:"bench_tok_per_s"`
		BenchPPTokPerS float64 `json:"bench_pp_tok_per_s"`
		Completion     int64   `json:"completion_tokens"`
		Seconds        float64 `json:"seconds"`
		Prompt         int64   `json:"prompt_tokens"`
		PPSeconds      float64 `json:"pp_seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// The mock's lie must have landed, or this run proves nothing.
	if out.Completion != 2000000000000 || out.Prompt != 2000000000000 {
		t.Fatalf("mock usage did not land: completion=%d prompt=%d, want 2e12 both",
			out.Completion, out.Prompt)
	}
	// The handler's own arithmetic, recomputed from the timings it reported
	// (decode spans completion-1 token intervals, min 1; prefill is prompt
	// tokens over request→first token) — the same recomputation
	// TestBenchmarkStoresWholeTokPerS relies on, so no timing luck.
	tgN := out.Completion - 1
	if tgN < 1 {
		tgN = 1
	}
	checkClamped(t, "bench_tok_per_s", out.BenchTokPerS, float64(tgN)/out.Seconds)
	checkClamped(t, "bench_pp_tok_per_s", out.BenchPPTokPerS, float64(out.Prompt)/out.PPSeconds)

	ms, err := store.ListModels(d)
	if err != nil || len(ms) == 0 {
		t.Fatalf("models: %v", err)
	}
	if got := ms[0]; got.BenchTokPerS != store.MaxMemberWeight || got.BenchPPTokPerS != store.MaxMemberWeight {
		t.Errorf("stored row = %v/%v, want %v/%v (the shared ceiling)",
			got.BenchTokPerS, got.BenchPPTokPerS, store.MaxMemberWeight, store.MaxMemberWeight)
	}
}

// checkClamped asserts a raw measurement above the shared ceiling is stored
// clamped to it — and refuses to pass vacuously when the run happened NOT to
// exceed the ceiling (the same discipline as checkRounded: a benchmark run
// that cannot exercise the clamp says so instead of going green).
func checkClamped(t *testing.T, field string, stored, raw float64) {
	t.Helper()
	if raw <= store.MaxMemberWeight {
		t.Fatalf("%s: raw measurement %v did not pass the shared ceiling %v — this run cannot show the clamp",
			field, raw, store.MaxMemberWeight)
	}
	if stored != store.MaxMemberWeight {
		t.Errorf("%s = %v, want %v (clamped to the shared ceiling; raw was %v)",
			field, stored, store.MaxMemberWeight, raw)
	}
}

// The clamp must consult the SHARED constant, not a re-derived literal:
// store.MemberWeightInBounds admits exactly finite && <= store.MaxMemberWeight,
// and a second spelling of 1e12 in this package is the duplicated-rule drift
// #95/#106 forbid. A behavior pin cannot tell the constant from an equal
// literal — both store 1e12 today — so this source pin catches the drift risk
// (source-pin idiom, as pricegate's catalog kick and store's shared-predicate
// pin). It fails when the clamp is missing entirely AND when it re-derives the
// number. Comments are stripped first: prose about the ceiling (this fix's own
// docs mention 1e12) must not fake or break the pin. Known blind spot: an
// exotic re-derivation spelling (math.Pow(10, 12)) slips the literal check —
// but only alongside a retained store.MaxMemberWeight reference, i.e. harmless
// redundancy, not drift.
func TestBenchCeilingConsultsSharedConstant(t *testing.T) {
	src, err := os.ReadFile("admin.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "func roundBenchTokPerS")
	if i < 0 {
		t.Fatal("roundBenchTokPerS not found in admin.go")
	}
	j := strings.Index(s[i:], "\n}\n")
	if j < 0 {
		t.Fatal("roundBenchTokPerS body not terminated by a column-0 closing brace")
	}
	fn := s[i : i+j]
	// Strip line comments (the function carries none, and no string literal in
	// it can contain "//" — the strip is exact for this shape).
	var code []string
	for _, ln := range strings.Split(fn, "\n") {
		if k := strings.Index(ln, "//"); k >= 0 {
			ln = ln[:k]
		}
		code = append(code, ln)
	}
	body := strings.Join(code, "\n")
	if !strings.Contains(body, "store.MaxMemberWeight") {
		t.Error("roundBenchTokPerS does not clamp to store.MaxMemberWeight — the measured door would stay the outlier of the one-ceiling invariant (#241)")
	}
	if strings.Contains(body, "1e12") {
		t.Error("roundBenchTokPerS re-derives the 1e12 literal — consult store.MaxMemberWeight instead (one ceiling, #95/#106)")
	}
}
