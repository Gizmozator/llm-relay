// #63: the Anthropic estimation fallback must survive the shapes a compat
// upstream actually sends — string-shaped content (the #47 failure class that
// was already fixed for EpChat/EpResponses) and thinking blocks whose text
// lives in `thinking`, not `text` — and the streaming mirror must count
// thinking_delta exactly like text_delta.
package proxy

import "testing"

func TestCompletionTextStatsMessagesStringContent(t *testing.T) {
	// A plain-string content (Anthropic allows it; compat upstreams emit it)
	// used to fail the typed block-array unmarshal → 0 stats → the estimate
	// billed a text-producing response at Completion 0.
	body := []byte(`{"content":"hello there friend"}`)
	chars, words := completionTextStats(EpMessages, body)
	if chars != 18 {
		t.Errorf("string content: chars = %d, want 18", chars)
	}
	if words != 3 {
		t.Errorf("string content: words = %d, want 3", words)
	}
	// The billing pin: an estimate must come out > 0, not Completion 0.
	if tok := EstimateTokens(0, chars, words); tok.Completion <= 0 {
		t.Errorf("string content estimated Completion = %d, want > 0", tok.Completion)
	}
	// The block-array shape still works (no regression).
	arr := []byte(`{"content":[{"type":"text","text":"hello there friend"}]}`)
	c2, w2 := completionTextStats(EpMessages, arr)
	if c2 != chars || w2 != words {
		t.Errorf("array shape (%d,%d) must match string shape (%d,%d)", c2, w2, chars, words)
	}
}

func TestCompletionTextStatsMessagesThinkingBlocks(t *testing.T) {
	// Thinking-only output: upstream output_tokens counts it, so the
	// estimate must see it — the text lives in `thinking`, not `text`.
	only := []byte(`{"content":[{"type":"thinking","thinking":"reasoning about it"}]}`)
	chars, words := completionTextStats(EpMessages, only)
	if chars != 18 {
		t.Errorf("thinking-only: chars = %d, want 18", chars)
	}
	if tok := EstimateTokens(0, chars, words); tok.Completion <= 0 {
		t.Errorf("thinking-only estimated Completion = %d, want > 0", tok.Completion)
	}
	// Mixed blocks sum BOTH texts (trailing space keeps the word count
	// exact; flatten concatenates parts without a separator).
	mixed := []byte(`{"content":[` +
		`{"type":"thinking","thinking":"aa bb "},` +
		`{"type":"text","text":"cc dd ee"}]}`)
	chars, words = completionTextStats(EpMessages, mixed)
	if chars != 14 { // "aa bb " + "cc dd ee"
		t.Errorf("mixed: chars = %d, want 14", chars)
	}
	if words != 5 {
		t.Errorf("mixed: words = %d, want 5", words)
	}
}

func TestSSEMessagesThinkingDeltaCounts(t *testing.T) {
	// Streaming mirror: thinking_delta carries reasoning in `thinking`; it
	// must accumulate like text_delta — a usage-less compat engine falls
	// back to these stats, and invisible thinking under-bills the stream.
	acc := newSSEAccum(EpMessages)
	feedAll(t, acc, []string{
		`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hm hm"}}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"yes"}}`,
	})
	if acc.textChars != 8 { // "hm hm" (5) + "yes" (3)
		t.Errorf("textChars = %d, want 8", acc.textChars)
	}
	if acc.textWords != 3 {
		t.Errorf("textWords = %d, want 3", acc.textWords)
	}
	// No usage was carried: the accumulator must report not-found so the
	// caller estimates from the (now complete) text stats.
	if _, ok := acc.result(); ok {
		t.Error("stream carried no usage; result must report not-found so the caller estimates")
	}
}
