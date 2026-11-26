// Attribution rewrite internals (package proxy): the no-HTML-escape rule
// (#31 review 4), the nested dialect shapes (#5) and the parse-skipping
// pre-filter (#6).
package proxy

import (
	"bytes"
	"encoding/json"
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
