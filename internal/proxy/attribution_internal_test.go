// Attribution rewrite internals (package proxy): the no-HTML-escape rule
// (#31 review 4), the nested dialect shapes (#5), the parse-skipping
// pre-filter (#6) and the already-correct-name fast path (#183).
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestRewriteKeepsHTMLEscapableBytesVerbatim(t *testing.T) {
	body := []byte(`{"id":"c1","model":"up","choices":[{"message":{"content":"<html> a & b &amp; <b>tags</b> </html>"}}],"usage":{"prompt_tokens":5}}`)
	out := rewriteRespModel(body, "member-x")
	if want := `<html> a & b &amp; <b>tags</b> </html>`; !bytes.Contains(out, []byte(want)) {
		t.Fatalf("content not verbatim: %s", out)
	}
	for _, esc := range []string{`\u003c`, `\u003e`, `\u0026`} {
		if bytes.Contains(out, []byte(esc)) {
			t.Fatalf("HTML escape %s present: %s", esc, out)
		}
	}
	if !bytes.Contains(out, []byte(`"model":"member-x"`)) {
		t.Fatalf("model not rewritten: %s", out)
	}
}

func TestRewriteSSEKeepsHTMLEscapableBytesVerbatim(t *testing.T) {
	line := []byte("data: {\"id\":\"c1\",\"model\":\"up\",\"choices\":[{\"delta\":{\"content\":\"x<y & z>\"}}]}\n")
	out := rewriteSSEModel(line, "member-x")
	if want := `x<y & z>`; !bytes.Contains(out, []byte(want)) {
		t.Fatalf("delta content not verbatim: %s", out)
	}
	if !bytes.HasPrefix(out, []byte("data: ")) || !bytes.HasSuffix(out, []byte("\n")) {
		t.Fatalf("SSE framing broken: %s", out)
	}
}

// decodeModelFields pulls the model fields a rewrite should have stamped,
// per dialect position (order-insensitive: the fold may reorder keys).
func decodeModelFields(t *testing.T, payload []byte) (top, msg, resp string) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("output not JSON: %s", payload)
	}
	str := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "\x00not-a-string"
		}
		return s
	}
	if raw, ok := m["model"]; ok {
		top = str(raw)
	}
	for key, dst := range map[string]*string{"message": &msg, "response": &resp} {
		var sub map[string]json.RawMessage
		if raw, ok := m[key]; ok && json.Unmarshal(raw, &sub) == nil && sub != nil {
			if mr, ok := sub["model"]; ok {
				*dst = str(mr)
			}
		}
	}
	return
}

func TestRewriteNestedDialectsBuffered(t *testing.T) {
	cases := []struct {
		name, in       string
		top, msg, resp string
	}{
		{"anthropic message body", `{"type":"message_start","message":{"model":"claude-x","role":"assistant"},"usage":{}}`,
			"", "member-x", ""},
		{"responses body", `{"type":"response.completed","response":{"model":"resp-x","status":"completed"}}`,
			"", "", "member-x"},
		{"top-level wins too", `{"model":"up","message":{"model":"claude-x"}}`,
			"member-x", "member-x", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := rewriteRespModel([]byte(tc.in), "member-x")
			top, msg, resp := decodeModelFields(t, out)
			if top != tc.top || msg != tc.msg || resp != tc.resp {
				t.Errorf("after rewrite top=%q msg=%q resp=%q, want %q/%q/%q (%s)",
					top, msg, resp, tc.top, tc.msg, tc.resp, out)
			}
		})
	}
}

func TestRewriteNestedDialectsSSE(t *testing.T) {
	out := rewriteSSEModel([]byte("data: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-x\"}}\n"), "member-x")
	if _, msg, _ := decodeModelFields(t, bytes.TrimSpace(out[len("data: "):])); msg != "member-x" {
		t.Errorf("message_start not rewritten: %s", out)
	}
	out = rewriteSSEModel([]byte("data: {\"type\":\"response.output_text.delta\",\"response\":{\"model\":\"resp-x\"}}\n"), "member-x")
	if _, _, resp := decodeModelFields(t, bytes.TrimSpace(out[len("data: "):])); resp != "member-x" {
		t.Errorf("responses event not rewritten: %s", out)
	}
}

// Non-object message/response values (null, string, number) and non-string
// nested models must fall through unchanged — no corruption, no panic.
func TestRewriteNestedNonObjectsFallThrough(t *testing.T) {
	// A top-level "model" keeps the payload past the pre-filter so the
	// nested handling itself is exercised.
	for _, tc := range []struct{ in, wantMsg string }{
		{`{"model":"up","message":null}`, "null"},
		{`{"model":"up","message":"plain string"}`, `"plain string"`},
		{`{"model":"up","message":5}`, "5"},
		{`{"model":"up","message":{"model":null}}`, `{"model":null}`},
		{`{"model":"up","message":{"model":7}}`, `{"model":7}`},
		{`{"model":"up","response":null}`, ""},
	} {
		out := rewriteRespModel([]byte(tc.in), "member-x")
		var m map[string]json.RawMessage
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("corrupted %s -> %s", tc.in, out)
		}
		var top string
		if err := json.Unmarshal(m["model"], &top); err != nil || top != "member-x" {
			t.Errorf("top model not rewritten in %s: %s", tc.in, out)
		}
		if tc.wantMsg != "" {
			if got := string(bytes.TrimSpace(m["message"])); got != tc.wantMsg {
				t.Errorf("message corrupted in %s: got %s, want %s", tc.in, got, tc.wantMsg)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// #183 — a chunk that already carries the right name must not be re-encoded.
// ---------------------------------------------------------------------------

// parseModelMap parses a payload the way the rewriter does, so a test can look
// at (and mutate) the raw values setModelFields is handed.
func parseModelMap(t *testing.T, in string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		t.Fatalf("input is not a JSON object: %s", in)
	}
	return m
}

// rawSnapshot is the raw JSON bytes a parsed map holds per key: two snapshots
// are equal only if nothing in the map was touched.
func rawSnapshot(t *testing.T, m map[string]json.RawMessage) map[string]string {
	t.Helper()
	s := make(map[string]string, len(m))
	for k, v := range m {
		s[k] = string(v)
	}
	return s
}

// The no-op decision is made by setModelFields itself: every model field
// already holds exactly the encoded name, so it must report "not changed" and
// leave every raw value untouched (the caller then forwards the original bytes).
// The located count it reports alongside is what the duplicate-key guard compares
// against, so it is pinned here per shape.
func TestSetModelFieldsNoOpReportsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		located  int
	}{
		{"top-level", `{"id":"c1","model":"member-x","choices":[{"delta":{"content":"hi"}}]}`, 1},
		{"anthropic message", `{"type":"message_start","message":{"model":"member-x","role":"assistant"}}`, 1},
		{"responses event", `{"type":"response.completed","response":{"model":"member-x","status":"completed"}}`, 1},
		{"top plus message", `{"model":"member-x","message":{"model":"member-x"}}`, 2},
		{"all three shapes", `{"model":"member-x","message":{"model":"member-x"},"response":{"model":"member-x"}}`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := parseModelMap(t, tc.in)
			before := rawSnapshot(t, m)
			if changed, located := setModelFields(m, "member-x"); changed || located != tc.located {
				t.Errorf("no-op rewrite for %s: changed=%v located=%d, want false/%d", tc.in, changed, located, tc.located)
			}
			if after := rawSnapshot(t, m); !reflect.DeepEqual(before, after) {
				t.Errorf("setModelFields touched the map for %s:\n before %v\n after  %v", tc.in, before, after)
			}
		})
	}
}

// A payload that already carries the name must be forwarded byte-for-byte: no
// re-encode, which means no key reordering and no whitespace churn. The inputs
// are deliberately NOT in the re-encoder's canonical form (unsorted keys,
// extra spacing), so a needless re-encode shows up in the bytes.
func TestRewriteNoOpIsByteIdentical(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"chat chunk", `{"id":"c1","model":"member-x","choices":[{"index":0,"delta":{"content":"hi"}}]}`},
		{"anthropic body", `{"type":"message_start","message":{"model":"member-x","role":"assistant"},"usage":{"input_tokens":3}}`},
		{"responses body", `{"type":"response.completed","response":{"model":"member-x","status":"completed"},"id":"resp_1"}`},
		{"all three shapes", `{"model":"member-x","message":{"model":"member-x"},"response":{"model":"member-x"}}`},
		{"spacing kept", `{"model" : "member-x", "id": 1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.body)
			if out := rewriteRespModel(in, "member-x"); !bytes.Equal(out, in) {
				t.Errorf("no-op buffered rewrite re-encoded:\n in  %s\n out %s", in, out)
			}
			line := append([]byte("data: "), append(bytes.Clone(in), '\n')...)
			if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, line) {
				t.Errorf("no-op SSE rewrite re-encoded:\n in  %s\n out %s", line, out)
			}
		})
	}
}

// The other side of the same coin: a chunk carrying a DIFFERENT name is still
// rewritten. Since #198 that rewrite is a byte splice, so the bytes that come
// back are the upstream's own with ONLY the model value replaced — its key order,
// its whitespace, its escaping of everything else. The `wantMap` column is what
// the map round-trip produced before #198 (keys sorted, compact) and still
// produces on the fallback; pinning both keeps the canonicalisation the fallback
// performs pinned too, and the gap between the two columns IS the behaviour
// change #198 names: the relay no longer canonicalises a rewritten payload.
func TestRewriteWrongNameOutputUnchanged(t *testing.T) {
	for _, tc := range []struct{ name, in, want, wantMap string }{
		{"chat chunk",
			`{"id":"c1","model":"upstream-qwen","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`,
			`{"id":"c1","model":"member-x","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}],"id":"c1","model":"member-x"}`},
		{"usage body",
			`{"id":"c1","model":"upstream-qwen","usage":{"prompt_tokens":5,"completion_tokens":2}}`,
			`{"id":"c1","model":"member-x","usage":{"prompt_tokens":5,"completion_tokens":2}}`,
			`{"id":"c1","model":"member-x","usage":{"prompt_tokens":5,"completion_tokens":2}}`},
		{"anthropic message",
			`{"type":"message_start","message":{"model":"claude-x","role":"assistant"},"usage":{"input_tokens":3}}`,
			`{"type":"message_start","message":{"model":"member-x","role":"assistant"},"usage":{"input_tokens":3}}`,
			`{"message":{"model":"member-x","role":"assistant"},"type":"message_start","usage":{"input_tokens":3}}`},
		{"responses event",
			`{"type":"response.completed","response":{"model":"resp-x","status":"completed"},"id":"resp_1"}`,
			`{"type":"response.completed","response":{"model":"member-x","status":"completed"},"id":"resp_1"}`,
			`{"id":"resp_1","response":{"model":"member-x","status":"completed"},"type":"response.completed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out := string(rewriteRespModel([]byte(tc.in), "member-x")); out != tc.want {
				t.Errorf("splice changed more than the model value:\n in   %s\n out  %s\n want %s", tc.in, out, tc.want)
			}
			if out := string(rewriteRespModelMap([]byte(tc.in), "member-x")); out != tc.wantMap {
				t.Errorf("map fallback changed its output:\n in   %s\n out  %s\n want %s", tc.in, out, tc.wantMap)
			}
		})
	}
	const line = `data: {"id":"c1","model":"upstream-qwen","choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n"
	const want = `data: {"id":"c1","model":"member-x","choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n"
	const wantMap = `data: {"choices":[{"index":0,"delta":{"content":"hi"}}],"id":"c1","model":"member-x"}` + "\n"
	if out := string(rewriteSSEModel([]byte(line), "member-x")); out != want {
		t.Errorf("SSE splice changed more than the model value:\n in   %s\n out  %s\n want %s", line, out, want)
	}
	if out := string(rewriteSSEModelMap([]byte(line), "member-x")); out != wantMap {
		t.Errorf("SSE map fallback changed its output:\n in   %s\n out  %s\n want %s", line, out, wantMap)
	}
}

// Mixed payloads: one position already correct, another not. The payload must
// still be rewritten everywhere it needs it (the skip is per field, never an
// early return for the whole chunk).
func TestRewriteMixedPositionsStillRewritten(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"top correct, nested stale", `{"model":"member-x","message":{"model":"claude-x","role":"assistant"}}`},
		{"nested correct, top stale", `{"model":"upstream-qwen","message":{"model":"member-x"}}`},
		{"top stale, response correct", `{"model":"upstream-qwen","response":{"model":"member-x"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := rewriteRespModel([]byte(tc.in), "member-x")
			top, msg, resp := decodeModelFields(t, out)
			for _, f := range []struct{ where, got string }{{"top", top}, {"message", msg}, {"response", resp}} {
				if f.got != "" && f.got != "member-x" {
					t.Errorf("%s not rewritten in %s: %q (%s)", f.where, tc.in, f.got, out)
				}
			}
			if top == "" && msg == "" && resp == "" {
				t.Errorf("nothing to rewrite in %s", tc.in)
			}
		})
	}
}

// A non-string model value is not the fast path's business: it must stay
// exactly as it arrived (and must not make the chunk look "changed").
func TestRewriteNonStringModelUntouched(t *testing.T) {
	for _, in := range []string{
		`{"model":5,"id":"c1"}`,
		`{"model":null,"id":"c1"}`,
		`{"model":true,"id":"c1"}`,
		`{"model":{"name":"member-x"},"id":"c1"}`,
		`{"message":{"model":null},"id":"c1"}`,
		`{"message":{"model":7},"id":"c1"}`,
		`{"response":{"model":[1]},"id":"c1"}`,
	} {
		m := parseModelMap(t, in)
		before := rawSnapshot(t, m)
		if changed, _ := setModelFields(m, "member-x"); changed {
			t.Errorf("non-string model reported changed for %s", in)
		}
		if after := rawSnapshot(t, m); !reflect.DeepEqual(before, after) {
			t.Errorf("non-string model touched for %s:\n before %v\n after  %v", in, before, after)
		}
		if out := rewriteRespModel([]byte(in), "member-x"); !bytes.Equal(out, []byte(in)) {
			t.Errorf("non-string model body changed: %s -> %s", in, out)
		}
	}
}

// The dangerous case (#183): the skip compares ENCODED bytes, so a stored
// value that merely DECODES to the name must still be rewritten — the bytes
// the old code emitted were the encoder's spelling, and an escaped solidus,
// escaped non-ASCII, escaped HTML character or escaped plain ASCII all decode
// to the name while spelling it with bytes the encoder would not produce. Since
// #198 the splice writes the encoder's spelling over the stored bytes in place,
// so the name is normalised while the rest of the payload keeps the bytes it
// arrived with; wantMap is the map fallback, which still sorts the keys.
func TestRewriteEncodedFormMismatchStillRewritten(t *testing.T) {
	for _, tc := range []struct{ label, name, in, want, wantMap string }{
		{"escaped solidus", "a/b", `{"model":"a\/b","id":"c1"}`, `{"model":"a/b","id":"c1"}`, `{"id":"c1","model":"a/b"}`},
		{"escaped non-ascii", "m\u00f6del", `{"model":"m\u00f6del","id":"c1"}`, `{"model":"mödel","id":"c1"}`, `{"id":"c1","model":"mödel"}`},
		{"escaped html chars", "<b>", `{"model":"\u003cb\u003e","id":"c1"}`, `{"model":"<b>","id":"c1"}`, `{"id":"c1","model":"<b>"}`},
		{"escaped plain ascii", "A", `{"model":"\u0041","id":"c1"}`, `{"model":"A","id":"c1"}`, `{"id":"c1","model":"A"}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if out := string(rewriteRespModel([]byte(tc.in), tc.name)); out != tc.want {
				t.Errorf("stored spelling was skipped:\n in   %s\n out  %s\n want %s", tc.in, out, tc.want)
			}
			if out := string(rewriteRespModelMap([]byte(tc.in), tc.name)); out != tc.wantMap {
				t.Errorf("map fallback skipped the stored spelling:\n in   %s\n out  %s\n want %s", tc.in, out, tc.wantMap)
			}
		})
	}
	// The mirror case pins the same rule from the other side: a name the
	// encoder escapes ITSELF (U+2028, a quote, a backslash) already arrives in
	// the escaped spelling the encoder would emit, so that chunk really is a
	// no-op and stays byte-identical.
	for _, tc := range []struct{ label, name, body string }{
		{"line separator", "x\u2028y", `{"id":"c1","model":"x\u2028y"}`},
		{"quote in name", `a"b`, `{"id":"c1","model":"a\"b"}`},
		{"backslash in name", `a\b`, `{"id":"c1","model":"a\\b"}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			in := []byte(tc.body)
			if out := rewriteRespModel(in, tc.name); !bytes.Equal(out, in) {
				t.Errorf("encoder-escaped name was re-encoded anyway: %s -> %s", in, out)
			}
		})
	}
}

// A duplicate "model" key inside the SAME object. encoding/json keeps the LAST
// duplicate key in a map, so {"model":"evil","model":"member-x"} parses to the
// right name and the #183 skip would fire on it — forwarding the upstream bytes
// with BOTH keys, where a first-wins reader would act on the upstream's earlier
// value. The guard refuses that skip: the payload spells "model" more often than
// the parse located a field, so the re-encode runs and collapses the duplicate
// to the value the decoder resolved. Last-wins still decides the rewrite path.
func TestRewriteDuplicateModelKeyIsCollapsed(t *testing.T) {
	// The mechanism the guard follows from: the map holds the last duplicate,
	// the skip decision is made on that value, and the located count sees one
	// field where the payload spells two.
	const dup = `{"model":"evil","model":"member-x"}`
	m := parseModelMap(t, dup)
	if got := string(m["model"]); got != `"member-x"` {
		t.Errorf("duplicate key did not resolve last-wins in the map: got %s", got)
	}
	if changed, located := setModelFields(m, "member-x"); changed || located != 1 {
		t.Errorf("duplicate key whose last value is correct: changed=%v located=%d, want false/1", changed, located)
	}
	if !hasUnlocatedModelKey([]byte(dup), 1) {
		t.Error("duplicate model key was not detected; both keys would reach the client")
	}

	// Correct name last: nothing needs rewriting, but the guard refuses the skip
	// and the re-encode collapses the duplicate.
	for _, tc := range []struct{ label, in, want string }{
		{"correct last", dup, `{"model":"member-x"}`},
		{"correct last, extra keys", `{"model":"evil","model":"member-x","z": 1}`, `{"model":"member-x","z":1}`},
		{"nested duplicate", `{"message":{"model":"evil","model":"member-x"},"id":"c1"}`,
			`{"id":"c1","message":{"model":"member-x"}}`},
		{"responses duplicate", `{"response":{"model":"evil","model":"member-x"}}`,
			`{"response":{"model":"member-x"}}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if out := string(rewriteRespModel([]byte(tc.in), "member-x")); out != tc.want {
				t.Errorf("duplicate model key not collapsed:\n in   %s\n out  %s\n want %s", tc.in, out, tc.want)
			}
		})
	}

	// Same through SSE: the line is re-encoded, not forwarded verbatim.
	line := []byte("data: " + dup + "\n")
	want := []byte("data: {\"model\":\"member-x\"}\n")
	if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, want) {
		t.Errorf("duplicate model key in SSE not collapsed:\n in   %s\n out  %s\n want %s", line, out, want)
	}

	// Wrong name last: the map value does not match, the payload is rewritten,
	// and the re-encode collapses the duplicate — last-wins decides the
	// comparison in both orders, it is not a way to smuggle a second name past
	// a rewrite. The nested cases are the sweep follow-up: there the duplicate's
	// resolved value is already correct, so setModelFields skips the field and
	// the rewrite is forced by some OTHER field.
	for _, tc := range []struct{ label, in, want string }{
		{"wrong last", `{"model":"member-x","model":"evil"}`, `{"model":"member-x"}`},
		{"wrong last, extra keys", `{"model":"member-x","model":"evil","z":1}`, `{"model":"member-x","z":1}`},
		{"nested duplicate, top forces the rewrite", `{"model":"evil","message":{"model":"evil","model":"member-x"}}`,
			`{"message":{"model":"member-x"},"model":"member-x"}`},
		{"nested duplicate, other nested forces the rewrite",
			`{"message":{"model":"stale"},"response":{"model":"evil","model":"member-x"}}`,
			`{"message":{"model":"member-x"},"response":{"model":"member-x"}}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if out := string(rewriteRespModel([]byte(tc.in), "member-x")); out != tc.want {
				t.Errorf("duplicate model key rewrite:\n in   %s\n out  %s\n want %s", tc.in, out, tc.want)
			}
		})
	}
}

// nestedModelKeyCount counts how often the "model" key marker appears inside the
// raw bytes of one nested object field of a rewritten payload. A collapsed object
// spells it once; a forwarded upstream object with a duplicate spells it twice.
func nestedModelKeyCount(t *testing.T, payload []byte, field string) int {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("output is not JSON: %s", payload)
	}
	raw, ok := m[field]
	if !ok {
		t.Fatalf("output has no %q field: %s", field, payload)
	}
	return bytes.Count(raw, modelKeyMarker)
}

// The rewrite branch must collapse a nested duplicate too (sweep follow-up to
// #183). The guard that refuses the no-op skip was consulted only when nothing
// else needed rewriting, so a payload where SOME OTHER field forces the
// re-encode while message.model (or response.model) holds a duplicate whose
// resolved value already equals the member name reached the client with BOTH
// nested keys: setModelFields skips a field that already spells the name, which
// leaves the raw upstream bytes in the map, and the top-level re-encode embeds
// them verbatim. A first-wins reader of message.model then acts on the upstream's
// earlier value — exactly the failure the guard exists to prevent, and the shape
// Anthropic message_start chunks are, where clients do read message.model.
func TestRewriteNestedDuplicateOnRewriteBranchIsCollapsed(t *testing.T) {
	for _, tc := range []struct {
		label, in, want string
		field           string
	}{
		{"top-level forces the rewrite", `{"model":"evil","message":{"model":"evil","model":"member-x"}}`,
			`{"message":{"model":"member-x"},"model":"member-x"}`, "message"},
		{"other nested field forces the rewrite",
			`{"message":{"model":"stale"},"response":{"model":"evil","model":"member-x"}}`,
			`{"message":{"model":"member-x"},"response":{"model":"member-x"}}`, "response"},
		{"responses event", `{"model":"upstream-qwen","response":{"model":"evil","model":"member-x"}}`,
			`{"model":"member-x","response":{"model":"member-x"}}`, "response"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			out := rewriteRespModel([]byte(tc.in), "member-x")
			if string(out) != tc.want {
				t.Errorf("nested duplicate survived the rewrite branch:\n in   %s\n out  %s\n want %s",
					tc.in, out, tc.want)
			}
			if n := nestedModelKeyCount(t, out, tc.field); n != 1 {
				t.Errorf("%s carries %d model keys, want 1 (a first-wins reader takes the upstream's): %s",
					tc.field, n, out)
			}
			top, msg, resp := decodeModelFields(t, out)
			for _, f := range []struct{ where, got string }{{"top", top}, {"message", msg}, {"response", resp}} {
				if f.got != "" && f.got != "member-x" {
					t.Errorf("attribution wrong at %s: %q (%s)", f.where, f.got, out)
				}
			}
		})
	}
}

// The same payload through the SSE call site, pinned separately on purpose: the
// two call sites are separate code and a fix applied to only one of them must not
// pass. Anthropic message_start chunks arrive as SSE data lines, so this is the
// path the finding actually matters on.
func TestRewriteSSENestedDuplicateOnRewriteBranchIsCollapsed(t *testing.T) {
	for _, tc := range []struct {
		label, in, want string
		field           string
	}{
		{"top-level forces the rewrite", `{"model":"evil","message":{"model":"evil","model":"member-x"}}`,
			`data: {"message":{"model":"member-x"},"model":"member-x"}` + "\n", "message"},
		{"other nested field forces the rewrite",
			`{"message":{"model":"stale"},"response":{"model":"evil","model":"member-x"}}`,
			`data: {"message":{"model":"member-x"},"response":{"model":"member-x"}}` + "\n", "response"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			line := []byte("data: " + tc.in + "\n")
			out := rewriteSSEModel(line, "member-x")
			if string(out) != tc.want {
				t.Errorf("nested duplicate survived the SSE rewrite branch:\n in   %s\n out  %s\n want %s",
					line, out, tc.want)
			}
			payload := bytes.TrimSpace(out[len("data: "):])
			if n := nestedModelKeyCount(t, payload, tc.field); n != 1 {
				t.Errorf("SSE %s carries %d model keys, want 1: %s", tc.field, n, out)
			}
		})
	}
}

// A JSON string whose ENTIRE value is the word model encodes as exactly the
// "model" marker, so content can trip the duplicate-key guard — the claim that it
// cannot is false. The consequence must stay a pure cost: the slower path has to
// produce the same correct attribution and keep the content. Pinned rather than
// asserted in prose, and NOT pinned as "the fast path is taken".
func TestGuardFalsePositiveOnModelValuedContentCostsOnlyTheSlowPath(t *testing.T) {
	const in = `{"choices":[{"delta":{"content":"model"}}]}`
	// The marker really is over-counted here: one spelling, zero located fields.
	if !hasUnlocatedModelKey([]byte(in), 0) {
		t.Error("a content value spelling the marker no longer trips the guard; " +
			"if the guard got smarter, update this pin and the doc comment")
	}
	out := rewriteRespModel([]byte(in), "member-x")
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("output is not JSON: %s", out)
	}
	if _, ok := m["model"]; ok {
		t.Errorf("rewrite invented a top-level model field: %s -> %s", in, out)
	}
	if !bytes.Contains(out, []byte(`"content":"model"`)) {
		t.Errorf("content was not preserved verbatim: %s -> %s", in, out)
	}

	// Same shape with a real model field already correct: attribution must still
	// name the member, whether or not the guard let the fast path through.
	const withModel = `{"model":"member-x","choices":[{"delta":{"content":"model"}}]}`
	if top, _, _ := decodeModelFields(t, rewriteRespModel([]byte(withModel), "member-x")); top != "member-x" {
		t.Errorf("false positive changed the attribution: %s", withModel)
	}
	line := []byte("data: " + withModel + "\n")
	sse := rewriteSSEModel(line, "member-x")
	if top, _, _ := decodeModelFields(t, bytes.TrimSpace(sse[len("data: "):])); top != "member-x" {
		t.Errorf("SSE false positive changed the attribution: %s -> %s", line, sse)
	}
}

// The guard must not cost the fast path to the shapes it exists for. A
// legitimate Anthropic or Responses chunk carries TWO model fields by design
// (top-level plus message.model / response.model), and a chunk can carry all
// three positions at once, so the guard compares against the located count and
// not a fixed threshold: "> 1" would re-encode every one of these payloads.
func TestGuardKeepsLegitimateModelShapesOnFastPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		located int
	}{
		{"chat chunk, one field", `{"model":"member-x","choices":[{"delta":{"content":"hi"}}]}`, 1},
		{"anthropic, two fields", `{"model":"member-x","message":{"model":"member-x","role":"assistant"}}`, 2},
		{"responses, two fields", `{"model":"member-x","response":{"model":"member-x","status":"completed"}}`, 2},
		{"message only", `{"type":"message_start","message":{"model":"member-x"}}`, 1},
		{"all three fields", `{"model":"member-x","message":{"model":"member-x"},"response":{"model":"member-x"}}`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := parseModelMap(t, tc.body)
			if changed, located := setModelFields(m, "member-x"); changed || located != tc.located {
				t.Errorf("setModelFields: changed=%v located=%d, want false/%d for %s",
					changed, located, tc.located, tc.body)
			}
			if hasUnlocatedModelKey([]byte(tc.body), tc.located) {
				t.Errorf("guard refused the fast path for a legitimate shape: %s", tc.body)
			}
			in := []byte(tc.body)
			if out := rewriteRespModel(in, "member-x"); !bytes.Equal(out, in) {
				t.Errorf("legitimate shape was re-encoded:\n in  %s\n out %s", in, out)
			}
			line := append([]byte("data: "), append(bytes.Clone(in), '\n')...)
			if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, line) {
				t.Errorf("legitimate SSE shape was re-encoded:\n in  %s\n out %s", line, out)
			}
		})
	}
}

// The other side of the guard: it also fires on payloads that carry a "model"
// key somewhere the relay does not stamp, and that must stay a pure cost — the
// slower path has to produce the same correct attribution and keep every other
// byte. A false positive may never change which member is named.
func TestGuardFalsePositiveCostsOnlyTheSlowPath(t *testing.T) {
	// A "model" key inside a choices entry: located=1, the payload spells the
	// marker twice.
	const extra = `{"id":"c1","model":"member-x","choices":[{"index":0,"model":"sub","delta":{"content":"hi"}}]}`
	if !hasUnlocatedModelKey([]byte(extra), 1) {
		t.Error("an unlocated model key did not trip the guard (expected a harmless false positive)")
	}
	out := rewriteRespModel([]byte(extra), "member-x")
	if top, _, _ := decodeModelFields(t, out); top != "member-x" {
		t.Errorf("false positive changed the attribution: %s -> %s", extra, out)
	}
	if !bytes.Contains(out, []byte(`"model":"sub"`)) {
		t.Errorf("false positive dropped the unlocated field: %s", out)
	}

	// Content cannot trip it at all: a quote inside a JSON string is always
	// escaped, so a completion that spells {"model":"x"} arrives as \"model\"
	// and the marker never matches. Pinned because it is what keeps a model
	// emitting JSON on the fast path.
	const quoted = `{"id":"c1","model":"member-x","choices":[{"index":0,"delta":{"content":"try {\"model\":\"x\"}"}}]}`
	if hasUnlocatedModelKey([]byte(quoted), 1) {
		t.Error("escaped quotes inside content tripped the guard")
	}
	if out := rewriteRespModel([]byte(quoted), "member-x"); !bytes.Equal(out, []byte(quoted)) {
		t.Errorf("content quoting the marker lost the fast path:\n in  %s\n out %s", quoted, out)
	}

	// A payload with no model field is not attribution business: the guard may
	// re-encode it, but the rewrite must never invent a field.
	const none = `{"choices":[{"delta":{"content":"hi"},"model":"sub"}]}`
	if out := rewriteRespModel([]byte(none), "member-x"); bytes.Contains(out, []byte(`"model":"member-x"`)) {
		t.Errorf("guard invented a model field: %s -> %s", none, out)
	}
}

// The pre-filter must skip the parse entirely for payloads that cannot
// carry a model field: byte-identical output AND zero parse work.
func TestRewritePrefilterSkipsParse(t *testing.T) {
	before := attributionParses.Load()
	line := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"total_tokens\":9}}\n")
	if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, line) {
		t.Errorf("usage-only line changed: %s", out)
	}
	body := []byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	if out := rewriteRespModel(body, "member-x"); !bytes.Equal(out, body) {
		t.Errorf("usage-only body changed: %s", out)
	}
	if done := rewriteSSEModel([]byte("data: [DONE]\n"), "member-x"); string(done) != "data: [DONE]\n" {
		t.Errorf("[DONE] changed: %s", done)
	}
	if n := attributionParses.Load() - before; n != 0 {
		t.Errorf("prefilter let %d payloads through to the parser", n)
	}
}

// ---------------------------------------------------------------------------
// #183 benchmarks — the per-chunk cost of the attribution rewrite. benchChunk
// is a typical streaming chat chunk (one token of content plus the framing a
// real engine sends); benchBody is the buffered equivalent. The model value is
// substituted so the same shape can be measured as a no-op (the chunk already
// carries the member's relay name) and as a real rewrite.
// ---------------------------------------------------------------------------

const benchChunk = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"%s","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`

const benchBody = `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"%s","choices":[{"index":0,"message":{"role":"assistant","content":"hello there"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`

// benchFinalChunk is the last chunk of an OpenAI stream: the delta is an empty
// object and only finish_reason is left. benchChunk's delta carries content, so
// none of the shapes above measured it — and an empty object is a shape the
// scanner had to learn to accept, or every stream's final chunk paid for a full
// re-encode instead of a splice.
const benchFinalChunk = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"%s","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

const (
	benchRelayName    = "member-x"      // what the relay stamps
	benchUpstreamName = "upstream-qwen" // what the engine echoes
)

func benchSSELine(model string) []byte {
	return []byte("data: " + fmt.Sprintf(benchChunk, model) + "\n")
}

func BenchmarkRewriteSSEModelNoOp(b *testing.B) {
	line := benchSSELine(benchRelayName)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModel(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRewriteSSEModelRewrite(b *testing.B) {
	line := benchSSELine(benchUpstreamName)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModel(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

// BenchmarkRewriteSSEModel*FinalChunk measures the chunk every stream ends with
// (benchFinalChunk): the rewrite case is a stale upstream name on the last chunk,
// the no-op case a stream whose engine already echoes the relay name.
func BenchmarkRewriteSSEModelRewriteFinalChunk(b *testing.B) {
	line := []byte("data: " + fmt.Sprintf(benchFinalChunk, benchUpstreamName) + "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModel(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRewriteSSEModelNoOpFinalChunk(b *testing.B) {
	line := []byte("data: " + fmt.Sprintf(benchFinalChunk, benchRelayName) + "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModel(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRewriteRespModelNoOp(b *testing.B) {
	body := []byte(fmt.Sprintf(benchBody, benchRelayName))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteRespModel(body, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRewriteRespModelRewrite(b *testing.B) {
	body := []byte(fmt.Sprintf(benchBody, benchUpstreamName))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteRespModel(body, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

// BenchmarkSetModelFields* isolates the rewrite decision from the parse (the
// map is built outside the loop): the no-op case is what #183 makes free, and
// the parse itself is what the deferred byte-splice item would remove.
func BenchmarkSetModelFieldsNoOp(b *testing.B) {
	m := parseModelMapForBench(b, fmt.Sprintf(benchChunk, benchRelayName))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if changed, _ := setModelFields(m, benchRelayName); changed {
			b.Fatal("expected no change")
		}
	}
}

func BenchmarkSetModelFieldsRewrite(b *testing.B) {
	m := parseModelMapForBench(b, fmt.Sprintf(benchChunk, benchUpstreamName))
	stale := json.RawMessage(`"` + benchUpstreamName + `"`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m["model"] = stale // the rewrite is in place after the first pass
		if changed, _ := setModelFields(m, benchRelayName); !changed {
			b.Fatal("expected a change")
		}
	}
}

func parseModelMapForBench(b *testing.B, in string) map[string]json.RawMessage {
	b.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		b.Fatal(err)
	}
	return m
}
