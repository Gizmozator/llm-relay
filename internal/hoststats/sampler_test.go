// Sampler tests (#54): temp cgroup dirs with known contents, a fake clock,
// and the full degradation matrix. External package: this exercises the
// public API the api layer uses (New/SampleNow/Reading).
package hoststats_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

// writeCgroup seeds a minimal cgroup v2 dir: cpu.stat (usage_usec),
// memory.current, memory.stat (inactive_file 0 — a healthy fixture must
// not ride the #261 raw-current fallback, which now captions the reading),
// and memory.max verbatim.
func writeCgroup(t *testing.T, dir, usec, mem, memMax string) {
	t.Helper()
	cpu := "usage_usec " + usec + "\nuser " + usec + "\nsystem 0\n"
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte(cpu), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte(mem+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("inactive_file 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(memMax+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rewriteCPU(t *testing.T, dir, usec string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec "+usec+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSamplerCPUPctFromDeltas(t *testing.T) {
	dir := t.TempDir()
	writeCgroup(t, dir, "1000000", "20971520", "1073741824")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })

	s.SampleNow() // primes the baseline: no sample yet
	if r := s.Reading(); len(r.Samples) != 0 || r.Reason != "" {
		t.Fatalf("first SampleNow should only prime: %+v", r)
	}

	// +500 ms of CPU over 1 s of wall time = 50 % of one core.
	rewriteCPU(t, dir, "1500000")
	clk = clk.Add(time.Second)
	s.SampleNow()
	r := s.Reading()
	if len(r.Samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(r.Samples))
	}
	if got := r.Samples[0].CPUPct; got < 49.9 || got > 50.1 {
		t.Errorf("CPU%% = %v, want 50", got)
	}
	if r.Samples[0].MemBytes != 20971520 {
		t.Errorf("mem = %d, want 20971520", r.Samples[0].MemBytes)
	}
	if r.MemLimit != 1073741824 {
		t.Errorf("mem limit = %d, want 1073741824", r.MemLimit)
	}
	if r.Reason != "" {
		t.Errorf("healthy read reported reason %q", r.Reason)
	}
}

func TestSamplerMultiCoreExceeds100(t *testing.T) {
	dir := t.TempDir()
	writeCgroup(t, dir, "0", "1", "max")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow()
	rewriteCPU(t, dir, "2000000") // 2 s of CPU in 1 s wall = 200 %
	clk = clk.Add(time.Second)
	s.SampleNow()
	r := s.Reading()
	if len(r.Samples) != 1 || r.Samples[0].CPUPct < 199 {
		t.Fatalf("want one ~200%% sample, got %+v", r.Samples)
	}
	if r.MemLimit != 0 {
		t.Errorf(`"max" limit should read 0 (unlimited), got %d`, r.MemLimit)
	}
}

// The divide guard (mutation-proven): a zero wall delta must NOT produce
// +Inf/NaN — the sample is skipped, the ring keeps its honest gap.
func TestSamplerZeroWallDeltaSkipped(t *testing.T) {
	dir := t.TempDir()
	writeCgroup(t, dir, "1000000", "1", "max")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow()
	rewriteCPU(t, dir, "1500000")
	s.SampleNow() // same clock instant: wall delta 0
	r := s.Reading()
	if len(r.Samples) != 0 {
		t.Fatalf("zero wall delta produced sample %+v (must be a gap)", r.Samples[0])
	}
}

func TestSamplerCounterResetSkipped(t *testing.T) {
	dir := t.TempDir()
	writeCgroup(t, dir, "5000000", "1", "max")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow()
	rewriteCPU(t, dir, "10") // usage_usec went backward (cgroup re-created)
	clk = clk.Add(time.Minute)
	s.SampleNow()
	if r := s.Reading(); len(r.Samples) != 0 {
		t.Fatalf("negative CPU delta produced sample %+v", r.Samples[0])
	}
	// Recovery: the next sane delta samples again (prev was still updated).
	rewriteCPU(t, dir, "600000")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	if r := s.Reading(); len(r.Samples) != 1 {
		t.Fatalf("sampler did not recover after counter reset: %+v", r.Samples)
	}
}

func TestSamplerMissingCgroupDegrades(t *testing.T) {
	s := hoststats.New(t.TempDir()+"/nope", time.Minute, nil)
	s.SampleNow()
	r := s.Reading()
	if r.Reason == "" {
		t.Fatal("unreadable cgroup must report a reason")
	}
	if len(r.Samples) != 0 {
		t.Fatalf("no samples expected when unreadable, got %d", len(r.Samples))
	}
	// A junk cpu.stat (no usage_usec line — cgroup v1 layout) degrades too.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("user 1\nsystem 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte("5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := hoststats.New(dir, time.Minute, nil)
	s2.SampleNow()
	if r2 := s2.Reading(); r2.Reason == "" {
		t.Fatal("cpu.stat without usage_usec must report a reason")
	}
}
