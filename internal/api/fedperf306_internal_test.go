// #306: the #261 degraded-memory reading must never be classified as a
// sampler FAILURE. The reading channel (Reason) carries hard-failure
// captions only, so a relay whose RAM series fell back to raw
// memory.current — fully chartable, sampler working — must arrive with
// reason/reason_kind null and the caption riding a separate note key: the
// page must not diagnose a broken cgroup for a working sampler. Leg two
// pins #81 UNCHANGED across the split: a hard failure that lands while the
// note is active still takes the sampler kind over the window messages,
// and the note keeps riding beside it (the landed samples' metric
// definition stays visible instead of being swallowed by the failure).
package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

func TestFedPerfHostDegradedMemoryIsANoteNotAFailure(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.stat", "usage_usec 1000000\n")
	write("memory.current", "20971520\n")
	// memory.stat deliberately absent: the #261 raw-current fallback.
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // prime the usage baseline
	write("cpu.stat", "usage_usec 1500000\n")
	clk = clk.Add(time.Minute)
	smp.SampleNow() // one degraded sample lands in the ring
	s := &Server{HostStats: smp}
	axis := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)

	out := s.fedPerfHost(axis, true, time.Minute, 120)
	if out["available"] != true {
		t.Fatalf("degraded sampler = %v, want available — the RAM series still charts", out)
	}
	if out["reason"] != nil {
		t.Errorf("reason = %v, want nil — the failure channel must stay silent under the fallback (#306)", out["reason"])
	}
	if out["reason_kind"] != nil {
		t.Errorf("reason_kind = %v, want nil — a working sampler must never be classified as a failure (#306)", out["reason_kind"])
	}
	note, _ := out["note"].(string)
	if !strings.Contains(note, "memory.stat") || !strings.Contains(note, "raw memory.current") {
		t.Errorf("note = %v, want the #261 metric-definition caption riding beside the data", out["note"])
	}

	// #81 unchanged after the split: a hard failure over the same ring still
	// takes kind=sampler (it outranks every window-shaped message), and the
	// note of the last landed samples keeps riding beside it.
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	smp.SampleNow() // fails: reason set, ring untouched
	out = s.fedPerfHost(axis, true, time.Minute, 120)
	if r, _ := out["reason"].(string); !strings.Contains(r, "cpu.stat unreadable") || out["reason_kind"] != "sampler" {
		t.Errorf("hard failure with an active note = %v/%v, want the sampler kind (#81 unchanged)",
			out["reason"], out["reason_kind"])
	}
	if n, _ := out["note"].(string); n == "" {
		t.Error("the hard failure swallowed the metric note; the landed samples' definition must stay visible (#306)")
	}
}
