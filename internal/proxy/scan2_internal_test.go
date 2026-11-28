// Internal (package proxy) regression tests for the scan-2 Go fix batch:
// tolerant streaming/non-streaming text stats (#47, #54).
package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// [54] A compat upstream streaming delta content as a content-part ARRAY
// must not fail the frame unmarshal: the early return happens BEFORE the
// usage block, so a frame carrying both content and usage would lose the
// usage too — the caller then estimates a text-producing stream from zero
// text. The delta fields are RawMessage and flatten like the non-streaming
// path.
func TestScan2StreamChatArrayContentKeepsUsage(t *testing.T) {
	payload := `{"choices":[{"delta":{"content":[{"type":"text","text":"hello"}]}}],` +
		`"usage":{"prompt_tokens":7,"completion_tokens":3}}`
	tok, ok := StreamUsage(EpChat, sseBody(payload))
	if !ok || tok.Prompt != 7 || tok.Completion != 3 {
		t.Fatalf("array-content delta lost the usage: %+v ok=%v", tok, ok)
	}
	acc := newSSEAccum(EpChat)
	acc.feed([]byte(payload))
	if acc.textChars != 5 {
		t.Fatalf("flattened delta text = %d chars, want 5", acc.textChars)
	}
	// reasoning_content as an array must not break the frame either.
	reasoning := `{"choices":[{"delta":{"reasoning_content":[{"type":"text","text":"hm"}]}}]}`
	acc2 := newSSEAccum(EpChat)
	acc2.feed([]byte(reasoning))
	if acc2.textChars != 2 {
		t.Fatalf("array reasoning delta = %d chars, want 2", acc2.textChars)
	}
}

// [47] Non-streaming stats: reasoning_content arriving as an array (and
// Responses output_text as a plain string) must not fail the whole body
// unmarshal — 0 stats would bill a text-producing completion at ~0.
func TestScan2CompletionTextStatsTolerantShapes(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"content":"hi",` +
		`"reasoning_content":[{"type":"text","text":"because"}]}}]}`)
	chars, _ := completionTextStats(EpChat, body)
	if chars != 9 { // "hi" + "because"
		t.Fatalf("chat stats with array reasoning = %d chars, want 9", chars)
	}
	chars, _ = completionTextStats(EpResponses, []byte(`{"output_text":"plain text"}`))
	if chars != 10 {
		t.Fatalf("responses stats with string output_text = %d chars, want 10", chars)
	}
	chars, _ = completionTextStats(EpResponses, []byte(`{"output_text":["one ","two"]}`))
	if chars != 7 {
		t.Fatalf("responses stats with array output_text = %d chars, want 7", chars)
	}
	// [ocr 1] The `output` fallback keys on "output_text contributed no
	// text", not on the raw JSON being empty bytes: null, [] and "" all
	// carry raw bytes yet add nothing — the text lives in `output` and the
	// fallback must run (0 stats would bill a text response at ~0).
	fb := `{"output_text":null,"output":[{"content":[{"text":"real"}]}]}`
	if chars, _ = completionTextStats(EpResponses, []byte(fb)); chars != 4 {
		t.Fatalf("null output_text must fall back to output, got %d chars", chars)
	}
	fb = `{"output_text":[],"output":[{"content":[{"text":"real"}]}]}`
	if chars, _ = completionTextStats(EpResponses, []byte(fb)); chars != 4 {
		t.Fatalf("empty-array output_text must fall back to output, got %d chars", chars)
	}
	fb = `{"output_text":"","output":[{"content":[{"text":"real"}]}]}`
	if chars, _ = completionTextStats(EpResponses, []byte(fb)); chars != 4 {
		t.Fatalf("empty-string output_text must fall back to output, got %d chars", chars)
	}
	// A non-empty output_text still SUPPRESSES the output scan (no double
	// count) — the property the old len()==0 guard provided.
	fb = `{"output_text":"x","output":[{"content":[{"text":"real"}]}]}`
	if chars, _ = completionTextStats(EpResponses, []byte(fb)); chars != 1 {
		t.Fatalf("non-empty output_text must suppress the output scan, got %d chars", chars)
	}
}

// [ocr 7] clientIP shares the ratelimit XFF rule: an empty or junk
// rightmost entry must fall back to the socket address, not stamp "" as
// the ClientIP of every client that sends a trailing-comma header (the
// metering rows and access log would collapse them onto one identity).
func TestScan2ClientIPFallsBackLikeSourceIP(t *testing.T) {
	h := &Handler{TrustProxyHeaders: true}
	mk := func(xff string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r.RemoteAddr = "192.0.2.7:52100"
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	for _, xff := range []string{"1.2.3.4,", "1.2.3.4, ", "unknown", " , "} {
		if got := h.clientIP(mk(xff)); got != "192.0.2.7" {
			t.Errorf("XFF %q: clientIP = %q, want the peer 192.0.2.7", xff, got)
		}
	}
	if got := h.clientIP(mk("203.0.113.9, 198.51.100.4")); got != "198.51.100.4" {
		t.Errorf("valid XFF regressed: got %q", got)
	}
	// Trust off: the header never speaks.
	h.TrustProxyHeaders = false
	if got := h.clientIP(mk("203.0.113.9")); got != "192.0.2.7" {
		t.Errorf("trust off: got %q, want the peer", got)
	}
}
