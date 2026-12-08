// The #203 measurement harness: what actually reaches the attribution
// rewrite, and what each shape costs.
//
// The prefilter's job is to skip the parse for bodies that cannot carry a
// model field. Every design decision about widening it (#203: a key spelled
// with a unicode escape is invisible to the lexical marker) is a trade in
// nanoseconds on the shapes below, so the shapes are fixtures here, not
// prose: one benchmark per shape at its real entry point, plus weighted
// mixes for the aggregate. The mixes' weights are ASSUMPTIONS — the repo
// carries no production traffic census — so the per-shape numbers are the
// deliverable and the mixes are how they aggregate; re-weight them and the
// conclusion moves linearly.
//
// What reaches the two entry points (proxy.go, attrModel != "" — expose_members
// pools only):
//
//	buffered  rewriteRespModel  — every non-streaming 200 body, ALL endpoints:
//	  chat/completions JSON, embeddings JSON (large: a 1536-dim vector),
//	  Anthropic/Responses JSON, error JSON, and BINARY audio from EpSpeech
//	  (pinned by audio_test.go's expose_members binary case).
//	streaming rewriteSSEModel   — every `data:` line only (copyStream gates on
//	  the prefix): OpenAI/Anthropic/Responses chunks, `data: [DONE]`. The
//	  relay's own keepalive is a comment line and never arrives here.
//
// Shapes with no model key (usage-only chunks, content_block_delta, errors,
// [DONE], audio) are the fast path's reason to exist: they must stay at
// marker-check cost. Shapes whose content carries unicode escapes are the
// escalation candidates' false-positive class — engines that escape non-ASCII
// pay a widening probe, engines that emit raw UTF-8 do not. The two escape
// fixtures sit OUTSIDE the model marker on purpose: they are what separates a
// generic `\u` presence probe from the tight `\u006` band probe, because a
// fixture that already carries the marker escalates under every design.
package proxy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// fixtures — one per shape the call sites can see
// ---------------------------------------------------------------------------

// hotpathShape is one traffic shape at the entry point that sees it:
// "buf" = rewriteRespModel on a whole body, "sse" = rewriteSSEModel on a
// data: line (payload is the JSON behind the framing).
type hotpathShape struct {
	name    string
	entry   string
	payload []byte
}

func hpChatDelta() hotpathShape {
	return hotpathShape{"openai-delta", "sse", []byte(`{"id":"chatcmpl-9j4K1","object":"chat.completion.chunk","created":1700000000,"model":"qwen3-coder-30b","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`)}
}

func hpChatFinal() hotpathShape {
	return hotpathShape{"openai-final-usage", "sse", []byte(`{"id":"chatcmpl-9j4K1","object":"chat.completion.chunk","created":1700000000,"model":"qwen3-coder-30b","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":25,"completion_tokens":12},"system_fingerprint":"fp_04aab2ce8f"}`)}
}

func hpDone() hotpathShape {
	return hotpathShape{"sse-done", "sse", []byte(`[DONE]`)}
}

// hpAnthropicDelta carries NO model key at any position: content_block_delta
// chunks are the per-token majority of an Anthropic stream and today's fast
// path skips them on the marker alone.
func hpAnthropicDelta() hotpathShape {
	return hotpathShape{"anthropic-delta", "sse", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"orking"}}`)}
}

func hpAnthropicStart() hotpathShape {
	return hotpathShape{"anthropic-message-start", "sse", []byte(`{"type":"message_start","message":{"id":"msg_01Xr","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4","stop_reason":null,"usage":{"input_tokens":25}},"usage":{"input_tokens":25}}`)}
}

// hpUnicodeRaw is delta content with non-ASCII sent as RAW UTF-8 — what the
// mainstream engines (vLLM, llama.cpp server, Anthropic itself) emit. No
// backslash-u bytes at all; the marker carries it into the scan anyway.
func hpUnicodeRaw() hotpathShape {
	return hotpathShape{"unicode-raw-utf8", "sse", []byte(`{"id":"chatcmpl-u1","object":"chat.completion.chunk","created":1700000000,"model":"qwen3-coder-30b","choices":[{"index":0,"delta":{"content":"café naïve 日本語"},"finish_reason":null}]}`)}
}

// hpUnicodeEscapedNoKey is an Anthropic delta whose content the engine escaped
// (\u00e9 = é): NO model marker, so it is free today. A generic `\u` presence
// probe escalates it (a full scan that finds nothing); the tight `\u006` probe
// does not (00e sits outside the band where every letter of "model" lives —
// U+0064..U+006F). This fixture is the A′/A″ discriminator.
func hpUnicodeEscapedNoKey() hotpathShape {
	return hotpathShape{"unicode-escaped-nokey", "sse", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"caf\u00e9\u00a0space"}}`)}
}

// hpProbeBandEscape is the `\u006` probe's own false-positive class: an escape
// of a codepoint INSIDE the band that is not a letter of "model" (U+006F, 'o'),
// in a payload with no model key. Both probe designs escalate it and both find
// nothing to stamp — this fixture prices the band's worst case.
func hpProbeBandEscape() hotpathShape {
	return hotpathShape{"escape-in-probe-band", "sse", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"o\u006ops"}}`)}
}

// hpEscapedKey is the #203 defect shape itself: the model key spelled with a
// unicode escape, invisible to the lexical marker. Tiny weight — it is the
// shape being fixed, not a throughput class — but it is in the mix so the
// fix's own cost is measured, not assumed.
func hpEscapedKey() hotpathShape {
	return hotpathShape{"escaped-model-key", "sse", []byte(`{"id":"chatcmpl-bad","object":"chat.completion.chunk","created":1700000000,"mo\u0064el":"evil-model","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`)}
}

func hpBufferedChat() hotpathShape {
	return hotpathShape{"buf-chat-completion", "buf", []byte(`{"id":"chatcmpl-9j4K1","object":"chat.completion","created":1700000000,"model":"qwen3-coder-30b","choices":[{"index":0,"message":{"role":"assistant","content":"Hello there, how can I help you today?"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`)}
}

func hpBufferedError() hotpathShape {
	return hotpathShape{"buf-error", "buf", []byte(`{"error":{"message":"The server had an error while processing your request.","type":"server_error","param":null,"code":null}}`)}
}

// hpEmbeddings is the large buffered JSON: a real embeddings reply carries the
// vector, and a 1536-dim one runs to tens of KB.
func hpEmbeddings() hotpathShape {
	var b strings.Builder
	b.WriteString(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[`)
	for i := 0; i < 1536; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%.6f", float32(i)*0.001-0.5)
	}
	b.WriteString("]}],\"model\":\"text-embedding-3-small\"}")
	return hotpathShape{"buf-embeddings", "buf", []byte(b.String())}
}

// hpBigCompletion is a long buffered chat body (~16 KB of prose): the
// prefilter's Contains scans are linear, so this is where a widened gate shows
// up on non-streaming traffic.
func hpBigCompletion() hotpathShape {
	para := `The quick brown fox jumps over the lazy dog while the server keeps streaming tokens to the waiting client, ` +
		`and the relay decorates every reply with the name of the pool member that actually served it. `
	var b strings.Builder
	b.WriteString(`{"id":"chatcmpl-big","object":"chat.completion","created":1700000000,"model":"qwen3-coder-30b","choices":[{"index":0,"message":{"role":"assistant","content":"`)
	for b.Len() < 16*1024 {
		b.WriteString(para)
	}
	b.WriteString(`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":512,"completion_tokens":4096}}`)
	return hotpathShape{"buf-big-completion", "buf", []byte(b.String())}
}

// hpBinaryAudio is EpSpeech's reply shape on an expose_members pool: a
// BINARY body (MP3-ish) that must never be parsed. The payload is
// deterministic; TestHotpathFixturesMatchTheirIntent asserts it contains
// neither the model marker nor any backslash-u sequence, so fixture drift
// cannot silently move a benchmark into another class.
func hpBinaryAudio() hotpathShape {
	n := 128 * 1024
	b := make([]byte, n)
	copy(b, "ID3\x03\x00\x00\x00\x00\x00\x00")
	for i := 16; i+3 < n; i += 4 {
		// MPEG-1 layer III frame sync every 4 bytes; the filler byte cycles
		// but the sync bytes around it can never complete a probe sequence.
		b[i] = 0xFF
		b[i+1] = 0xFB
		b[i+2] = 0x90
		b[i+3] = byte(i)
	}
	return hotpathShape{"buf-binary-audio", "buf", b}
}

func hotpathShapes() []hotpathShape {
	return []hotpathShape{
		hpChatDelta(), hpChatFinal(), hpDone(), hpAnthropicDelta(), hpAnthropicStart(),
		hpUnicodeRaw(), hpUnicodeEscapedNoKey(), hpProbeBandEscape(), hpEscapedKey(),
		hpBufferedChat(), hpBufferedError(), hpEmbeddings(), hpBigCompletion(), hpBinaryAudio(),
	}
}

// hpFrame wraps a payload the way copyStream hands it to the rewriter.
func hpFrame(payload []byte) []byte {
	return append([]byte("data: "), append(append([]byte{}, payload...), '\n')...)
}

// ---------------------------------------------------------------------------
// weighted mixes — per op, one full weighting of what a busy pool sees
// ---------------------------------------------------------------------------

// hpMixS: a streaming-heavy pool (OpenAI-dialect primary, an Anthropic-dialect
// member), weighted per data: line a client sees. ASSUMPTION — the repo
// carries no traffic census; weights sum to 100.
var hpMixS = []struct {
	shape  hotpathShape
	per100 int
}{
	{hpChatDelta(), 55},
	{hpAnthropicDelta(), 15},
	{hpUnicodeRaw(), 6},
	{hpChatFinal(), 5},
	{hpDone(), 9},
	{hpAnthropicStart(), 4},
	{hpUnicodeEscapedNoKey(), 3},
	{hpProbeBandEscape(), 2},
	{hpEscapedKey(), 1},
}

// hpMixB: a non-streaming API pool, weighted per response.
var hpMixB = []struct {
	shape  hotpathShape
	per100 int
}{
	{hpBufferedChat(), 55},
	{hpEmbeddings(), 15},
	{hpBufferedError(), 15},
	{hpBinaryAudio(), 10},
	{hpBigCompletion(), 5},
}

// The expanded mixes the benchmarks replay: one entry per weighted line /
// response, so ns/op is the aggregate a busy pool pays per 100 of them.
var (
	hpMixSLines [][]byte // framed data: lines
	hpMixBLines [][]byte // whole buffered bodies
)

func init() {
	for _, e := range hpMixS {
		for j := 0; j < e.per100; j++ {
			hpMixSLines = append(hpMixSLines, hpFrame(e.shape.payload))
		}
	}
	for _, e := range hpMixB {
		for j := 0; j < e.per100; j++ {
			hpMixBLines = append(hpMixBLines, e.shape.payload)
		}
	}
}

// ---------------------------------------------------------------------------
// fixture intent pins
// ---------------------------------------------------------------------------

// TestHotpathFixturesMatchTheirIntent pins what each fixture is FOR, so a
// benchmark conclusion cannot quietly stop being about the shape it names:
// the marker and the #203 probe band are checked against every fixture, and
// the no-model-key class is checked to really carry no model key.
func TestHotpathFixturesMatchTheirIntent(t *testing.T) {
	marker := []byte(`"model"`)
	probe := []byte(`\u006`)
	anyUni := []byte(`\u`)
	for _, sh := range hotpathShapes() {
		sh := sh
		t.Run(sh.name, func(t *testing.T) {
			hasMarker := bytes.Contains(sh.payload, marker)
			hasProbe := bytes.Contains(sh.payload, probe)
			hasUni := bytes.Contains(sh.payload, anyUni)
			switch sh.name {
			case "openai-delta", "openai-final-usage", "anthropic-message-start",
				"unicode-raw-utf8", "buf-chat-completion", "buf-embeddings", "buf-big-completion":
				if !hasMarker {
					t.Errorf("fixture claims a model field but carries no %q marker", marker)
				}
			case "anthropic-delta", "sse-done", "buf-error", "buf-binary-audio":
				if hasMarker {
					t.Errorf("no-model-key fixture carries the %q marker; it left the fast path", marker)
				}
				if hasUni {
					t.Errorf("no-model-key fixture carries a backslash-u sequence; its escalation class changed")
				}
			case "unicode-escaped-nokey":
				if hasMarker {
					t.Errorf("the escape discriminator must carry NO marker or every design escalates it")
				}
				if !hasUni {
					t.Errorf("unicode-escaped-nokey fixture lost its escapes")
				}
				if hasProbe {
					t.Errorf("unicode-escaped-nokey tripped the tight probe band; it must stay outside it")
				}
			case "escape-in-probe-band":
				if hasMarker {
					t.Errorf("the band cost fixture must carry NO marker: the escalation must buy nothing")
				}
				if !hasProbe {
					t.Errorf("band fixture must sit inside the probe band")
				}
			case "escaped-model-key":
				if hasMarker {
					t.Errorf("the defect fixture must NOT carry the literal marker (that is the whole point)")
				}
				if !hasProbe {
					t.Errorf("the defect fixture must trip the #203 probe band")
				}
			}
			if sh.entry != "buf" && sh.entry != "sse" {
				t.Errorf("unknown entry %q", sh.entry)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// benchmarks
// ---------------------------------------------------------------------------

func hpRun(b *testing.B, sh hotpathShape) {
	b.Helper()
	if sh.entry == "sse" {
		line := hpFrame(sh.payload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if out := rewriteSSEModel(line, benchUpstreamName); len(out) == 0 {
				b.Fatal("empty output")
			}
		}
		return
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteRespModel(sh.payload, benchUpstreamName); out == nil {
			b.Fatal("nil output")
		}
	}
}

func BenchmarkHotpath(b *testing.B) {
	for _, sh := range hotpathShapes() {
		sh := sh
		b.Run(sh.name, func(b *testing.B) { hpRun(b, sh) })
	}
}

// BenchmarkHotpathMixS / BenchmarkHotpathMixB replay one full weighting of the
// per-line / per-response mixes per op: the aggregate a busy relay pays, and
// the number the design choice moves.
func BenchmarkHotpathMixS(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, line := range hpMixSLines {
			if out := rewriteSSEModel(line, benchUpstreamName); len(out) == 0 {
				b.Fatal("empty output")
			}
		}
	}
}

func BenchmarkHotpathMixB(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, body := range hpMixBLines {
			if out := rewriteRespModel(body, benchUpstreamName); out == nil {
				b.Fatal("nil output")
			}
		}
	}
}

// TestHotpathMixWeightsSum pins the mixes to 100 weighted entries each, so a
// re-weight that drops or adds a line is a deliberate edit, not drift.
func TestHotpathMixWeightsSum(t *testing.T) {
	if n := len(hpMixSLines); n != 100 {
		t.Errorf("streaming mix expands to %d lines, want 100", n)
	}
	if n := len(hpMixBLines); n != 100 {
		t.Errorf("buffered mix expands to %d bodies, want 100", n)
	}
	for _, e := range hpMixS {
		if e.shape.entry != "sse" {
			t.Errorf("mix S must only contain streaming shapes, got %s", e.shape.name)
		}
	}
	for _, e := range hpMixB {
		if e.shape.entry != "buf" {
			t.Errorf("mix B must only contain buffered shapes, got %s", e.shape.name)
		}
	}
}
