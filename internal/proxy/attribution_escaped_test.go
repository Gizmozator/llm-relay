// #203 — a model key spelled with a unicode escape is invisible to the lexical
// prefilter, so the body was forwarded untouched: the hostile or malformed
// upstream's name reached the client, and a both-sides-escaped duplicate
// reached it with BOTH keys. The scanner already decodes keys as text (keyIs),
// so the fix is the prefilter's admission, not the scan: these tests pin the
// escaped-key shapes end to end at both call sites, pin how narrow the
// admission is (bodies outside the escape band stay untouched AND unlooked-at),
// and pin the decode claim keyIs makes directly.
package proxy

import (
	"bytes"
	"testing"
)

// The defect itself, per escape position: every letter of "model" is U+0064..
// U+006F, so an escaped spelling always carries a \u006x escape, and the splice
// stamps the VALUE while keeping the upstream's key bytes (the splice only ever
// replaces value spans — #198's construction). Each case runs through both
// call sites and asserts the attribution a decoder reads.
func TestRewriteEscapedModelKeyIsRewritten(t *testing.T) {
	for _, tc := range []struct{ label, in, want string }{
		{"d escaped (the ticket's shape)", `{"mo\u0064el":"evil","id":"c1"}`, `{"mo\u0064el":"member-x","id":"c1"}`},
		{"m escaped, lowercase hex", `{"\u006dodel":"evil","id":"c1"}`, `{"\u006dodel":"member-x","id":"c1"}`},
		{"m escaped, uppercase hex", `{"\u006Dodel":"evil","id":"c1"}`, `{"\u006Dodel":"member-x","id":"c1"}`},
		{"o escaped", `{"m\u006fdel":"evil","id":"c1"}`, `{"m\u006fdel":"member-x","id":"c1"}`},
		{"e escaped", `{"mod\u0065l":"evil","id":"c1"}`, `{"mod\u0065l":"member-x","id":"c1"}`},
		{"l escaped", `{"mode\u006c":"evil","id":"c1"}`, `{"mode\u006c":"member-x","id":"c1"}`},
		{"every letter escaped", `{"\u006d\u006f\u0064\u0065\u006c":"evil"}`, `{"\u006d\u006f\u0064\u0065\u006c":"member-x"}`},
		{"nested in message", `{"type":"message_start","message":{"mo\u0064el":"evil"}}`,
			`{"type":"message_start","message":{"mo\u0064el":"member-x"}}`},
		{"the box key itself escaped", `{"m\u0065ssage":{"mo\u0064el":"evil"}}`,
			`{"m\u0065ssage":{"mo\u0064el":"member-x"}}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := string(rewriteRespModel([]byte(tc.in), "member-x")); got != tc.want {
				t.Errorf("buffered:\n in   %s\n got  %s\n want %s", tc.in, got, tc.want)
			}
			line := []byte("data: " + tc.in + "\n")
			if got := string(rewriteSSEModel(line, "member-x")); got != "data: "+tc.want+"\n" {
				t.Errorf("SSE:\n in   %s\n got  %s\n want %s", line, got, "data: "+tc.want+"\n")
			}
			// What a decoder reads off the wire: the member's name, wherever the
			// dialect puts it.
			top, msg, resp := decodeModelFields(t, []byte(tc.want))
			if top == "" && msg == "" && resp == "" {
				t.Fatalf("test case %q names no stamped field at all", tc.label)
			}
			gotTop, gotMsg, gotResp := decodeModelFields(t, rewriteRespModel([]byte(tc.in), "member-x"))
			if gotTop != top || gotMsg != msg || gotResp != resp {
				t.Errorf("decoded attribution %q/%q/%q, want %q/%q/%q (%s)",
					gotTop, gotMsg, gotResp, top, msg, resp, tc.in)
			}
		})
	}
}

// The ticket's second shape: a duplicate whose keys are BOTH escaped never
// reached the parser at all, so both keys went to the client. Through the
// scanner the repeat is structural (keyIs decodes, record sees the second),
// and the forced map round-trip collapses it — to the encoder's spelling of
// the value the decoder resolved, last-wins like every mainstream parser.
func TestRewriteEscapedDuplicateIsCollapsed(t *testing.T) {
	for _, tc := range []struct {
		label, in, want string
		nested          string // nested field whose model-key count must be exactly 1
	}{
		{"wrong first, correct last", `{"mo\u0064el":"evil","mo\u0064el":"member-x"}`, `{"model":"member-x"}`, ""},
		{"correct first, wrong last", `{"mo\u0064el":"member-x","mo\u0064el":"evil"}`, `{"model":"member-x"}`, ""},
		{"both already correct", `{"mo\u0064el":"member-x","mo\u0064el":"member-x"}`, `{"model":"member-x"}`, ""},
		{"one side literal", `{"mo\u0064el":"evil","model":"member-x"}`, `{"model":"member-x"}`, ""},
		{"nested in message", `{"message":{"mo\u0064el":"evil","mo\u0064el":"member-x"},"id":"c1"}`,
			`{"id":"c1","message":{"model":"member-x"}}`, "message"},
		{"different escape spellings", `{"mo\u0064el":"evil","m\u006fdel":"member-x"}`, `{"model":"member-x"}`, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			buf := string(rewriteRespModel([]byte(tc.in), "member-x"))
			if buf != tc.want {
				t.Errorf("buffered duplicate not collapsed:\n in   %s\n got  %s\n want %s", tc.in, buf, tc.want)
			}
			line := []byte("data: " + tc.in + "\n")
			sse := string(rewriteSSEModel(line, "member-x"))
			if sse != "data: "+tc.want+"\n" {
				t.Errorf("SSE duplicate not collapsed:\n in   %s\n got  %s\n want %s", line, sse, "data: "+tc.want+"\n")
			}
			for _, out := range []string{buf, sse} {
				payload := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSuffix([]byte(out), []byte("\n")), []byte("data: ")))
				paths, err := keyPaths(payload)
				if err != nil {
					t.Fatalf("output does not tokenise: %v (%s)", err, payload)
				}
				// Exactly one model spelling in the object that holds it — a
				// first-wins reader of the forwarded bytes must not see the
				// upstream's earlier value (the existing pin's rule, #183).
				wantPath := "model"
				if tc.nested != "" {
					wantPath = tc.nested + ".model"
				}
				if n := countKeyPaths(paths, wantPath); n != 1 {
					t.Errorf("%d %q keys reached the client, want exactly 1: %s", n, wantPath, payload)
				}
				if top, msg, resp := decodeModelFields(t, payload); top != "member-x" && msg != "member-x" && resp != "member-x" {
					t.Errorf("collapsed output lost the attribution: %q", payload)
				}
			}
		})
	}
}

// The admission must be exactly as wide as the defect and no wider. The counter
// is the observable: a body the old prefilter passed without a parse must not
// gain one. Outside the escape band (U+0060..U+006F is where every letter of
// "model" lives, so an escaped model key ALWAYS trips it) the bodies stay
// untouched AND unlooked-at; inside the band without a model key the scan runs
// and finds nothing — a measured cost, never a change.
func TestPrefilterEscapedAdmissionIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		label     string
		in        string
		wantLook  bool // did the rewrite look inside?
		wantStamp bool // and did it stamp the member's name?
	}{
		{"escape outside the band (A)", `{"choices":[{"delta":{"content":"\u0041"}}]}`, false, false},
		{"escape outside the band (e-acute)", `{"choices":[{"delta":{"content":"caf\u00e9"}}]}`, false, false},
		{"no escapes at all", `{"usage":{"prompt_tokens":5,"completion_tokens":2}}`, false, false},
		{"inside the band, no model key", `{"choices":[{"delta":{"content":"o\u006ops"}}]}`, true, false},
		{"inside the band, escaped model key", `{"mo\u0064el":"evil"}`, true, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			before := attributionParses.Load()
			out := rewriteRespModel([]byte(tc.in), "member-x")
			looked := attributionParses.Load()-before > 0
			if looked != tc.wantLook {
				t.Errorf("looked inside = %v, want %v (%s)", looked, tc.wantLook, tc.in)
			}
			if !tc.wantStamp && !bytes.Equal(out, []byte(tc.in)) {
				t.Errorf("body with nothing to stamp was modified: %s -> %s", tc.in, out)
			}
			if tc.wantStamp && !bytes.Contains(out, []byte("member-x")) {
				t.Errorf("escaped-key body inside the band was not stamped: %s -> %s", tc.in, out)
			}
		})
	}
}

// The scanner-side claim, pinned directly: keyIs decodes \uXXXX inside a key
// (in either hex case), so once a body reaches the scan its escaped keys are
// seen as the fields they decode to. Without this the fix would have to live
// in the scanner instead of the prefilter.
func TestKeyIsDecodesUnicodeEscapes(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		yes       bool
	}{
		{`"mo\u0064el"`, "model", true},
		{`"\u006dodel"`, "model", true},
		{`"\u006Dodel"`, "model", true}, // uppercase hex digit
		{`"m\u006fdel"`, "model", true},
		{`"mod\u0065l"`, "model", true},
		{`"mode\u006c"`, "model", true},
		{`"mode\u006C"`, "model", true},
		{`"m\u0065ssage"`, "message", true},
		{`"resp\u006fns\u0065"`, "response", true},
		{`"models"`, "model", false},
		{`"model "`, "model", false},
		{`"Model"`, "model", false}, // the decoder does not fold case
		{`"mo\u0064elx"`, "model", false},
		{`"\u0064el"`, "model", false}, // decodes to "del"
		{`model`, "model", false},      // not a quoted literal
	} {
		if got := keyIs([]byte(tc.raw), tc.want); got != tc.yes {
			t.Errorf("keyIs(%s, %q) = %v, want %v", tc.raw, tc.want, got, tc.yes)
		}
	}
}

// Preservation pins around the new admission — these passed BEFORE #203 and
// must pass after it: an escaped key with a non-string value is still not
// stamped (the splice only replaces string values), and a body whose escape is
// outside the band still travels byte-identical.
func TestEscapedKeyNonStringStillUntouched(t *testing.T) {
	for _, in := range []string{
		`{"mo\u0064el":5,"id":"c1"}`,
		`{"mo\u0064el":null,"id":"c1"}`,
		`{"message":{"mo\u0064el":{"name":"x"}},"id":"c1"}`,
	} {
		if out := rewriteRespModel([]byte(in), "member-x"); !bytes.Equal(out, []byte(in)) {
			t.Errorf("non-string escaped model was touched: %s -> %s", in, out)
		}
	}
}
