// End-to-end tests for POST /v1/moderations (#122): byte-faithful verdict
// passthrough, honest metering (the input text is estimated — string AND
// string-array forms, ALL elements; the verdict reply never reaches the
// completion text estimator; an engine usage block wins), and the stream
// path riding the same per-endpoint rule.
package proxy_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// moderationsVerdict is a byte-exact OpenAI moderations reply (the shape
// the engine answers; the relay must forward it untouched).
const moderationsVerdict = `{"id":"modr-1","model":"moderation-upstream","results":[{"flagged":true,"categories":{"harassment":true,"violence":false},"category_scores":{"harassment":0.91,"violence":0.02}}]}`

// moderationStub answers the verdict JSON (optionally with a usage block).
func moderationStub(extra string) *audioStub {
	return &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, moderationsVerdict[:len(moderationsVerdict)-1]+extra+"}")
	}}
}

// Passthrough + the core metering rule: the reply is byte-faithful, the row
// bills prompt = chars/4 of the request's input text, completion 0,
// estimated. If the verdict reply had reached completionTextStats (the
// default fallback), completion would be > 0 — that is the lie this pins.
func TestModerationsPassthroughAndInputEstimate(t *testing.T) {
	stub := moderationStub("")
	h := newHarness(t, stub)
	input := strings.Repeat("a", 80) // 80 chars → 20 estimated prompt tokens
	resp := h.post(t, "/v1/moderations", `{"model":"pub-model","input":"`+input+`"}`, nil)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, []byte(moderationsVerdict)) {
		t.Errorf("verdict reply not byte-faithful:\n got %s\nwant %s", got, moderationsVerdict)
	}
	row := h.usageRow(t)
	if row.Endpoint != "moderations" || row.Status != 200 {
		t.Fatalf("endpoint/status = %s/%d, want moderations/200", row.Endpoint, row.Status)
	}
	if row.Prompt != 20 {
		t.Errorf("prompt = %d, want 20 (chars/4 of the input field)", row.Prompt)
	}
	if row.Completion != 0 {
		t.Errorf("completion = %d, want 0 — the text estimator ran over the verdict reply", row.Completion)
	}
	if !row.Estimated {
		t.Error("estimated must be true for the fallback")
	}
}

// Decision 5: the input estimate covers BOTH OpenAI shapes — a plain string
// and a string ARRAY — and the array's elements are SUMMED. Billing only
// the first element would silently under-bill a batch: 40+40+80 = 160 chars
// → 40 tokens; first-only would answer 10.
func TestModerationsArrayInputSumsAllElements(t *testing.T) {
	stub := moderationStub("")
	h := newHarness(t, stub)
	body, _ := json.Marshal(map[string]any{
		"model": "pub-model",
		"input": []string{strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 80)},
	})
	resp := h.post(t, "/v1/moderations", string(body), nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 40 {
		t.Errorf("prompt = %d, want 40 (chars/4 of ALL array elements summed; 10 would mean first-only billing)", row.Prompt)
	}
	if row.Completion != 0 || !row.Estimated {
		t.Errorf("completion/estimated = %d/%v, want 0/true", row.Completion, row.Estimated)
	}
}

// The usage-wins law everywhere: an engine that reports a usage block on
// the verdict reply is authoritative — the input estimate does not run and
// the row is not flagged estimated.
func TestModerationsUsageBlockWins(t *testing.T) {
	stub := moderationStub(`,"usage":{"prompt_tokens":123,"completion_tokens":45}`)
	h := newHarness(t, stub)
	input := strings.Repeat("a", 80) // would estimate 20 — must NOT be used
	resp := h.post(t, "/v1/moderations", `{"model":"pub-model","input":"`+input+`"}`, nil)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 123 || row.Completion != 45 {
		t.Errorf("tokens = %d/%d, want 123/45 (usage block must win)", row.Prompt, row.Completion)
	}
	if row.Estimated {
		t.Error("reported usage must not be flagged estimated")
	}
}

// A body whose input is absent or not string-shaped meters nothing rather
// than guessing (the estimate reads the input field, not the whole body).
func TestModerationsUnreadableInputMetersZero(t *testing.T) {
	for _, body := range []string{`{"model":"pub-model"}`, `{"model":"pub-model","input":null}`, `{"model":"pub-model","input":42}`} {
		stub := moderationStub("")
		h := newHarness(t, stub)
		resp := h.post(t, "/v1/moderations", body, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		row := h.usageRow(t)
		if row.Prompt != 0 || row.Completion != 0 {
			t.Errorf("body %s: tokens = %d/%d, want 0/0", body, row.Prompt, row.Completion)
		}
	}
}

// An upstream that STREAMS at a moderations request is broken or hostile —
// it still gets the per-endpoint rule (#118/#120 discipline): the input
// text is billed, the SSE text stats never run over the stream.
func TestModerationsStreamPathSameRule(t *testing.T) {
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+strings.Repeat("A", 4000)+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		if fl, _ := w.(http.Flusher); fl != nil {
			fl.Flush()
		}
	}}
	h := newHarness(t, stub)
	input := strings.Repeat("b", 40) // 40 chars → 10
	resp := h.post(t, "/v1/moderations", `{"model":"pub-model","input":"`+input+`"}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 10 {
		t.Errorf("prompt = %d, want 10 (input-field estimate on the stream path too)", row.Prompt)
	}
	if row.Completion != 0 {
		t.Errorf("completion = %d, want 0 (no SSE-text estimate for moderations)", row.Completion)
	}
	if !row.Estimated {
		t.Error("estimated must be true")
	}
}

// Billing-evasion pin (#122 ocr): a non-string element must not zero the
// metering of the whole batch. A []string decode fails on ["text", 0] and
// falling through to 0 there would bill {"input":["huge text", 0]} at zero
// — a one-character evasion. The sum is per element: non-strings
// contribute nothing, strings always count.
func TestModerationsMixedArrayStillMetersStrings(t *testing.T) {
	stub := moderationStub("")
	h := newHarness(t, stub)
	body, _ := json.Marshal(map[string]any{
		"model": "pub-model",
		"input": []any{strings.Repeat("a", 80), 0},
	})
	resp := h.post(t, "/v1/moderations", string(body), nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 20 {
		t.Errorf("prompt = %d, want 20 (chars/4 of the string element; 0 means one non-string element zeroed the whole batch)", row.Prompt)
	}
}
