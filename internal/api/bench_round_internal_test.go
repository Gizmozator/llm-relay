// Internal test (#161): a measured benchmark speed is stored as whole
// tokens/second. The raw division of a live engine's timing carries ~16
// significant digits of precision the measurement does not have (75.28718696522287),
// those digits seeded group member weights the editor could not save (#160), and
// they cross the federation wire, so a spoke published them too.
//
// Two things are pinned here: the rounding itself (nearest, floored at 1), and
// that BOTH measured numbers — decode (TG) and prefill (PP) — go through it on
// their way into the row. The admin-set path is deliberately not here: it must
// NOT round (see bench_round_api_test.go).
package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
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
