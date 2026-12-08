// The #198 splice harness: a generated adversarial corpus plus a property test
// and a differential against the map round-trip the splice replaces.
//
// A splice bug's failure mode is invalid JSON reaching a client, and hand-picked
// cases only find splice bugs the author already thought of, so this file
// generates payloads instead — escaped quotes, unicode escapes, duplicate keys,
// non-string model values, unusual whitespace, nested dialect shapes, malformed
// bytes — and asserts, for every one of them:
//
//  1. PROPERTY (TestSplicePropertyOutputIsJSONAndOnlyModelChanged): the output
//     is valid JSON, and it decodes to exactly the input with the stamped model
//     fields replaced by the member name — nothing else moved, changed or died;
//  2. DIFFERENTIAL (TestSpliceDifferentialAgainstMapPath): the output agrees
//     with the map round-trip it replaced, semantically. A splice that sorts
//     keys or compacts whitespace differently is a divergence the ticket accepts
//     and this test names; a splice that changes a VALUE is one it does not;
//  3. COVERAGE (TestSpliceCorpusExercisesBothPaths): the corpus really drives
//     both the splice and the map fallback, so neither can pass by never running.
//
// The corpus is seeded and deterministic: a failure reproduces from the seed and
// the case index printed in the failure message.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// corpus
// ---------------------------------------------------------------------------

type spliceCase struct {
	index   int
	payload string // the JSON payload (sometimes deliberately broken)
	name    string // the member name the relay stamps
	line    string // the same payload as an SSE data line, framing varies
	valid   bool   // json.Valid(payload)
}

const (
	spliceCorpusSize = 12000
	spliceCorpusSeed = 198
)

func buildSpliceCorpus(seed int64, n int) []spliceCase {
	rnd := rand.New(rand.NewSource(seed))
	out := make([]spliceCase, 0, n)
	for i := 0; i < n; i++ {
		g := &gen{rnd: rnd, name: pick(rnd, spliceNames...)}
		var payload string
		if rnd.Intn(100) < 15 {
			payload = breakJSON(rnd, genChunk(g))
		} else {
			payload = genChunk(g)
		}
		out = append(out, spliceCase{
			index:   i,
			payload: payload,
			name:    g.name,
			line:    "data:" + pick(rnd, "", " ", "  ", "\t") + payload + pick(rnd, "\n", "\r\n", ""),
			valid:   json.Valid([]byte(payload)),
		})
	}
	return out
}

// gen carries the generator's state: the random source and the member name the
// relay will stamp, so generated model values can be exactly-right as often as
// they are stale.
type gen struct {
	rnd  *rand.Rand
	name string
}

var spliceNames = []string{
	"member-x", "a/b", `a"b`, `a\b`, "mödel", "x\u2028y", "<b>&", "A",
	"qwen3-coder", "", "member/x?y=z", "upstream-qwen",
}

// spliceKeys includes keys that decode to "model" through an escape: the marker
// guard cannot see those, so a duplicate spelled that way is the sharpest
// duplicate case the corpus can generate.
var spliceKeys = []string{
	"model", "message", "response", "id", "object", "created", "choices",
	"delta", "content", "usage", "index", "finish_reason", "role", "status",
	"type", "data", "system_fingerprint", "logprobs", "model ", " Model",
	`mo\u0064el`, `m\u006fdel`,
}

// spliceStrings are JSON string bodies: escaped quotes and backslashes, escaped
// solidus, unicode escapes, raw UTF-8, and text that itself spells a model field.
var spliceStrings = []string{
	"", "hi", "hello there", `a\"b`, `a\\b`, `a\/b`, `\u0041`, `ä`,
	`<`, `&`, `\n`, `\t`, " ", "mödel", "<html> & stuff", "model",
	`{\"model\":\"x\"}`, "1e999", "/", "a b", "€", "\U0001F600",
}

var spliceNumbers = []string{
	"0", "-0", "-1", "1.5", "1e3", "1E+99", "123456789", "0.0001", "1e999",
}

func pick(rnd *rand.Rand, xs ...string) string { return xs[rnd.Intn(len(xs))] }

func ws(rnd *rand.Rand) string {
	return pick(rnd, "", " ", "  ", "\t", "\n", " \n ", "\r\n")
}

func genString(rnd *rand.Rand) string {
	var b bytes.Buffer
	b.WriteByte('"')
	for i := rnd.Intn(4); i > 0; i-- {
		b.WriteString(pick(rnd, spliceStrings...))
	}
	b.WriteByte('"')
	return b.String()
}

func genNumber(rnd *rand.Rand) string { return pick(rnd, spliceNumbers...) }

// modelValue is what an engine might have put where the relay stamps: the right
// name, a stale name, the name spelled with escapes the encoder would not emit,
// a non-string, or junk.
func (g *gen) modelValue() string {
	q, err := marshalNoEscape(g.name)
	if err != nil {
		q = []byte(`"x"`)
	}
	switch rnd := g.rnd; rnd.Intn(12) {
	case 0:
		return `"upstream-qwen"`
	case 1:
		return `"evil"`
	case 2:
		return string(q) // already exactly the bytes the relay writes
	case 3:
		return `"\u0041"`
	case 4:
		return `"a\/b"`
	case 5:
		return `"m\u00f6del"`
	case 6:
		return pick(rnd, "5", "null", "true", `[1]`, `{"name":"member-x"}`)
	case 7:
		return `{"model":"nested"}`
	case 8:
		return genNumber(rnd)
	default:
		return genString(rnd)
	}
}

func (g *gen) value(depth int) string {
	if depth >= 3 {
		return pick(g.rnd, genString(g.rnd), genNumber(g.rnd), "true", "false", "null")
	}
	switch g.rnd.Intn(8) {
	case 0, 1:
		return genString(g.rnd)
	case 2:
		return genNumber(g.rnd)
	case 3:
		return pick(g.rnd, "true", "false", "null")
	case 4, 5:
		return g.object(depth + 1)
	case 6:
		return g.array(depth + 1)
	default:
		return genString(g.rnd)
	}
}

func (g *gen) array(depth int) string {
	parts := make([]string, 0, 4)
	for i := g.rnd.Intn(4); i > 0; i-- {
		parts = append(parts, g.value(depth+1))
	}
	return "[" + joinListRaw(g.rnd, parts) + "]"
}

// object builds an object with random keys from the pool — repeats included,
// which is how duplicate model/message/response keys reach the corpus.
func (g *gen) object(depth int) string {
	parts := make([]string, 0, 6)
	for i := g.rnd.Intn(6); i > 0; i-- {
		key := pick(g.rnd, spliceKeys...)
		val := g.value(depth + 1)
		if key == "model" {
			val = g.modelValue()
		}
		parts = append(parts, `"`+key+`"`+ws(g.rnd)+":"+ws(g.rnd)+val)
	}
	return "{" + joinListRaw(g.rnd, parts) + "}"
}

func joinListRaw(rnd *rand.Rand, parts []string) string {
	sep := ws(rnd) + "," + ws(rnd)
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += ws(rnd) + p + ws(rnd)
	}
	return out
}

// genChunk is one payload: sometimes a realistic chat / Anthropic / Responses
// shape, sometimes a free-form object.
func genChunk(g *gen) string {
	switch g.rnd.Intn(4) {
	case 0:
		return genChatChunk(g)
	case 1:
		return genAnthropicChunk(g)
	case 2:
		return genResponsesChunk(g)
	default:
		return g.object(0)
	}
}

func genChatChunk(g *gen) string {
	rnd := g.rnd
	fields := []string{
		`"id"` + ws(rnd) + ":" + ws(rnd) + `"chatcmpl-1"`,
		`"object"` + ws(rnd) + ":" + ws(rnd) + `"chat.completion.chunk"`,
		`"model"` + ws(rnd) + ":" + ws(rnd) + g.modelValue(),
		`"choices"` + ws(rnd) + ":" + ws(rnd) + `[` + ws(rnd) + `{"index"` + ws(rnd) + ":" + ws(rnd) +
			`0` + ws(rnd) + `,` + ws(rnd) + `"delta"` + ws(rnd) + ":" + ws(rnd) + genString(rnd) + ws(rnd) + `}` + ws(rnd) + `]`,
	}
	if rnd.Intn(4) == 0 {
		fields = append(fields, `"usage"`+ws(rnd)+":"+ws(rnd)+`{"prompt_tokens":10,"completion_tokens":5}`)
	}
	if rnd.Intn(6) == 0 { // a second model key where the relay does not stamp
		fields = append(fields, `"choices"`+ws(rnd)+":"+ws(rnd)+`[{"model"`+ws(rnd)+":"+ws(rnd)+g.modelValue()+`}]`)
	}
	return "{" + joinListRaw(rnd, fields) + "}"
}

func genAnthropicChunk(g *gen) string {
	rnd := g.rnd
	return "{" + joinListRaw(rnd, []string{
		`"type"` + ws(rnd) + ":" + ws(rnd) + `"message_start"`,
		`"message"` + ws(rnd) + ":" + ws(rnd) + `{` + ws(rnd) + `"model"` + ws(rnd) + ":" + ws(rnd) +
			g.modelValue() + ws(rnd) + `,` + ws(rnd) + `"role"` + ws(rnd) + ":" + ws(rnd) + `"assistant"` + ws(rnd) + `}`,
		`"usage"` + ws(rnd) + ":" + ws(rnd) + `{"input_tokens":3}`,
	}) + "}"
}

func genResponsesChunk(g *gen) string {
	rnd := g.rnd
	return "{" + joinListRaw(rnd, []string{
		`"type"` + ws(rnd) + ":" + ws(rnd) + `"response.completed"`,
		`"response"` + ws(rnd) + ":" + ws(rnd) + `{` + ws(rnd) + `"model"` + ws(rnd) + ":" + ws(rnd) +
			g.modelValue() + ws(rnd) + `,` + ws(rnd) + `"status"` + ws(rnd) + ":" + ws(rnd) + `"completed"` + ws(rnd) + `}`,
	}) + "}"
}

// breakJSON turns a payload into a malformed one — the shapes a splice must
// refuse rather than repair.
func breakJSON(rnd *rand.Rand, s string) string {
	b := []byte(s)
	if len(b) == 0 {
		return "{"
	}
	switch rnd.Intn(9) {
	case 0:
		return string(b[:rnd.Intn(len(b)+1)])
	case 1:
		return s + pick(rnd, " x", "}", "]", ",", " null", "{}", "\x00")
	case 2:
		i := rnd.Intn(len(b))
		return string(append(append([]byte{}, b[:i]...), b[i+1:]...))
	case 3:
		b[rnd.Intn(len(b))] = pick(rnd, "}", "\"", ",", "\\", "\x01", ":")[0]
		return string(b)
	case 4:
		if i := bytes.IndexByte(b, '}'); i >= 0 {
			return string(append(append([]byte{}, b[:i]...), append([]byte{','}, b[i:]...)...))
		}
		return s + ","
	case 5:
		i := rnd.Intn(len(b))
		return string(append(append([]byte{}, b[:i]...), append([]byte("\t"), b[i:]...)...))
	case 6:
		return s + pick(rnd, `{"model":"x"`, `,"model":`, `\u00`)
	case 7:
		return pick(rnd, "", "[DONE]", "[]", "5", `"str"`, "null", "{", "{}")
	default:
		i := rnd.Intn(len(b))
		return string(append(append([]byte{}, b[:i]...), append([]byte(`\`), b[i:]...)...))
	}
}

// ---------------------------------------------------------------------------
// oracles (independent of the implementation under test)
// ---------------------------------------------------------------------------

// decodeAny decodes a payload the way the oracles read it: numbers stay text, so
// a value the relay never touches (1e999, 1.50) compares as the bytes it is.
func decodeAny(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// expectedAfterRewrite is the SPEC, not a second implementation: every existing
// string model field at the three dialect positions becomes the name and nothing
// else moves. Duplicate keys fold here exactly as they do in any last-wins
// reader, which is what lets the property test tolerate the map path collapsing
// them; the "no duplicate ever reaches a client" rule is pinned separately in
// TestSpliceDuplicateModelKeyStillCollapses.
func expectedAfterRewrite(payload []byte, name string) (any, bool) {
	v, err := decodeAny(payload)
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return v, false
	}
	if _, isStr := m["model"].(string); isStr {
		m["model"] = name
	}
	for _, key := range []string{"message", "response"} {
		if sub, ok := m[key].(map[string]any); ok {
			if _, isStr := sub["model"].(string); isStr {
				sub["model"] = name
			}
		}
	}
	return m, true
}

// keyPaths lists a payload's object keys in DOCUMENT order. The map round-trip
// sorts them; a splice must not, so this is how the tests pin "nothing moved".
func keyPaths(b []byte) (paths []string, err error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // a token walk that converts numbers would choke on 1e999
	var walk func(prefix string) error
	walk = func(prefix string) error {
		tok, terr := dec.Token()
		if terr != nil {
			return terr
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil // a scalar: Token() already consumed it
		}
		switch d {
		case '{':
			for dec.More() {
				kt, kerr := dec.Token()
				if kerr != nil {
					return kerr
				}
				key, isStr := kt.(string)
				if !isStr {
					return fmt.Errorf("object key is not a string")
				}
				p := key
				if prefix != "" {
					p = prefix + "." + key
				}
				paths = append(paths, p)
				if werr := walk(p); werr != nil {
					return werr
				}
			}
		case '[':
			for i := 0; dec.More(); i++ {
				if werr := walk(fmt.Sprintf("%s[%d]", prefix, i)); werr != nil {
					return werr
				}
			}
		default:
			return fmt.Errorf("unexpected delimiter %v", d)
		}
		_, cerr := dec.Token() // the closing delimiter
		return cerr
	}
	if werr := walk(""); werr != nil {
		return nil, werr
	}
	return paths, nil
}

// ---------------------------------------------------------------------------
// the pre-change entry points, as the differential's fixed target
// ---------------------------------------------------------------------------

// oldRewriteRespModel is the buffered map round-trip behind today's admission:
// the prefilter plus rewriteRespModelMap, which is all there was before #198.
// Its gate is the entry point's gate (#203 widened both from the bare marker
// to admitsScan) on purpose: the differential compares the splice
// against the map path on the SAME eligibility, and a target that refused
// payloads the entry point admits would compare nothing on exactly the class
// #203 adds.
func oldRewriteRespModel(body []byte, name string) []byte {
	if !admitsScan(body) {
		return body
	}
	return rewriteRespModelMap(body, name)
}

// oldRewriteSSEModel is the SSE map entry point: rewriteSSEModelMap carries
// the same widened admission its caller does (#203).
func oldRewriteSSEModel(line []byte, name string) []byte {
	return rewriteSSEModelMap(line, name)
}

// ---------------------------------------------------------------------------
// tests
// ---------------------------------------------------------------------------

func TestSplicePropertyOutputIsJSONAndOnlyModelChanged(t *testing.T) {
	for _, tc := range buildSpliceCorpus(spliceCorpusSeed, spliceCorpusSize) {
		in := []byte(tc.payload)
		out := rewriteRespModel(in, tc.name)
		sse := rewriteSSEModel([]byte(tc.line), tc.name)

		if !admitsScan(in) {
			// The prefilter never looks at this payload — it carries neither the
			// literal marker nor an escape in the band where every letter of
			// "model" lives — so nothing may change. Before #203 this branch also
			// swallowed payloads whose model key was spelled with a unicode
			// escape ("mo\u0064el"), which the marker cannot see; the escaped-key
			// probe admits those now, and they are checked by the properties
			// below like any other admitted payload.
			if !bytes.Equal(out, in) || !bytes.Equal(sse, []byte(tc.line)) {
				t.Fatalf("case %d: payload the prefilter does not admit was modified\n in  %q\n out %q\n sse %q",
					tc.index, tc.payload, out, sse)
			}
			continue
		}
		if !tc.valid {
			if !bytes.Equal(out, in) {
				t.Fatalf("case %d: malformed payload was modified\n in  %q\n out %q", tc.index, tc.payload, out)
			}
			if !bytes.Equal(sse, []byte(tc.line)) {
				t.Fatalf("case %d: malformed SSE payload was modified\n in  %q\n out %q", tc.index, tc.line, sse)
			}
			continue
		}
		if !json.Valid(out) {
			t.Fatalf("case %d: output is not valid JSON\n name %q\n in   %s\n out  %s", tc.index, tc.name, tc.payload, out)
		}
		want, _ := expectedAfterRewrite(in, tc.name)
		got, err := decodeAny(out)
		if err != nil {
			t.Fatalf("case %d: output did not decode: %v (%s)", tc.index, err, out)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d: output differs somewhere other than the model fields\n name %q\n in   %s\n out  %s\n want %#v\n got  %#v",
				tc.index, tc.name, tc.payload, out, want, got)
		}

		// The same payload through the SSE call site. A line that needed no
		// rewrite keeps its own framing; a rewritten line is rebuilt canonical.
		if bytes.Equal(sse, []byte(tc.line)) {
			continue
		}
		if !bytes.HasPrefix(sse, []byte("data: ")) || !bytes.HasSuffix(sse, []byte("\n")) {
			t.Fatalf("case %d: SSE framing broken\n in  %q\n out %q", tc.index, tc.line, sse)
		}
		sseOut := bytes.TrimSpace(sse[len("data: "):])
		if !json.Valid(sseOut) {
			t.Fatalf("case %d: SSE output payload is not valid JSON\n in  %q\n out %q", tc.index, tc.line, sse)
		}
		gotSSE, err := decodeAny(sseOut)
		if err != nil || !reflect.DeepEqual(gotSSE, want) {
			t.Fatalf("case %d: SSE output differs somewhere other than the model fields\n in   %q\n out  %q\n err %v",
				tc.index, tc.line, sse, err)
		}
	}
}

// TestSpliceDifferentialAgainstMapPath is the acceptance test: every divergence
// from the map round-trip the splice replaces must be reported, and the only
// divergence class the ticket allows is the one it names — key order and
// insignificant whitespace, which the splice stops normalising. A divergence in
// any VALUE is a bug. Since #203 the admitted set also carries escaped-key
// spellings, which widens the allowed canonicalisation by one spelling: the map
// re-encodes, so a key the upstream escaped arrives literal and sorted, while the
// splice keeps the upstream's own bytes — the decoded VALUES still have to agree,
// and that is the invariant this test enforces.
func TestSpliceDifferentialAgainstMapPath(t *testing.T) {
	var identical, canonicalOnly, reEncoded int
	var samples []string
	for _, tc := range buildSpliceCorpus(spliceCorpusSeed, spliceCorpusSize) {
		in := []byte(tc.payload)
		old := oldRewriteRespModel(in, tc.name)
		got := rewriteRespModel(in, tc.name)
		if !bytes.Equal(old, in) {
			reEncoded++
		}
		if bytes.Equal(old, got) {
			identical++
			continue
		}
		oldV, oldErr := decodeAny(old)
		gotV, gotErr := decodeAny(got)
		if oldErr != nil || gotErr != nil || !reflect.DeepEqual(oldV, gotV) {
			t.Fatalf("case %d: SEMANTIC divergence from the map round-trip\n name %q\n in     %s\n map    %s\n splice %s\n mapErr %v spliceErr %v",
				tc.index, tc.name, tc.payload, old, got, oldErr, gotErr)
		}
		canonicalOnly++
		if len(samples) < 4 {
			samples = append(samples, fmt.Sprintf("in=%s\n     map=%s\n     splice=%s", tc.payload, old, got))
		}
	}
	t.Logf("differential: %d byte-identical, %d canonicalisation-only divergences; the map path re-encoded %d of %d payloads",
		identical, canonicalOnly, reEncoded, spliceCorpusSize)
	for _, s := range samples {
		t.Logf("  divergence sample: %s", s)
	}
	if canonicalOnly == 0 {
		t.Error("the splice diverged from the map path on nothing: either it never runs or it changed no behaviour — check the corpus")
	}
}

// TestSpliceCorpusExercisesBothPaths keeps the differential honest: a corpus
// that only produced rewrite payloads (or only no-ops) would pass without
// testing the branch it is meant to test.
func TestSpliceCorpusExercisesBothPaths(t *testing.T) {
	var reEncoded, untouched, invalid, objects, malformedObjects int
	for _, tc := range buildSpliceCorpus(spliceCorpusSeed, spliceCorpusSize) {
		in := []byte(tc.payload)
		if !tc.valid {
			invalid++
			var m map[string]json.RawMessage
			if json.Unmarshal(in, &m) == nil && m != nil {
				malformedObjects++
			}
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(in, &m) == nil && m != nil {
			objects++
		}
		if bytes.Equal(oldRewriteRespModel(in, tc.name), in) {
			untouched++
		} else {
			reEncoded++
		}
	}
	t.Logf("corpus: %d valid objects, %d re-encoded by the map path, %d untouched, %d malformed (%d of them parse-shaped)",
		objects, reEncoded, untouched, invalid, malformedObjects)
	if reEncoded == 0 || untouched == 0 {
		t.Fatalf("corpus does not drive both branches: re-encoded=%d untouched=%d", reEncoded, untouched)
	}
	if invalid == 0 || objects == 0 {
		t.Fatalf("corpus is missing malformed (%d) or object (%d) shapes", invalid, objects)
	}
}

// ---------------------------------------------------------------------------
// hand-written hazard pins (#198) — one per hazard the ticket names
// ---------------------------------------------------------------------------

// countKeyPaths counts how often a key path appears in a payload's ordered key
// list — a duplicate key shows up twice, which is what makes this the pin for
// "the duplicate is gone before the bytes leave the relay".
func countKeyPaths(paths []string, want string) int {
	n := 0
	for _, p := range paths {
		if p == want {
			n++
		}
	}
	return n
}

// runBoth calls the rewrite through both call sites.
func runBoth(t *testing.T, payload, name string) (buffered, sse string) {
	t.Helper()
	buffered = string(rewriteRespModel([]byte(payload), name))
	line := []byte("data: " + payload + "\n")
	out := rewriteSSEModel(line, name)
	if bytes.Equal(out, line) {
		sse = string(line)
	} else {
		sse = string(out)
	}
	return
}

// A naive scan for the next '"' truncates mid-value the moment the model name
// contains an escaped quote, and a scan that finds the first `"model"` anywhere
// finds one that is inside someone else's string.
func TestSpliceHonoursEscapesInsideTheModelValue(t *testing.T) {
	for _, tc := range []struct{ label, in, name, want string }{
		{"escaped quote in the name", `{"model":"a\"b","id":"c1"}`, "x", `{"model":"x","id":"c1"}`},
		{"escaped backslash in the name", `{"model":"a\\b","id":"c1"}`, "x", `{"model":"x","id":"c1"}`},
		{"content faking a model key", `{"c":"x\",\"model\":\"evil","model":"up"}`, "member-x",
			`{"c":"x\",\"model\":\"evil","model":"member-x"}`},
		{"name is the last key after fake content", `{"c":"\"model\":\"evil\"","model":"up"}`, "member-x",
			`{"c":"\"model\":\"evil\"","model":"member-x"}`},
		{"escaped solidus", `{"model":"a\/b","id":"c1"}`, "a/b", `{"model":"a/b","id":"c1"}`},
		{"unicode escape", `{"model":"\u0041","id":"c1"}`, "A", `{"model":"A","id":"c1"}`},
		{"escaped html chars", `{"model":"\u003cb\u003e","id":"c1"}`, "<b>", `{"model":"<b>","id":"c1"}`},
		{"stamped name needs escaping", `{"model":"up","id":"c1"}`, `a"b`, `{"model":"a\"b","id":"c1"}`},
		{"stamped name needs a backslash", `{"model":"up","id":"c1"}`, `a\b`, `{"model":"a\\b","id":"c1"}`},
		{"stamped name needs u2028", `{"model":"up","id":"c1"}`, "x\u2028y", `{"model":"x\u2028y","id":"c1"}`},
		{"already the encoder's spelling", `{"model":"a\"b","id":"c1"}`, `a"b`, `{"model":"a\"b","id":"c1"}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if !json.Valid([]byte(tc.in)) {
				t.Fatalf("the test input is not valid JSON: %s", tc.in)
			}
			if got, sse := runBoth(t, tc.in, tc.name); got != tc.want || sse != "data: "+tc.want+"\n" {
				t.Errorf("splice mangled escapes:\n in   %s\n name %q\n got  %s\n sse  %s\n want %s",
					tc.in, tc.name, got, sse, tc.want)
			}
		})
	}
}

// The behaviour change #198 names: the rewrite path stops canonicalising. The map
// fallback still sorts and compacts, and that difference is pinned here as well
// as in TestRewriteWrongNameOutputUnchanged.
func TestSplicePreservesKeyOrderAndWhitespace(t *testing.T) {
	for _, tc := range []struct{ label, in, want string }{
		{"top level order and spacing", `{"z" : 1, "model":"up", "a":2}`, `{"z" : 1, "model":"member-x", "a":2}`},
		{"nested order and spacing",
			`{"message" : { "model" : "up" , "role":"assistant" }, "type":"x"}`,
			`{"message" : { "model" : "member-x" , "role":"assistant" }, "type":"x"}`},
		{"newlines kept", "{\n\t\"id\": \"c1\",\n\t\"model\": \"up\"\n}", "{\n\t\"id\": \"c1\",\n\t\"model\": \"member-x\"\n}"},
		{"numbers keep their spelling", `{"n":1.50,"model":"up","e":1e999}`, `{"n":1.50,"model":"member-x","e":1e999}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got := string(rewriteRespModel([]byte(tc.in), "member-x"))
			if got != tc.want {
				t.Errorf("splice did not preserve the payload bytes:\n in   %q\n got  %q\n want %q", tc.in, got, tc.want)
			}
			inPaths, err1 := keyPaths([]byte(tc.in))
			outPaths, err2 := keyPaths([]byte(got))
			if err1 != nil || err2 != nil {
				t.Fatalf("keyPaths failed: %v / %v", err1, err2)
			}
			if !reflect.DeepEqual(inPaths, outPaths) {
				t.Errorf("the splice moved keys: %v -> %v", inPaths, outPaths)
			}
			// The fallback still canonicalises: same payload, sorted keys.
			mapOut := string(rewriteRespModelMap([]byte(tc.in), "member-x"))
			if bytes.Contains([]byte(tc.in), []byte(" ")) && mapOut == tc.in {
				t.Errorf("the map fallback stopped canonicalising: %s -> %s", tc.in, mapOut)
			}
		})
	}
}

// The mandated duplicate pin: a repeated model key still collapses, at the top
// level and nested, through both call sites. Every case must come back with
// exactly one "model" spelling in the object that holds it — a first-wins reader
// of the forwarded bytes must not be able to see the upstream's earlier value.
func TestSpliceDuplicateModelKeyStillCollapses(t *testing.T) {
	for _, tc := range []struct {
		label, in, want string
		nested          string // nested field whose model-key count must be 1
	}{
		// clang-format off
		{
			label: "top level, correct last",
			in:    `{"model":"evil","model":"member-x"}`,
			want:  `{"model":"member-x"}`,
		},
		{
			label: "top level, wrong last",
			in:    `{"model":"member-x","model":"evil"}`,
			want:  `{"model":"member-x"}`,
		},
		{
			label: "top level with other keys",
			in:    `{"model":"evil","model":"member-x","z": 1}`,
			want:  `{"model":"member-x","z":1}`,
		},
		{
			label:  "nested in message, nothing else changes",
			in:     `{"message":{"model":"evil","model":"member-x"},"id":"c1"}`,
			want:   `{"id":"c1","message":{"model":"member-x"}}`,
			nested: "message",
		},
		{
			label:  "nested in message, top forces the rewrite",
			in:     `{"model":"evil","message":{"model":"evil","model":"member-x"}}`,
			want:   `{"message":{"model":"member-x"},"model":"member-x"}`,
			nested: "message",
		},
		{
			label:  "nested in response, message forces the rewrite",
			in:     `{"message":{"model":"stale"},"response":{"model":"evil","model":"member-x"}}`,
			want:   `{"message":{"model":"member-x"},"response":{"model":"member-x"}}`,
			nested: "response",
		},
		{
			label: "duplicate key spelled with a unicode escape",
			in:    `{"model":"evil","mo\u0064el":"member-x"}`,
			want:  `{"model":"member-x"}`,
		},
		{
			label:  "nested duplicate key spelled with a unicode escape",
			in:     `{"message":{"model":"evil","mo\u0064el":"member-x"},"id":"c1"}`,
			want:   `{"id":"c1","message":{"model":"member-x"}}`,
			nested: "message",
		},
		{
			label:  "the message box itself is duplicated",
			in:     `{"message":{"model":"up"},"message":{"model":"evil"}}`,
			want:   `{"message":{"model":"member-x"}}`,
			nested: "message",
		},
		// clang-format on
	} {
		t.Run(tc.label, func(t *testing.T) {
			buf, sse := runBoth(t, tc.in, "member-x")
			if buf != tc.want {
				t.Errorf("buffered: duplicate model key not collapsed:\n in   %s\n out  %s\n want %s", tc.in, buf, tc.want)
			}
			if sse != "data: "+tc.want+"\n" {
				t.Errorf("SSE: duplicate model key not collapsed:\n in   %s\n out  %s\n want %s", tc.in, sse, "data: "+tc.want+"\n")
			}
			for _, out := range []string{buf, sse} {
				payload := strings.TrimSuffix(strings.TrimPrefix(out, "data: "), "\n")
				// Count per OBJECT: a legitimate payload carries a model key at
				// the top level and in message/response by design, so the rule
				// is "no object that holds a stamped model key holds two".
				paths, kerr := keyPaths([]byte(payload))
				if kerr != nil {
					t.Fatalf("output does not tokenise: %v (%s)", kerr, payload)
				}
				if n := countKeyPaths(paths, "model"); n > 1 {
					t.Errorf("%d top-level model keys reached the client, want at most 1: %s", n, payload)
				}
				if tc.nested != "" {
					if n := countKeyPaths(paths, tc.nested+".model"); n > 1 {
						t.Errorf("%s carries %d model keys, want at most 1: %s", tc.nested, n, payload)
					}
				}
				if top, msg, resp := decodeModelFields(t, []byte(payload)); top != "member-x" && msg != "member-x" && resp != "member-x" {
					t.Errorf("collapse lost the attribution: %s", payload)
				}
			}
		})
	}
}

// A model key the relay does not stamp must survive untouched, and must not be
// the one that gets rewritten.
func TestSpliceLeavesUntouchedNestedModelKeys(t *testing.T) {
	for _, tc := range []struct{ label, in, want string }{
		{"choices entry keeps its own model",
			`{"model":"up","choices":[{"model":"sub","index":0}]}`,
			`{"model":"member-x","choices":[{"model":"sub","index":0}]}`},
		{"only an unstamped model key: nothing is rewritten",
			`{"choices":[{"model":"sub"}]}`,
			`{"choices":[{"model":"sub"}]}`},
		{"deep inside message, not the stamped one",
			`{"model":"up","message":{"meta":{"model":"sub"},"model":"up2"}}`,
			`{"model":"member-x","message":{"meta":{"model":"sub"},"model":"member-x"}}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got, _ := runBoth(t, tc.in, "member-x"); got != tc.want {
				t.Errorf("wrong model field spliced:\n in   %s\n out  %s\n want %s", tc.in, got, tc.want)
			}
		})
	}
}

// The isJSONString guard: a non-string model value is never spliced over.
func TestSpliceNonStringModelNotSpliced(t *testing.T) {
	for _, tc := range []struct{ label, in, want string }{
		{"number stays", `{"model":5,"id":"c1"}`, `{"model":5,"id":"c1"}`},
		{"null stays", `{"model":null,"id":"c1"}`, `{"model":null,"id":"c1"}`},
		{"bool stays", `{"model":true,"id":"c1"}`, `{"model":true,"id":"c1"}`},
		{"object stays", `{"model":{"name":"member-x"},"id":"c1"}`, `{"model":{"name":"member-x"},"id":"c1"}`},
		{"array stays", `{"model":[1],"id":"c1"}`, `{"model":[1],"id":"c1"}`},
		{"non-string top, string nested",
			`{"model":5,"message":{"model":"up"}}`,
			`{"model":5,"message":{"model":"member-x"}}`},
		{"string top, non-string nested",
			`{"model":"up","message":{"model":null}}`,
			`{"model":"member-x","message":{"model":null}}`},
		{"null message box", `{"model":"up","message":null}`, `{"model":"member-x","message":null}`},
		{"string message box", `{"model":"up","message":"plain"}`, `{"model":"member-x","message":"plain"}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got, _ := runBoth(t, tc.in, "member-x"); got != tc.want {
				t.Errorf("non-string model was spliced:\n in   %s\n out  %s\n want %s", tc.in, got, tc.want)
			}
		})
	}
}

// Anything the splice's scanner cannot prove is exactly one JSON object is
// forwarded untouched — the splice repairs nothing, it declines.
func TestSpliceRefusesMalformedPayload(t *testing.T) {
	for _, in := range []string{
		`{"model":"up"`,
		`{"model":"up"}}`,
		`{"model":"up"} x`,
		`{"model":"up","n":01}`,
		`{"model":"up","n":.5}`,
		`{"model":"up","n":1.}`,
		`{"model":"up","s":"\q"}`,
		`{"model":"up",}`,
		`{"model":"up" extra`,
		`{"model":"up" "x":1}`,
		`{"model":"up","s":"a	b"}`,
		`{"model":tru}`,
		`{"model":"up",,"x":1}`,
		`{,}`,
		`[{"model":"up"}]`,
		`{"model":"up"} {"model":"up"}`,
		``,
		`{`,
	} {
		t.Run(in, func(t *testing.T) {
			if _, res := spliceModel([]byte(in), "member-x"); res != spliceNo {
				t.Errorf("spliceModel accepted a payload it must refuse (%q): %v", in, res)
			}
			if out := rewriteRespModel([]byte(in), "member-x"); !bytes.Equal(out, []byte(in)) {
				t.Errorf("malformed payload was modified: %q -> %s", in, out)
			}
			line := []byte("data: " + in + "\n")
			if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, line) {
				t.Errorf("malformed SSE payload was modified: %q -> %s", line, out)
			}
		})
	}
}

// SSE framing: the payload is found behind the `data:` prefix, and a rewritten
// line is rebuilt canonical while an untouched line keeps its own bytes.
func TestSpliceSSEFraming(t *testing.T) {
	for _, tc := range []struct{ label, line, want string }{
		{"canonical", `data: {"model":"up"}` + "\n", `data: {"model":"member-x"}` + "\n"},
		{"no space after the colon", `data:{"model":"up"}` + "\n", `data: {"model":"member-x"}` + "\n"},
		{"extra spaces", `data:   {"model":"up"}` + "\n", `data: {"model":"member-x"}` + "\n"},
		{"CRLF line", `data: {"model":"up"}` + "\r\n", `data: {"model":"member-x"}` + "\n"},
		{"no trailing newline", `data: {"model":"up"}`, `data: {"model":"member-x"}` + "\n"},
		{"no-op keeps the line's own bytes", `data:{"model":"member-x"}` + "\r\n", `data:{"model":"member-x"}` + "\r\n"},
		{"not a data line", `event: message` + "\n", `event: message` + "\n"},
		{"shorter than the prefix", `id:` + "\n", `id:` + "\n"},
		{"empty line", "\n", "\n"},
		{"comment line", `: ping` + "\n", `: ping` + "\n"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := string(rewriteSSEModel([]byte(tc.line), "member-x")); got != tc.want {
				t.Errorf("SSE framing:\n in  %q\n out %q\n want %q", tc.line, got, tc.want)
			}
		})
	}
}

// The last chunk of an OpenAI stream spells its delta as an empty object:
// {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}. An object with no
// members was the one shape the scanner refused while everything around it was
// fine, which sent every stream's final chunk down the map round-trip. The pin
// sits at the entry point, not only on the result code: the fallback sorts keys
// and compacts whitespace, so a golden that matches the upstream bytes proves the
// splice actually ran.
func TestSpliceEmptyDeltaChunkTakesTheSplicePath(t *testing.T) {
	const in = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"upstream-qwen","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	const want = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"member-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

	if _, res := spliceModel([]byte(in), "member-x"); res != spliceDone {
		t.Errorf("the standard final chunk was not spliced, result %v: the scanner must accept an empty object", res)
	}
	if got := string(rewriteRespModel([]byte(in), "member-x")); got != want {
		t.Errorf("final buffered chunk took the map path (keys sorted, whitespace compacted):\n in   %q\n got   %q\n want %q", in, got, want)
	}
	if got := string(rewriteSSEModel([]byte("data: "+in+"\n"), "member-x")); got != "data: "+want+"\n" {
		t.Errorf("final SSE chunk took the map path:\n got  %q\n want %q", got, "data: "+want+"\n")
	}
	// An empty object with whitespace inside is the same shape: the empty-object
	// case skips whitespace exactly as the array case does.
	if _, res := spliceModel([]byte(`{"model":"up","x":{ }}`), "member-x"); res != spliceDone {
		t.Errorf("{ } was not spliced, result %v", res)
	}
}

// The splice must actually take the shapes that matter: a scanner tightened until
// it refuses real chunks would pass every correctness test while doing nothing.
func TestSpliceTakesTheFastPathOnRealShapes(t *testing.T) {
	for _, tc := range []struct {
		label, payload string
		want           spliceResult
	}{
		{"chat chunk", `{"id":"c1","object":"chat.completion.chunk","created":1700000000,"model":"upstream-qwen","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`, spliceDone},
		{"anthropic message_start", `{"type":"message_start","message":{"model":"claude-x","role":"assistant"},"usage":{"input_tokens":3}}`, spliceDone},
		{"responses event", `{"type":"response.completed","response":{"model":"resp-x","status":"completed"},"id":"resp_1"}`, spliceDone},
		{"embeddings body", `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"embed-x"}`, spliceDone},
		{"already correct", `{"id":"c1","model":"member-x","choices":[{"delta":{"content":"hi"}}]}`, spliceUnchanged},
		{"both dialects", `{"model":"up","message":{"model":"up"},"response":{"model":"up"}}`, spliceDone},
		{"duplicate at a stamped key", `{"model":"evil","model":"member-x"}`, spliceDuplicate},
		{"escaped-key duplicate", `{"model":"evil","mo\u0064el":"member-x"}`, spliceDuplicate},
		{"usage-only chunk is not attribution business", `{"choices":[{"delta":{"content":"hi"}}],"usage":{"total_tokens":9}}`, spliceUnchanged},
		{"final chunk of a stream (empty delta)", `{"id":"c1","model":"upstream-qwen","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, spliceDone},
		{"empty object with whitespace inside", `{"model":"up","x":{ }}`, spliceDone},
		{"empty object has nothing to stamp", `{}`, spliceUnchanged},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if _, got := spliceModel([]byte(tc.payload), "member-x"); got != tc.want {
				t.Errorf("spliceModel(%s) = %v, want %v", tc.payload, got, tc.want)
			}
		})
	}
}

func BenchmarkRewriteSSEModelDuplicate(b *testing.B) {
	line := []byte(`data: {"id":"c1","model":"member-x","model":"upstream-qwen","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModel(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkSpliceModelOnly(b *testing.B) {
	payload := []byte(fmt.Sprintf(benchChunk, benchUpstreamName))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, res := spliceModel(payload, benchRelayName); res != spliceDone {
			b.Fatalf("splice refused its own benchmark payload: %v", res)
		}
	}
}

// BenchmarkRewriteSSEModelDuplicateMapPath is the same duplicate payload through
// the map round-trip: what the duplicate path cost before #198, kept so the
// comparison is in the same run rather than in a comment.
func BenchmarkRewriteSSEModelDuplicateMapPath(b *testing.B) {
	line := []byte(`data: {"id":"c1","model":"member-x","model":"upstream-qwen","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := rewriteSSEModelMap(line, benchRelayName); len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

// BenchmarkSpliceModelPlusValid prices the json.Valid belt on top of the splice:
// the difference is what the "never emit invalid JSON" guarantee costs.
func BenchmarkSpliceModelPlusValid(b *testing.B) {
	payload := []byte(fmt.Sprintf(benchChunk, benchUpstreamName))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, res := spliceModel(payload, benchRelayName)
		if res != spliceDone || !json.Valid(out) {
			b.Fatal("splice failed")
		}
	}
}
