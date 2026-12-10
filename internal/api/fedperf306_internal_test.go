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

// #306 fix-forward (OCR finding, HIGH — the precedence-recovery leg): the
// split initially dropped START's incidental clear-on-success, so ONE
// transient blip left s.reason stamped forever and the sampler arm — which
// outranks axis/window/startup in the #81 order — classified a fully
// recovered box as reason_kind="sampler" permanently. These legs demand
// the classification back for the window-shaped kinds once the cgroup is
// healthy again: a recovered blip reports window/axis, never a stale
// sampler. (The field-level pin — Reading().Reason/Note both "" after
// recovery — lives at the producer in hoststats/sticky306_test.go; this is
// the consumer-side consequence the OCR finding named.)
func TestFedPerfHostRecoveredBlipRestoresWindowAndAxisKinds(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.stat", "usage_usec 1000000\n")
	write("memory.current", "20971520\n")
	write("memory.stat", "inactive_file 0\n") // healthy: the note channel stays silent
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // prime at 14:00
	write("cpu.stat", "usage_usec 1500000\n")
	clk = clk.Add(time.Minute)
	smp.SampleNow() // a healthy sample lands at 14:01

	// The blip: cgroup unreadable for one read → kind=sampler WHILE it
	// fails (precondition — the sticky bug's signature, #81 working).
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	smp.SampleNow() // fails at 14:01: reason stamped, ring untouched
	s := &Server{HostStats: smp}
	out := s.fedPerfHost(time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC), true, time.Minute, 120)
	if out["reason_kind"] != "sampler" {
		t.Fatalf("precondition: the blip must classify as sampler while failing, got %v", out["reason_kind"])
	}

	// Recovery: cgroup healthy again → the next read self-heals Reason.
	write("cpu.stat", "usage_usec 2000000\n")
	clk = clk.Add(time.Minute)
	smp.SampleNow() // succeeds at 14:02: reason must clear (#306 ff)

	// A window-shaped query over the recovered sampler: the samples all sit
	// BEFORE the axis, so nothing draws and kind=window must be reportable
	// again — pre-fix the stuck reason made this leg "sampler" forever.
	past := time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)
	out = s.fedPerfHost(past, true, time.Minute, 60)
	if out["available"] != false {
		t.Errorf("recovered sampler past its samples = %v, want unavailable", out["available"])
	}
	if out["reason_kind"] != "window" {
		t.Errorf("reason_kind = %v, want window — a recovered blip must not keep the host classified sampler forever (#306)", out["reason_kind"])
	}
	if r, _ := out["reason"].(string); !strings.Contains(r, "no host samples fall inside this window") {
		t.Errorf("reason = %v, want the window explanation", out["reason"])
	}
	if out["note"] != nil {
		t.Errorf("a fully recovered healthy sampler must carry no note: %v", out["note"])
	}

	// The axis-shaped kind likewise recovers: an unparseable axis over the
	// recovered sampler reports axis, not the dead blip.
	out = s.fedPerfHost(time.Time{}, false, time.Minute, 60)
	if out["reason_kind"] != "axis" {
		t.Errorf("reason_kind = %v, want axis — the unparseable-axis cause must outrank nothing stale (#306)", out["reason_kind"])
	}
}

// #306 reviewer finding B: the !available + note-append surface had no
// covering pin — round 1 proved the note rides beside an AVAILABLE payload
// (leg one) and beside a HARD failure (leg two), but fedPerfHost sets
// out["note"] "regardless of the failure classification", and the
// window/axis/startup kinds carrying a note simultaneously were unpinned
// even though all three are reachable with a degraded sampler: priming
// read = startup (no sample landed yet), samples outside the queried axis =
// window, empty bucket list = axis (n == 0 — exactly the OCR finding's
// labels.length===0 combination). Reachability is proven by construction
// below, so the adjudication is PIN, not unreachability. The UI-side
// companion (the caption appends in AdminFedPerf.tsx) is source-pinned in
// web/src/fedperf306.test.ts — complementary seams, no double coverage.
// GREEN pre-fix by design: these pin behavior that already shipped, the
// coverage gap being the finding.
func TestFedPerfHostNoteRidesUnavailableKinds(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.stat", "usage_usec 1000000\n")
	write("memory.current", "20971520\n")
	// memory.stat deliberately absent: the degraded fixture — the Note
	// channel is active from the very first read.
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // priming read: note stamped, no sample landed
	s := &Server{HostStats: smp}
	axis := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	wantNote := func(out map[string]any, kind string) {
		t.Helper()
		if out["available"] != false {
			t.Errorf("kind=%s: available = %v, want false", kind, out["available"])
		}
		if out["reason_kind"] != kind {
			t.Errorf("reason_kind = %v, want %s", out["reason_kind"], kind)
		}
		note, _ := out["note"].(string)
		if !strings.Contains(note, "memory.stat") || !strings.Contains(note, "raw memory.current") {
			t.Errorf("kind=%s: note = %v, want the #261 metric-definition caption riding beside the classification (#306)", kind, out["note"])
		}
	}

	// startup: the ring holds no sample yet, but the definition caveat is
	// already true of the priming read.
	wantNote(s.fedPerfHost(axis, true, time.Minute, 60), "startup")

	// window: a degraded sample lands at 14:01, the query axis starts at
	// 15:00 — samples exist, none draws.
	write("cpu.stat", "usage_usec 1500000\n")
	clk = clk.Add(time.Minute)
	smp.SampleNow()
	wantNote(s.fedPerfHost(time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC), true, time.Minute, 60), "window")

	// axis: n == 0 — the window produced no bucket axis at all (the OCR
	// finding's reachable labels.length===0 combination).
	wantNote(s.fedPerfHost(axis, true, time.Minute, 0), "axis")
}
