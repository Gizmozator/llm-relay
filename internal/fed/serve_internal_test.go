// Internal (package fed) regression tests for the raw2 fix round.
package fed

import (
	"bytes"
	"testing"
)

// Item 43: the meter window must SLIDE to the last cap bytes — usage
// payloads ride the END of the body, and the old early-return froze the
// window at the FIRST cap bytes, so any response over the cap lost its
// usage tail and went unmetered.
func TestTransitMeterWindowSlides(t *testing.T) {
	mt := &transitMeter{}
	first := bytes.Repeat([]byte("A"), transitMeterCap)
	mt.feed(first)
	if len(mt.tail.bytes()) != transitMeterCap {
		t.Fatalf("window = %d bytes, want cap %d", len(mt.tail.bytes()), transitMeterCap)
	}
	// A later chunk — the usage tail of a long response — must land in
	// the window (and push the old bytes out).
	tail := []byte(`data: {"usage":{"completion_tokens":9}}`)
	mt.feed(tail)
	if !bytes.HasSuffix(mt.tail.bytes(), tail) {
		t.Error("window froze at the first cap bytes; the usage tail was dropped")
	}
	if len(mt.tail.bytes()) != transitMeterCap {
		t.Errorf("window = %d bytes after trim, want cap %d", len(mt.tail.bytes()), transitMeterCap)
	}
	// A chunk larger than the cap keeps its own tail.
	huge := append(bytes.Repeat([]byte("B"), transitMeterCap*2), "END"...)
	mt.feed(huge)
	if !bytes.HasSuffix(mt.tail.bytes(), []byte("END")) || len(mt.tail.bytes()) != transitMeterCap {
		t.Errorf("oversized feed: suffix %q len %d, want END/%d", mt.tail.bytes()[len(mt.tail.bytes())-3:], len(mt.tail.bytes()), transitMeterCap)
	}
}

// Ticket #39: the ring must hold EXACTLY the last cap bytes for arbitrary
// chunk patterns (pre-cap growth, wrap-around, oversized chunks, empty
// feeds) — the sliding-window contract, checked against a reference.
func TestTransitMeterRingMatchesReference(t *testing.T) {
	patterns := [][]int{
		{10, transitMeterCap - 1, 5},
		{transitMeterCap, 1, transitMeterCap + 1},
		{1, 1, 1, transitMeterCap * 3},
		{64 << 10, 64 << 10, 64 << 10, 0, 100, transitMeterCap, 7},
		{0, 0, 5},
	}
	for pi, pat := range patterns {
		var w tailWindow
		var all []byte
		for _, n := range pat {
			chunk := make([]byte, n)
			for i := range chunk {
				chunk[i] = byte((len(all) + i) % 251)
			}
			w.feed(chunk)
			all = append(all, chunk...)
		}
		want := all
		if len(want) > transitMeterCap {
			want = want[len(want)-transitMeterCap:]
		}
		got := w.bytes()
		if len(got) != len(want) || !bytes.Equal(got, want) {
			t.Errorf("pattern %d: window mismatch (got %d bytes, want %d)", pi, len(got), len(want))
		}
	}
}

// Ticket #39: the point of the ring — once the window is full, feeding a
// chunk must not allocate (the old trim re-sliced into a fresh 512 KiB
// array per chunk: O(chunks×cap) churn on every long transit stream).
func TestTransitMeterRingSteadyStateDoesNotAllocate(t *testing.T) {
	var w tailWindow
	w.feed(bytes.Repeat([]byte("A"), transitMeterCap))
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	if n := testing.AllocsPerRun(50, func() { w.feed(chunk) }); n >= 1 {
		t.Errorf("steady-state feed allocated %.1f times per chunk, want 0 (ring regressed to copy-per-chunk)", n)
	}
}
