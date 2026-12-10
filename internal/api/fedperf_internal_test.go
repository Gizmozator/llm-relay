// Internal test for the fed perf axis parse (#68): the API must parse the
// store-minted bucket labels with the store's exported layout constant, and
// a label that constant cannot parse (the two sides drifted) must be logged,
// not silently dropped along with both live-telemetry folds.
package api

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/hoststats"
)

func TestFedPerfAxisSharedLayout(t *testing.T) {
	// The shared constant parses what the store mints.
	got, err := fedPerfAxis([]string{"2026-11-28T14:03", "2026-11-28T15:03"})
	if err != nil {
		t.Fatalf("valid axis: %v", err)
	}
	if want := time.Date(2026, 11, 28, 14, 3, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("axis start = %v, want %v", got, want)
	}

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	// Empty axis: honest emptiness (no rows in the window), not drift —
	// it must not parse and must not log.
	if _, err := fedPerfAxis(nil); err == nil {
		t.Error("empty axis parsed, want a parse error")
	}
	if buf.Len() != 0 {
		t.Errorf("empty axis logged %q, want silence", buf.String())
	}

	// Drift: a non-empty axis the shared layout cannot parse drops both
	// live-telemetry folds — the one failure mode that must never be
	// silent. The log must name the offending label.
	buf.Reset()
	if _, err := fedPerfAxis([]string{"2026-11-28 14:03"}); err == nil {
		t.Error("drifted label parsed, want a parse error")
	}
	if !strings.Contains(buf.String(), "2026-11-28 14:03") {
		t.Errorf("drift log = %q, want it to name the offending label", buf.String())
	}
}

// #69: availability is axis- and sample-count-driven — an unparseable or
// empty axis is not "available" (nothing to align to, no empty-chart-with-
// no-reason), and a transient sampler failure keeps the ring's history
// available with the reason as a warning beside the data.
func TestFedPerfHostAvailability(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.stat", "usage_usec 1000000\n")
	write("memory.current", "20971520\n")
	write("memory.stat", "inactive_file 0\n")
	write("memory.max", "max\n")
	clk := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	smp := hoststats.New(dir, time.Minute, func() time.Time { return clk })
	smp.SampleNow() // prime the usage baseline
	write("cpu.stat", "usage_usec 1500000\n")
	clk = clk.Add(time.Minute)
	smp.SampleNow() // one real sample in the ring
	s := &Server{HostStats: smp}
	axis := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)

	// Unwired sampler: a machine-side cause with its own kind.
	out := (&Server{}).fedPerfHost(axis, true, time.Minute, 120)
	if out["available"] != false || out["reason_kind"] != "unwired" {
		t.Errorf("unwired host = %v, want unavailable with the unwired kind", out)
	}
	// Healthy: axis + samples inside it → available, no reason, no kind.
	out = s.fedPerfHost(axis, true, time.Minute, 120)
	if out["available"] != true || out["reason"] != nil || out["reason_kind"] != nil {
		t.Errorf("healthy host = %v, want available with no reason/kind", out)
	}
	// #69a: unparseable axis (store/API drift) — the fold is skipped, so
	// "available" would promise an empty chart with no explanation.
	out = s.fedPerfHost(time.Time{}, false, time.Minute, 120)
	if out["available"] != false || out["reason"] == nil || out["reason_kind"] != "axis" {
		t.Errorf("axis-fail host = %v, want unavailable with an axis-kind reason", out)
	}
	// Empty axis (no rows in the window): same — nothing to plot.
	out = s.fedPerfHost(time.Time{}, false, time.Minute, 0)
	if out["available"] != false || out["reason"] == nil || out["reason_kind"] != "axis" {
		t.Errorf("empty-axis host = %v, want unavailable with an axis-kind reason", out)
	}
	// ocr round: the ring holds samples but NONE inside this window (a
	// past calendar window beyond the ring's reach) — availability is
	// window-scoped, so this is unavailable with its own kind, not the
	// misleading "history exists" pass.
	out = s.fedPerfHost(axis.Add(-5*time.Hour), true, time.Minute, 120)
	if out["available"] != false {
		t.Errorf("out-of-window ring = %v, want unavailable", out)
	}
	if r, _ := out["reason"].(string); !strings.Contains(r, "no host samples fall inside this window") || out["reason_kind"] != "window" {
		t.Errorf("out-of-window reason/kind = %v/%v, want the window explanation", out["reason"], out["reason_kind"])
	}

	// #69b: transient sampler failure with history — the ring keeps its
	// honest gaps: available stays true, the reason is a warning beside
	// the data, and the folded series still carries the sample that landed.
	if err := os.Remove(filepath.Join(dir, "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	smp.SampleNow() // fails: reason set, ring untouched
	out = s.fedPerfHost(axis, true, time.Minute, 120)
	if out["available"] != true {
		t.Errorf("sampler blip dropped the history: %v, want available", out)
	}
	if r, _ := out["reason"].(string); !strings.Contains(r, "cpu.stat unreadable") || out["reason_kind"] != "sampler" {
		t.Errorf("blip reason/kind = %v/%v, want the sampler's warning as a sampler-kind", out["reason"], out["reason_kind"])
	}
	cpu, _ := out["cpu_pct"].([]*float64)
	var n int
	for _, v := range cpu {
		if v != nil {
			n++
		}
	}
	if n != 1 {
		t.Errorf("blip folded %d cpu points, want the one sample still in the ring", n)
	}

	// #81: the same failing sampler over an EMPTY window (n == 0 — no usage
	// rows, so no bucket axis) must still name the sampler. The axis
	// message used to overwrite the sampler's reason here, and the page then
	// advised widening a window that cannot fix a broken cgroup read.
	// Precedence: unwired > sampler > axis/window.
	out = s.fedPerfHost(time.Time{}, false, time.Minute, 0)
	if out["available"] != false {
		t.Errorf("sampler failure at n=0 = %v, want unavailable", out)
	}
	if r, _ := out["reason"].(string); !strings.Contains(r, "cpu.stat unreadable") || out["reason_kind"] != "sampler" {
		t.Errorf("empty-window sampler reason/kind = %v/%v, want the sampler's cause as a sampler-kind",
			out["reason"], out["reason_kind"])
	}
	// Same precedence on an unparseable axis with rows in the window: the
	// drift is logged by fedPerfAxis, the operator-facing cause is the
	// sampler.
	out = s.fedPerfHost(time.Time{}, false, time.Minute, 120)
	if out["reason_kind"] != "sampler" {
		t.Errorf("axis-fail with a failing sampler = %v/%v, want the sampler kind",
			out["reason"], out["reason_kind"])
	}
}
