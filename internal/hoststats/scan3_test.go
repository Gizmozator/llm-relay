// Scan-3 batch (#137): upper bound on the wall delta (stale gaps must stay
// gaps), the descriptive missing-key error in the operator-facing Reason,
// and the memory working-set subtraction of inactive_file.
package hoststats_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

func mkFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// [REAL] prevWall only advances on successful reads, so after a stretch of
// failed reads (or a SIGSTOP / host suspend where the ticker just fires
// late) the next sample averaged CPU over the whole stale gap and plotted
// that average as the current bucket's peak. The wall delta needs an upper
// bound too: gaps, never points.
func TestStaleGapSampleDropped(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "1000\n")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow()                                       // prime
	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n") // 100 % over one minute
	clk = clk.Add(10 * time.Minute)                     // stale gap
	s.SampleNow()
	if r := s.Reading(); len(r.Samples) != 0 {
		t.Fatalf("a 10-minute wall gap must be a gap, not a point: %+v", r.Samples)
	}
	// The next on-cadence sample still lands (the baseline advanced).
	mkFile(t, dir, "cpu.stat", "usage_usec 120000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	if r := s.Reading(); len(r.Samples) != 1 {
		t.Fatalf("on-cadence sample after the gap was lost: %+v", r.Samples)
	}
}

// [REAL] The file-exists-but-no-usage_usec case (cgroup v1 layout) rendered
// as os.ErrInvalid's "invalid argument" inside the operator-facing Reason
// caption, pointing at a bad syscall instead of the real cause.
func TestMissingUsageUsecReasonDescriptive(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "user 1\nsystem 2\n")
	mkFile(t, dir, "memory.current", "1\n")
	s := hoststats.New(dir, time.Minute, nil)
	s.SampleNow()
	r := s.Reading()
	if !strings.Contains(r.Reason, "no usage_usec line") {
		t.Fatalf("Reason = %q, want the descriptive cgroup-v1 caption", r.Reason)
	}
	if strings.Contains(r.Reason, "invalid argument") {
		t.Fatalf("Reason still renders os.ErrInvalid: %q", r.Reason)
	}
}

// [REAL] memory.current is not resident anonymous memory — it includes page
// cache and reclaimable slab, so a box that just read large files looked
// nearly out of memory. The working set subtracts memory.stat's
// inactive_file; a missing memory.stat degrades to the raw current.
func TestMemoryWorkingSetSubtractsInactiveFile(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "100000000\n")
	mkFile(t, dir, "memory.stat", "anon 30000000\ninactive_file 60000000\nslab_reclaimable 5000000\n")
	clk := time.Now()
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime
	mkFile(t, dir, "cpu.stat", "usage_usec 1000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r := s.Reading()
	if len(r.Samples) != 1 {
		t.Fatalf("no sample: reason=%q", r.Reason)
	}
	if r.Samples[0].MemBytes != 40000000 {
		t.Fatalf("MemBytes = %d, want 100000000-60000000", r.Samples[0].MemBytes)
	}
	// Missing memory.stat: degrade to the raw current, no error.
	if err := os.Remove(filepath.Join(dir, "memory.stat")); err != nil {
		t.Fatal(err)
	}
	mkFile(t, dir, "cpu.stat", "usage_usec 2000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r = s.Reading()
	if len(r.Samples) != 2 {
		t.Fatalf("degraded sample lost: %+v", r.Samples)
	}
	if r.Samples[1].MemBytes != 100000000 {
		t.Fatalf("degraded MemBytes = %d, want the raw current", r.Samples[1].MemBytes)
	}
}
