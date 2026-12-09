// Dialect definitions: per-endpoint usage extraction and session derivation.
package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/pricing"
)

// Endpoint identifiers stored in usage_log.endpoint.
const (
	EpChat        = "chat"
	EpCompletions = "completions"
	EpResponses   = "responses"
	EpMessages    = "messages"
	EpEmbeddings  = "embeddings"
	EpImages      = "images"
	// Audio endpoints (#120): speech is JSON in / binary audio out,
	// transcriptions and translations are multipart in / JSON {text} out.
	EpSpeech         = "speech"
	EpTranscriptions = "transcriptions"
	EpTranslations   = "translations"
	// Image edits and variations (#121): multipart in (image file +
	// prompt / mask), reply shape identical to generations.
	EpImageEdits      = "image_edits"
	EpImageVariations = "image_variations"
	// Moderations (#122): plain JSON passthrough of the engine's verdict;
	// the request's input text is the metered side (see the EpModerations
	// rules in handle()).
	EpModerations = "moderations"
)

// ExtractUsage parses the usage block of a non-streaming response body for
// the given endpoint. ok=false when the response carries no usage at all.
func ExtractUsage(endpoint string, body []byte) (tok pricing.Tokens, ok bool) {
	switch endpoint {
	case EpChat, EpCompletions, EpEmbeddings,
		// Audio endpoints (#120, Decision 4): replies carry no usage block
		// in practice (ok=false → the caller's per-endpoint rule), but an
		// engine that DOES report usage is authoritative — same OpenAI
		// shape as chat.
		EpSpeech, EpTranscriptions, EpTranslations,
		// Moderations (#122): verdict replies carry no usage block in
		// practice (ok=false → the caller's input-text rule), but the same
		// authority law holds — an engine that reports usage wins.
		EpModerations:
		var v struct {
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				Details          *struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &v); err != nil || v.Usage == nil {
			return tok, false
		}
		// An empty "usage":{} block (some gateways emit it on error paths)
		// is NOT an authoritative zero: accepting it would meter 0 tokens
		// where the estimate fallback would get closer. Treat all-zero as
		// "no usage reported".
		if v.Usage.PromptTokens <= 0 && v.Usage.CompletionTokens <= 0 {
			return pricing.Tokens{}, false
		}
		// ANY negative field makes the block untrustworthy: a mixed
		// payload (negative prompt, positive completion) passes the
		// all-zero guard above and would meter negative tokens with
		// ok=true — suppressing the estimate fallback and poisoning the
		// ledger. Reject the whole block; the estimate is closer than a
		// negative line in usage_log.
		if v.Usage.PromptTokens < 0 || v.Usage.CompletionTokens < 0 ||
			(v.Usage.Details != nil && v.Usage.Details.CachedTokens < 0) {
			return pricing.Tokens{}, false
		}
		tok.Prompt = v.Usage.PromptTokens
		tok.Completion = v.Usage.CompletionTokens
		if v.Usage.Details != nil {
			tok.Cached = v.Usage.Details.CachedTokens
		}
		return tok, true

	case EpResponses:
		var v struct {
			Usage *struct {
				Input   int64 `json:"input_tokens"`
				Output  int64 `json:"output_tokens"`
				Details *struct {
					Cached int64 `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &v); err != nil || v.Usage == nil {
			return tok, false
		}
		if v.Usage.Input <= 0 && v.Usage.Output <= 0 {
			return pricing.Tokens{}, false
		}
		// Same rule as the chat branch: any negative field is not
		// authoritative usage — fall back to the estimate.
		if v.Usage.Input < 0 || v.Usage.Output < 0 ||
			(v.Usage.Details != nil && v.Usage.Details.Cached < 0) {
			return pricing.Tokens{}, false
		}
		tok.Prompt = v.Usage.Input
		tok.Completion = v.Usage.Output
		if v.Usage.Details != nil {
			tok.Cached = v.Usage.Details.Cached
		}
		return tok, true

	case EpImages, EpImageEdits, EpImageVariations:
		// gpt-image-1 reports token usage on image replies; DALL-E 3 does
		// not report any (the caller's no-estimate rule then meters a real
		// 0-token image event). Same authority rules as the responses
		// branch: all-zero is "no usage reported", any negative field
		// makes the block untrustworthy. The #121 endpoints answer the same
		// reply shape, so the same reader serves them.
		var v struct {
			Usage *struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
				Total  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &v); err != nil || v.Usage == nil {
			return tok, false
		}
		if v.Usage.Input <= 0 && v.Usage.Output <= 0 {
			return pricing.Tokens{}, false
		}
		if v.Usage.Input < 0 || v.Usage.Output < 0 || v.Usage.Total < 0 {
			return pricing.Tokens{}, false
		}
		tok.Prompt = v.Usage.Input
		tok.Completion = v.Usage.Output
		return tok, true

	case EpMessages:
		var v struct {
			Usage *struct {
				Input         int64 `json:"input_tokens"`
				Output        int64 `json:"output_tokens"`
				CacheRead     int64 `json:"cache_read_input_tokens"`
				CacheCreation int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &v); err != nil || v.Usage == nil {
			return tok, false
		}
		u := v.Usage
		if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheCreation < 0 {
			return pricing.Tokens{}, false // same negative-field rule
		}
		// Anthropic input_tokens EXCLUDES the cache buckets; normalize to the
		// OpenAI convention where Prompt is the total input. The buckets are
		// individually valid but their SUM can wrap int64 (hostile upstream,
		// pricing.go's threat model) — saturate instead of persisting a
		// negative Prompt.
		tok.Prompt = addSat(addSat(u.Input, u.CacheRead), u.CacheCreation)
		tok.Completion = u.Output
		tok.Cached = u.CacheRead
		tok.CacheWrite = u.CacheCreation
		if tok.Prompt <= 0 && tok.Completion <= 0 {
			return pricing.Tokens{}, false
		}
		return tok, true
	}
	return tok, false
}

// addSat adds two non-negative int64s, saturating at MaxInt64 rather than
// wrapping (cf. pricing's maxComponent saturation: a poisoned usage row must
// never flip a signed total negative).
func addSat(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// maxNField bounds the multipart `n` form-field read (#121). A count that
// needs more digits than an int64 is not a real request; refusing it at the
// read lands on the default instead of parsing garbage.
const maxNField = 24

// ImageCount returns how many images an image reply delivered (#118
// decision 2, #121 for the multipart endpoints): the length of the reply's
// data array when the body is a parseable image reply with a non-empty
// data array — the reply is what the client actually got, and request n
// lies when the engine returns fewer. Otherwise it falls back to the
// request's n (default 1). The request boundary selects the fallback path:
// "" is the JSON body (byte-for-byte the #118 behavior); a non-empty
// boundary reads `n` from the multipart FORM FIELD (#121 decision 2 — on
// a multipart request the JSON parse would never see n and silently bill 1
// where the client asked for n>1). Never negative: a hostile n (negative,
// a non-number that fails the parse, oversized, or a broken body) lands on
// the default. Returns 1 for any other endpoint (defensive: the recording
// path only calls this for the image endpoints).
func ImageCount(endpoint string, reqBody, respBody []byte, boundary string) int64 {
	if endpoint != EpImages && endpoint != EpImageEdits && endpoint != EpImageVariations {
		return 1
	}
	var v struct {
		// RawMessage elements: the array may carry any object shape
		// (b64_json, url, revised_prompt) — only its LENGTH matters, and a
		// typed element struct would fail the unmarshal on shapes it was
		// not written for and lose the count.
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(respBody, &v) == nil && len(v.Data) > 0 {
		return int64(len(v.Data))
	}
	if boundary != "" {
		// Multipart request: n is a FORM FIELD. Same hostility rules as
		// the JSON path: absent, empty, non-numeric, zero, negative or an
		// unreadable body all land on the default 1.
		if s, err := peekMultipartField(reqBody, boundary, "n", maxNField); err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil && n > 0 {
				return n
			}
		}
		return 1
	}
	var req struct {
		// RawMessage, not int64: a request whose n is absent, null, or a
		// non-number must not fail the whole unmarshal and take a valid
		// read down with it — n is read on its own and defaults to 1.
		N json.RawMessage `json:"n"`
	}
	if json.Unmarshal(reqBody, &req) == nil {
		var n int64
		if json.Unmarshal(req.N, &n) == nil && n > 0 {
			return n
		}
	}
	return 1
}

// DeriveSession returns a stable session id for a conversation-shaped request
// when the client did not send X-Session-Id: hash(key, model, first user
// message) — every follow-up turn of the same conversation carries the same
// first message, so they group together. Returns "" when no user message can
// be found (or the endpoint is not conversation-shaped).
func DeriveSession(endpoint string, body []byte, keyID int64, model string) string {
	var text string
	switch endpoint {
	case EpChat, EpCompletions:
		var v struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			// RawMessage, not string: the completions API also allows an
			// ARRAY of prompts (or token arrays), and a typed string field
			// would fail the whole unmarshal — losing the messages too.
			Prompt json.RawMessage `json:"prompt"`
		}
		if json.Unmarshal(body, &v) == nil {
			for _, m := range v.Messages {
				if m.Role != "user" {
					continue
				}
				// Skip empty user turns (image-only, tool-result shells):
				// key off the first turn that actually carries text, not
				// the first one claiming the role — an empty seed here
				// leaves no session at all.
				if text = flattenContent(m.Content); text != "" {
					break
				}
			}
			if text == "" && len(v.Prompt) > 0 {
				text = firstStringIn(v.Prompt)
			}
		}
	case EpResponses:
		var v struct {
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(body, &v) == nil {
			text = firstUserInResponsesInput(v.Input)
		}
	case EpMessages:
		var v struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal(body, &v) == nil {
			for _, m := range v.Messages {
				if m.Role != "user" {
					continue
				}
				if text = flattenContent(m.Content); text != "" {
					break
				}
			}
		}
	}
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", keyID, model, text)))
	return hex.EncodeToString(sum[:])[:16]
}

// flattenContent renders message content (string or content-part array) to plain text.
func flattenContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		// #63: Anthropic thinking blocks carry their text in `thinking`,
		// not `text` — upstream output_tokens counts them, so the estimate
		// fallback must see them too.
		Thinking string `json:"thinking"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		// strings.Builder, not `out +=`: a body with ~10^6 content parts
		// made the repeated concatenation quadratic memcpy on the
		// authenticated DeriveSession path (scan2 #46).
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" || p.Text != "" {
				b.WriteString(p.Text)
			} else if p.Thinking != "" {
				b.WriteString(p.Thinking)
			}
		}
		return b.String()
	}
	return ""
}

// firstStringIn extracts a session seed from a completions "prompt" field,
// which may be a plain string or an array of strings (an array of token
// arrays carries no text and yields "").
func firstStringIn(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		for _, e := range arr {
			if e != "" {
				return e
			}
		}
	}
	return ""
}

// moderationsInputChars returns the rune count of a moderations request's
// `input` field (#122) — the text the engine was given. OpenAI allows BOTH
// shapes: a plain string and an array of strings; the array's elements are
// SUMMED, not just the first (Decision 5: billing only the first element
// would silently under-bill a batch). A body without a parseable string or
// string-array input yields 0 (a hostile body meters nothing rather than
// guessing).
func moderationsInputChars(body []byte) int64 {
	var v struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &v) != nil {
		return 0
	}
	var s string
	if json.Unmarshal(v.Input, &s) == nil {
		return int64(utf8.RuneCountInString(s))
	}
	// Per-element decode: a []string decode would fail the WHOLE array if
	// any element is not a string (["text", 0] is valid JSON), and falling
	// to 0 there is a trivial billing-evasion path — one trailing non-string
	// element zeroes an entire batch (#122 ocr). Decode raw and sum only the
	// string elements; a non-string element contributes nothing.
	var arr []json.RawMessage
	if json.Unmarshal(v.Input, &arr) == nil {
		var n int64
		for _, e := range arr {
			var es string
			if json.Unmarshal(e, &es) == nil {
				n += int64(utf8.RuneCountInString(es))
			}
		}
		return n
	}
	return 0
}

func firstUserInResponsesInput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var items []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	for _, it := range items {
		if it.Role == "user" && (it.Type == "" || it.Type == "message") {
			// Skip empty user turns (e.g. image-only) so the session hash
			// keys off the first turn that actually carries text.
			if text := flattenContent(it.Content); text != "" {
				return text
			}
		}
	}
	return ""
}

// completionTextStats extracts visible completion text stats from a
// non-streaming response body, for the estimation fallback.
func completionTextStats(endpoint string, body []byte) (chars, words int64) {
	add := func(s string) {
		chars += int64(utf8.RuneCountInString(s))
		words += int64(len(strings.Fields(s)))
	}
	switch endpoint {
	case EpChat:
		var v struct {
			Choices []struct {
				Message struct {
					// RawMessage, not string: content may be a content-part
					// ARRAY (the multimodal shape), and a typed string
					// would fail the whole unmarshal → 0 stats → the
					// estimate bills a text-producing response at 0
					// completion. flattenContent takes both shapes.
					Content json.RawMessage `json:"content"`
					// #47: reasoning_content may equally arrive as an
					// array of parts from a compat upstream — a typed
					// string there fails the whole choices unmarshal
					// and zeroes the stats of a text-producing body.
					Reasoning json.RawMessage `json:"reasoning_content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &v) == nil {
			for _, c := range v.Choices {
				add(flattenContent(c.Message.Content))
				add(flattenContent(c.Message.Reasoning))
			}
		}
	case EpCompletions:
		var v struct {
			Choices []struct {
				Text string `json:"text"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &v) == nil {
			for _, c := range v.Choices {
				add(c.Text)
			}
		}
	case EpResponses:
		var v struct {
			// RawMessage (#47): output_text may be a plain string or an
			// array of strings; a typed []string fails the whole body
			// unmarshal on the string shape → 0 stats.
			OutputText json.RawMessage `json:"output_text"`
			// RawMessage too (#137): a typed array here made ANY off-shape
			// output item (content as a plain string, text as a number)
			// fail the WHOLE body unmarshal and discard a perfectly good
			// output_text — the two sources are decoded independently now,
			// so one malformed `output` can no longer take down the other.
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(body, &v) == nil {
			// The `output` fallback must run when output_text contributed
			// NOTHING — not when its raw JSON is empty bytes (ocr round:
			// `"output_text": null` unmarshals into "" with a nil error and
			// `[]` is 2 raw bytes, both of which used to skip the fallback
			// while adding no text → 0 stats → a text-producing response
			// estimated at Completion 0). A non-empty output_text still
			// suppresses the output scan (no double count).
			var got bool
			var s string
			if json.Unmarshal(v.OutputText, &s) == nil {
				add(s)
				got = s != ""
			} else {
				var arr []string
				if json.Unmarshal(v.OutputText, &arr) == nil {
					for _, s := range arr {
						add(s)
						if s != "" {
							got = true
						}
					}
				}
			}
			if !got {
				// Decode `output` per item (#137): a malformed item may
				// zero its own text but must not take its siblings down
				// with it. flattenContent takes content as a plain string
				// or a part array, so an off-shape part only loses itself.
				var items []json.RawMessage
				if json.Unmarshal(v.Output, &items) == nil {
					for _, raw := range items {
						var o struct {
							Content json.RawMessage `json:"content"`
						}
						if json.Unmarshal(raw, &o) == nil {
							add(flattenContent(o.Content))
						}
					}
				}
			}
		}
	case EpMessages:
		var v struct {
			// RawMessage (#63): Anthropic allows content as a plain string
			// (compat upstreams emit it), and a typed block array fails the
			// whole unmarshal on that shape → 0 stats → the estimate bills a
			// text-producing response at 0 completion — the #47 class.
			// flattenContent takes both shapes and counts thinking blocks.
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(body, &v) == nil {
			add(flattenContent(v.Content))
		}
	case EpTranscriptions, EpTranslations:
		// #120 Decision 3: an STT reply is {"text": "..."} — the produced
		// text is the measurable completion. The caller passes prompt 0 to
		// EstimateTokens (audio duration is not measured, never guessed).
		var v struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(body, &v) == nil {
			add(v.Text)
		}
	}
	return chars, words
}

// requestBodyChars counts the RUNES of a request body — the unit
// EstimateTokens' prompt parameter takes. Every text-measuring helper in
// this package counts runes (utf8.RuneCountInString: moderationsInputChars,
// completionTextStats, flattenContent), while the pre-#257 fallbacks passed
// int64(len(body)) — BYTES of the whole request JSON — so a UTF-8 multibyte
// payload (CJK) inflated its prompt estimate up to ~3×. Only the UNIT
// aligns: whole-body coarseness (the JSON envelope included) is the
// fallback's designed bluntness, unchanged — an ASCII body meters
// identically before and after (bytes == runes there).
func requestBodyChars(body []byte) int64 {
	return int64(utf8.RuneCountInString(string(body)))
}

// EstimateTokens is the fallback when upstream reports no usage: ~4 chars per
// token, plus a word-count floor for short completions.
func EstimateTokens(promptChars, completionTextChars, completionWords int64) pricing.Tokens {
	t := pricing.Tokens{Prompt: promptChars / 4}
	est := completionTextChars / 4
	if completionWords > est {
		est = completionWords
	}
	t.Completion = est
	return t
}
