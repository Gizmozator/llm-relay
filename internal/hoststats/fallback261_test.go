// #261 (scan finding C.171): the working-set fallback must not be silent.
// readWorkingSet degrades from (memory.current - inactive_file) to raw
// memory.current when memory.stat is missing/unparseable, so one series can
// mix two metric definitions with no operator signal. These pins demand the
// degraded reading carries a Reading.Note caption naming the fallback, the
// healthy reading stays silent, and recovery clears the caption. #306 split
// the channels: the caption lives on Note ONLY and the failure Reason stays
// empty under a degraded-but-chartable read (pinned below) — the function
// names keep their historical "Reason" wording so the census stays stable.
// External package: the caption is an operator-facing contract, exercised
// through the public API the api layer uses (New/SampleNow/Reading).
package hoststats_test

import (
	"strings"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

// missingMemoryStat: the RAM sample still lands (a caption must never cost
// the chart its points), but the Reading must say WHICH definition produced
// it — raw memory.current with page cache included — and recovery must clear
// the caption again.
func TestMissingMemoryStatStampsFallbackReason(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "100000000\n")
	// memory.stat deliberately absent: the raw-current fallback.
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime (baseline only)
	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r := s.Reading()
	if len(r.Samples) != 1 {
		t.Fatalf("the degraded read must still land a sample: %+v", r.Samples)
	}
	if r.Samples[0].MemBytes != 100000000 {
		t.Fatalf("MemBytes = %d, want the raw current under the fallback", r.Samples[0].MemBytes)
	}
	if r.Note == "" {
		t.Fatal("Note = \"\", want the metric-definition fallback caption (#261)")
	}
	if !strings.Contains(r.Note, "memory.stat") {
		t.Errorf("Note = %q, want it to name memory.stat as the unavailable source", r.Note)
	}
	if !strings.Contains(r.Note, "raw memory.current") {
		t.Errorf("Note = %q, want it to say the RAM series fell back to raw memory.current", r.Note)
	}
	// #306: the caption lives on Note ONLY — a degraded-but-chartable read
	// is not a failure, so the failure Reason channel stays silent.
	if r.Reason != "" {
		t.Errorf("Reason = %q, want \"\" — the metric-definition fallback must never occupy the failure channel (#306)", r.Reason)
	}
	// Recovery: memory.stat returns → the caption clears and the math
	// switches back to the working set.
	mkFile(t, dir, "memory.stat", "anon 30000000\ninactive_file 40000000\n")
	mkFile(t, dir, "cpu.stat", "usage_usec 120000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r = s.Reading()
	if len(r.Samples) != 2 {
		t.Fatalf("recovered sample lost: %+v", r.Samples)
	}
	if r.Samples[1].MemBytes != 60000000 {
		t.Fatalf("recovered MemBytes = %d, want 100000000-40000000", r.Samples[1].MemBytes)
	}
	if r.Note != "" || r.Reason != "" {
		t.Fatalf("recovered sampler kept the stale caption: Note=%q Reason=%q", r.Note, r.Reason)
	}
}

// unparseableMemoryStat: memory.stat present but WITHOUT a usable
// inactive_file (the cgroup-v1-style missing key, and a junk value) must
// stamp the same caption — "unparseable" is as much a definition change as
// "missing".
func TestUnparseableMemoryStatStampsFallbackReason(t *testing.T) {
	for _, tc := range []struct{ name, stat string }{
		{"no-inactive_file-line", "anon 30000000\nslab_reclaimable 5000000\n"},
		{"junk-inactive_file-value", "inactive_file not-a-number\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
			mkFile(t, dir, "memory.current", "100000000\n")
			mkFile(t, dir, "memory.stat", tc.stat)
			clk := time.Now()
			s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
			s.SampleNow() // prime
			mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
			clk = clk.Add(time.Minute)
			s.SampleNow()
			r := s.Reading()
			if len(r.Samples) != 1 || r.Samples[0].MemBytes != 100000000 {
				t.Fatalf("degraded read lost or mis-valued: %+v", r.Samples)
			}
			if r.Note == "" ||
				!strings.Contains(r.Note, "memory.stat") ||
				!strings.Contains(r.Note, "raw memory.current") {
				t.Fatalf("Note = %q, want the metric-definition fallback caption (#261)", r.Note)
			}
		})
	}
}

// Scope fence (passes pre-fix BY DESIGN, like #240's guard legs): a fully
// readable cgroup keeps Reason empty — the caption is for the fallback, not
// a standing warning. Kills any over-broad "always stamp" fix.
func TestHealthyWorkingSetStaysSilent(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "100000000\n")
	mkFile(t, dir, "memory.stat", "anon 30000000\ninactive_file 40000000\n")
	mkFile(t, dir, "memory.max", "max\n")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime
	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r := s.Reading()
	if len(r.Samples) != 1 || r.Samples[0].MemBytes != 60000000 {
		t.Fatalf("healthy working-set read lost or mis-valued: %+v", r.Samples)
	}
	if r.Reason != "" {
		t.Fatalf("healthy read reported reason %q — the caption must stay silent when memory.stat is usable", r.Reason)
	}
}
