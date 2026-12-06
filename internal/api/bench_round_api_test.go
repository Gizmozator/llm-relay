// #161 added rounding to the MEASURED bench path only. This is the guard on the
// other side of that boundary: bench_tok_per_s / bench_pp_tok_per_s typed into
// the admin model PATCH are the operator's configured numbers and must be stored
// exactly as entered — rounding them would silently rewrite operator input, and
// the measured path's floor-at-1 would turn a deliberate "no speed" (0, which
// every view renders as a dash) into a fake 1 tok/s measurement.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

func TestAdminSetBenchSpeedStoredVerbatim(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	if _, err := store.CreateBackend(e.db, "verbatim-eng", "http://127.0.0.1:1", ""); err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, 1, "verbatim-up", "Verbatim")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/admin/models/%d", m.ID)

	// The #160 reading, typed by hand: it stays exactly that number.
	resp := e.do(t, "PATCH", path,
		`{"bench_tok_per_s":75.28718696522287,"bench_pp_tok_per_s":1850.4444}`, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH = %d, want 200", resp.StatusCode)
	}
	var sm store.Model
	json.NewDecoder(resp.Body).Decode(&sm)
	resp.Body.Close()
	if sm.BenchTokPerS != 75.28718696522287 || sm.BenchPPTokPerS != 1850.4444 {
		t.Errorf("manual speed = %v/%v, want 75.28718696522287/1850.4444 verbatim",
			sm.BenchTokPerS, sm.BenchPPTokPerS)
	}
	row, err := store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.BenchTokPerS != 75.28718696522287 || row.BenchPPTokPerS != 1850.4444 {
		t.Errorf("stored speed = %v/%v, want 75.28718696522287/1850.4444 verbatim",
			row.BenchTokPerS, row.BenchPPTokPerS)
	}

	// A deliberate 0 ("no speed configured") is stored as 0, not floored to 1.
	resp = e.do(t, "PATCH", path, `{"bench_tok_per_s":0,"bench_pp_tok_per_s":0}`, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH zero = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	row, err = store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.BenchTokPerS != 0 || row.BenchPPTokPerS != 0 {
		t.Errorf("zeroed speed = %v/%v, want 0/0 (the measured path's floor must not leak here)",
			row.BenchTokPerS, row.BenchPPTokPerS)
	}
}
