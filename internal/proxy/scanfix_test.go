// Whole-repo scan fix round: usage-extraction hardening — negative usage
// fields must fall back to the estimate (never meter negative tokens with
// ok=true), the Anthropic bucket sum must saturate instead of wrapping,
// and the estimate's text stats must survive content-part arrays.
package proxy

import (
	"math"
	"strconv"
	"testing"

	"llm-relay/internal/store"
)

func TestExtractUsageRejectsNegativeFields(t *testing.T) {
	// Negative prompt + positive completion: the old all-zero guard passed
	// this through with ok=true and metered a NEGATIVE prompt (suppressing
	// the estimate fallback). It must now fall back.
	if tok, ok := ExtractUsage(EpChat, []byte(
		`{"usage":{"prompt_tokens":-50,"completion_tokens":10}}`)); ok {
		t.Errorf("chat negative prompt accepted: %+v", tok)
	}
	if tok, ok := ExtractUsage(EpChat, []byte(
		`{"usage":{"prompt_tokens":10,"completion_tokens":-5}}`)); ok {
		t.Errorf("chat negative completion accepted: %+v", tok)
	}
	if tok, ok := ExtractUsage(EpChat, []byte(
		`{"usage":{"prompt_tokens":10,"completion_tokens":5,`+
			`"prompt_tokens_details":{"cached_tokens":-1}}}`)); ok {
		t.Errorf("chat negative cached accepted: %+v", tok)
	}
	if tok, ok := ExtractUsage(EpResponses, []byte(
		`{"usage":{"input_tokens":-7,"output_tokens":3}}`)); ok {
		t.Errorf("responses negative input accepted: %+v", tok)
	}
	if tok, ok := ExtractUsage(EpResponses, []byte(
		`{"usage":{"input_tokens":7,"output_tokens":3,`+
			`"input_tokens_details":{"cached_tokens":-2}}}`)); ok {
		t.Errorf("responses negative cached accepted: %+v", tok)
	}
	if tok, ok := ExtractUsage(EpMessages, []byte(
		`{"usage":{"input_tokens":-1,"output_tokens":4}}`)); ok {
		t.Errorf("messages negative input accepted: %+v", tok)
	}
	// The healthy shapes still meter (no over-reject).
	tok, ok := ExtractUsage(EpChat, []byte(
		`{"usage":{"prompt_tokens":10,"completion_tokens":5,`+
			`"prompt_tokens_details":{"cached_tokens":4}}}`))
	if !ok || tok.Prompt != 10 || tok.Completion != 5 || tok.Cached != 4 {
		t.Errorf("healthy chat usage rejected or mangled: %+v ok=%v", tok, ok)
	}
}

func TestExtractUsageMessagesBucketSumSaturates(t *testing.T) {
	// Individually-valid buckets whose SUM wraps int64 used to persist a
	// NEGATIVE Prompt. The sum must saturate at MaxInt64 instead.
	body := `{"usage":{"input_tokens":` + strconv.FormatInt(math.MaxInt64-1, 10) +
		`,"output_tokens":5,"cache_read_input_tokens":` + strconv.FormatInt(math.MaxInt64-1, 10) + `}}`
	tok, ok := ExtractUsage(EpMessages, []byte(body))
	if !ok {
		t.Fatal("saturating sum must still meter")
	}
	if tok.Prompt < 0 {
		t.Fatalf("Prompt wrapped negative: %d", tok.Prompt)
	}
	if tok.Prompt != math.MaxInt64 {
		t.Errorf("Prompt = %d, want MaxInt64 saturation", tok.Prompt)
	}
}

func TestCompletionTextStatsContentPartArray(t *testing.T) {
	// A content-part ARRAY (multimodal shape) used to fail the whole typed
	// unmarshal → 0 stats → the estimate billed a text-producing response
	// at 0 completion. Both shapes must yield the text.
	arr := []byte(`{"choices":[{"message":{"content":[` +
		`{"type":"text","text":"hello there friend"}]}}]}`)
	chars, words := completionTextStats(EpChat, arr)
	if chars == 0 || words != 3 {
		t.Errorf("content-part array: chars=%d words=%d, want the array text counted", chars, words)
	}
	str := []byte(`{"choices":[{"message":{"content":"hello there friend"}}]}`)
	c2, w2 := completionTextStats(EpChat, str)
	if c2 != chars || w2 != words {
		t.Errorf("string shape (%d,%d) must match array shape (%d,%d)", c2, w2, chars, words)
	}
}

// Synthetic and remote bases must carry the client's query string: their
// receivers (RoundTripFed, the remote Registry) rebuild a Req frame from
// this URL's Path+RawQuery — dropping it here made the frame's Query field
// dead plumbing. Plain engines keep the old contract (query dropped).
func TestJoinBackendURLQuery(t *testing.T) {
	peer := store.PeerBackendURL(7)
	if got := joinBackendURL(peer, "/v1/chat/completions", "a=1&b=2"); got != peer+"/v1/chat/completions?a=1&b=2" {
		t.Errorf("synthetic with query = %q", got)
	}
	if got := joinBackendURL(peer, "/v1/models", ""); got != peer+"/v1/models" {
		t.Errorf("synthetic without query = %q", got)
	}
	remote := "remote://42"
	if got := joinBackendURL(remote, "/v1/embeddings", "q=x"); got != remote+"/v1/embeddings?q=x" {
		t.Errorf("remote with query = %q", got)
	}
	if got := joinBackendURL("http://engine:8080/", "/v1/chat/completions", "a=1"); got != "http://engine:8080/v1/chat/completions" {
		t.Errorf("plain engine must keep dropping the query, got %q", got)
	}
}

func TestStreamUsageAnthropicDeltaNeedsPositiveOutput(t *testing.T) {
	// message_start carries the input side; a message_delta whose usage
	// object lacks output_tokens used to set the delta flag at 0, and
	// result()'s both-flag branch returned Completion:0 with ok=true —
	// under-billed with the estimate skipped. Without a positive output
	// count the accumulator must report "no usage" so the caller estimates.
	start := `{"type":"message_start","message":{"usage":{"input_tokens":100}}}`
	deltaNoOut := `{"type":"message_delta","usage":{"stop_reason":"end_turn"}}`
	if _, ok := StreamUsage(EpMessages, sseBody(start, deltaNoOut)); ok {
		t.Error("delta without output_tokens must NOT count as usage (estimate expected)")
	}
	// A negative output count is equally untrusted.
	deltaNeg := `{"type":"message_delta","usage":{"output_tokens":-3}}`
	if _, ok := StreamUsage(EpMessages, sseBody(start, deltaNeg)); ok {
		t.Error("delta with negative output_tokens must NOT count as usage")
	}
	// The honest stream still meters.
	deltaOK := `{"type":"message_delta","usage":{"output_tokens":42}}`
	tok, ok := StreamUsage(EpMessages, sseBody(start, deltaOK))
	if !ok || tok.Prompt != 100 || tok.Completion != 42 {
		t.Errorf("honest stream = %+v ok=%v, want 100/42", tok, ok)
	}
}

// sseBody wraps payload lines into a raw SSE body as StreamUsage consumes it.
func sseBody(payloads ...string) []byte {
	out := ""
	for _, p := range payloads {
		out += "data: " + p + "\n\n"
	}
	return []byte(out)
}
