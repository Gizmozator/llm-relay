// Internal (package proxy) regression tests for the scan-2 Go fix batch:
// tolerant streaming/non-streaming text stats (#47, #54).
package proxy

import "testing"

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
}
