// #306 fix-forward (OCR finding, HIGH): the Reason/Note channel split must
// not make the FAILURE channel sticky. Pre-split, every successful read ran
// `s.reason = note`, and a healthy read's note == "" — so a transient
// cpu.stat/memory.current blip self-healed at the next good sample. The
// split moved the degraded caption off Reason but dropped that incidental
// clear: nothing ever reset s.reason again, so ONE blip stamped Reason
// permanently, fedPerfHost's sampler arm (which outranks axis/window/
// startup) classified a healthy box forever, and the remediation lecture
// never lifted. These pins demand START-parity: ANY successful read resets
// the failure channel regardless of note state — while the implausible-delta
// gap guard observes nothing and clears NEITHER channel (its pre-split
// parity, verified line-for-line against 98a6fa59). External package: the
// contract is exercised through the public API the api layer uses.
package hoststats_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

// The fail-first pin: hard failure → full recovery → BOTH caption channels
// empty again. At 282e7a52 the Reason leg is RED (the blip caption sticks
// forever); the note leg was already green (the healthy read recomputes it).
func TestHealthyReadClearsStickyFailureReason(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "100000000\n")
	// memory.stat deliberately absent: the fixture starts DEGRADED so the
	// Note channel is active when the blip hits.
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime the baseline (note stamped, no sample yet)

	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow() // a degraded sample lands
	r := s.Reading()
	if len(r.Samples) != 1 || r.Note == "" {
		t.Fatalf("degraded precondition lost: samples=%d note=%q", len(r.Samples), r.Note)
	}
	if r.Reason != "" {
		t.Fatalf("precondition: a degraded read must not touch the failure channel: %q", r.Reason)
	}

	// The blip: cpu.stat goes away → hard failure stamps Reason; the last
	// note stands (documented D5 semantics — it describes the ring's
	// samples, which the failure did not change).
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r = s.Reading()
	if !strings.Contains(r.Reason, "cpu.stat unreadable") {
		t.Fatalf("the blip failed to stamp Reason: %q", r.Reason)
	}
	if r.Note == "" {
		t.Fatalf("the hard failure swallowed the standing note (%q)", r.Note)
	}

	// THE PIN: full recovery — cgroup back, health back — clears BOTH
	// channels. Reason stuck here pre-fix means a recovered box keeps
	// reason_kind=sampler (and the cgroup lecture) forever (#306 ff).
	mkFile(t, dir, "cpu.stat", "usage_usec 120000000\n")
	mkFile(t, dir, "memory.stat", "anon 30000000\ninactive_file 40000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow()
	r = s.Reading()
	if r.Reason != "" {
		t.Errorf("Reason = %q, want \"\" — a recovered blip must self-heal at the next good sample (#306)", r.Reason)
	}
	if r.Note != "" {
		t.Errorf("Note = %q, want \"\" — the healthy read recomputed the definition away from the fallback (#306)", r.Note)
	}
	if len(r.Samples) != 2 {
		t.Errorf("the recovered sample was lost: %+v", r.Samples)
	}
}

// Parity fence (GREEN pre-fix by design, like the scope fences in
// fallback261_test.go): the implausible-delta gap guard observes nothing —
// it neither stamps a new reason nor clears a standing one, exactly as
// START's bare return did (98a6fa59 ran no channel writes on this path
// either). Its teeth point at a MIS-fix: hoisting the clear-on-success
// above the guard would make an observation gap clear the failure caption,
// and this pin dies. Self-heal after the gap is pinned in
// TestHealthyReadClearsStickyFailureReason and the api precedence test.
func TestGapGuardReadDoesNotClearStandingReason(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, dir, "cpu.stat", "usage_usec 0\n")
	mkFile(t, dir, "memory.current", "100000000\n")
	mkFile(t, dir, "memory.stat", "inactive_file 0\n")
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	s := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	s.SampleNow() // prime at 14:00 (prevWall=14:00, prevUsec=0)
	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
	clk = clk.Add(time.Minute)
	s.SampleNow() // sample lands at 14:01 (prevWall=14:01, prevUsec=60M)

	// The blip: cpu.stat goes away; a failing read stamps Reason and
	// advances NOTHING (the writers above it return early).
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	s.SampleNow() // still 14:01: fails, Reason stamped

	// Recovery with the clock PAST the 3×interval wall bound: the cgroup
	// comes back at 14:06, so the read's wall delta is 5 min > 3 min —
	// implausible — and the gap guard swallows it. prevWall still
	// advances on the way out (:183 runs before the guard), so the next
	// on-cadence read is sane.
	mkFile(t, dir, "cpu.stat", "usage_usec 60000000\n")
	clk = clk.Add(5 * time.Minute) // 14:06
	s.SampleNow()                  // gap read: observes nothing
	r := s.Reading()
	if !strings.Contains(r.Reason, "cpu.stat unreadable") {
		t.Fatalf("the gap read cleared a standing reason: %q — an implausible delta is not a healthy read", r.Reason)
	}
	if len(r.Samples) != 1 {
		t.Fatalf("the gap read landed a sample: %+v", r.Samples)
	}
}
