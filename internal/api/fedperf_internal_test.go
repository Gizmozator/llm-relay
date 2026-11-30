// Internal test for the fed perf axis parse (#68): the API must parse the
// store-minted bucket labels with the store's exported layout constant, and
// a label that constant cannot parse (the two sides drifted) must be logged,
// not silently dropped along with both live-telemetry folds.
package api

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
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
