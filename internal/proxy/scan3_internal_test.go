// Scan-3 (#137) internal pins: independent decode of the Responses output
// sources, and the upstream transport's idle-connection bound.
package proxy

import (
	"net/http"
	"testing"
	"time"
)

// A malformed `output` item used to fail the WHOLE body unmarshal and
// discard a perfectly decoded output_text (silent under-billing). The two
// sources must be decoded independently now.
func TestResponsesOutputDecodedIndependently(t *testing.T) {
	// output_text is fine; one output item has text as an object.
	// Pre-fix: whole unmarshal fails → 0 chars.
	body := []byte(`{"output_text":"hello world",` +
		`"output":[{"content":[{"text":{"broken":1}}]}]}`)
	chars, _ := completionTextStats(EpResponses, body)
	if chars != 11 {
		t.Errorf("chars = %d, want 11 — a malformed output item discarded output_text", chars)
	}
	// No output_text: a bad item may zero only itself, its siblings still
	// contribute. Pre-fix: whole unmarshal fails → 0 chars.
	body = []byte(`{"output":[{"content":[{"text":"good"}]},` +
		`{"content":[{"text":{"x":1}}]},` +
		`{"content":[{"text":"more"}]}]}`)
	chars, _ = completionTextStats(EpResponses, body)
	if chars != 8 {
		t.Errorf("chars = %d, want 8 (good+more) — one off-shape item took down the array", chars)
	}
	// Well-formed bodies keep their old numbers: output_text wins, output
	// is the fallback only when output_text contributed nothing.
	body = []byte(`{"output_text":"aa","output":[{"content":[{"text":"bbbb"}]}]}`)
	chars, _ = completionTextStats(EpResponses, body)
	if chars != 2 {
		t.Errorf("chars = %d, want 2 (output_text suppresses the output scan)", chars)
	}
	body = []byte(`{"output_text":null,"output":[{"content":[{"text":"fallback"}]}]}`)
	chars, _ = completionTextStats(EpResponses, body)
	if chars != 8 {
		t.Errorf("chars = %d, want 8 (null output_text falls back to output)", chars)
	}
}

// The upstream transport must age idle connections out: zero means "never",
// which pins stale sockets to a backend whose host changed (DNS rotation,
// container recreate) until the OS notices.
func TestTransportIdleConnTimeout(t *testing.T) {
	h := New(nil, nil, false)
	sd, ok := h.Client.Transport.(*schemeDispatch)
	if !ok {
		t.Fatalf("client transport = %T, want *schemeDispatch", h.Client.Transport)
	}
	tr, ok := sd.inner.(*http.Transport)
	if !ok {
		t.Fatalf("inner transport = %T, want *http.Transport", sd.inner)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
}
