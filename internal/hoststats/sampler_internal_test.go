// Ring bound proof (#54): the sampler's memory is flat at ringCap samples
// regardless of how long it runs, and the ring unwinds oldest→newest.
// Internal package: ringCap is the test-shrinkable bound.
package hoststats

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestSamplerRingBounded(t *testing.T) {
	old := ringCap
	ringCap = 3
	defer func() { ringCap = old }()

	dir := t.TempDir()
	mk := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("cpu.stat", "usage_usec 0\n")
	mk("memory.current", "7\n")
	mk("memory.max", "max\n")

	clk := time.Now()
	s := New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime
	for i := int64(1); i <= 5; i++ {
		mk("cpu.stat", "usage_usec "+strconv.FormatInt(i*60_000_000, 10)+"\n") // 100 % each minute
		clk = clk.Add(time.Minute)
		s.SampleNow()
	}
	r := s.Reading()
	if len(r.Samples) != 3 {
		t.Fatalf("ring grew past cap: %d samples", len(r.Samples))
	}
	for i, sm := range r.Samples {
		if sm.CPUPct < 99.9 || sm.CPUPct > 100.1 {
			t.Errorf("sample %d CPU = %v, want ~100", i, sm.CPUPct)
		}
	}
	// Order is oldest→newest: timestamps strictly increasing.
	for i := 1; i < len(r.Samples); i++ {
		if !r.Samples[i].At.After(r.Samples[i-1].At) {
			t.Errorf("samples not ordered at %d: %v then %v", i, r.Samples[i-1].At, r.Samples[i].At)
		}
	}
}
