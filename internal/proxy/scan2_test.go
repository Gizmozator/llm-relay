// End-to-end regression test for the scan-2 Go fix batch: a delta-only
// Anthropic stream must not bill the whole input side at zero (#55).
package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// [55] An Anthropic-compat upstream that omits message_start usage and
// then sends a real message_delta: result() returns the honest completion
// count with ok=true (a partial row beats nothing for the fed hub), but
// that used to suppress the relay's own prompt-size estimate — the entire
// input side billed 0. The relay knows len(body): estimate the input half.
func TestScan2AnthropicDeltaOnlyBillsPrompt(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hello\"}}\n\n"))
		w.Write([]byte("data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":42}}\n\n"))
	}))
	defer up.Close()
	h := newHarnessWithURL(t, up)
	body := `{"model":"pub-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/messages", body, nil)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Completion != 42 {
		t.Fatalf("completion = %d, want the real 42", row.Completion)
	}
	if row.Prompt == 0 {
		t.Fatal("delta-only capture billed the input side at zero (estimate suppressed)")
	}
	if !row.Estimated {
		t.Error("row must be marked estimated (the prompt half is an estimate)")
	}
}
