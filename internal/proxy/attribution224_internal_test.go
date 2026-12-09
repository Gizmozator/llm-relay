// #224 — the depth-band hole in the attribution rewrite.
//
// The splice scan refuses payloads nested deeper than maxScanDepth, and the
// map fallback then decides duplicates LEXICALLY (hasUnlocatedModelKey counts
// the literal "model" marker). encoding/json, however, still decodes such a
// payload (its own nesting limit is far higher) and FOLDS escaped duplicate
// keys — "mo\u0064el" unescapes to "model", last-wins. A payload in the band
// whose stamped duplicate is spelled with an escape reaches the fallback with
// changed=false (the folded value already equals the stamp) and the marker
// count blind to the escaped spelling, so the raw body is forwarded with BOTH
// keys: a first-wins client reads the attacker's earlier value while every
// last-wins reader sees the stamp. The #183 invariant ("a repeated key
// reaches the client on neither path") had that band as its hole.
//
// These pins build the band for real: a first member nested past
// maxScanDepth, then the duplicate. They fail on the unfixed code with the raw
// body forwarded verbatim, both keys intact.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// depthBandNesting sits past maxScanDepth (the splice scan refuses the body)
// and far under encoding/json's decoder limit (Unmarshal still folds it): the
// band where the two halves of the rewrite disagree about the payload.
const depthBandNesting = 250

// deepBandBody is one top-level object whose FIRST member nests
// depthBandNesting levels deep, followed by members — the shape the scan
// refuses and the decoder takes.
func deepBandBody(members string) []byte {
	var b bytes.Buffer
	b.WriteString(`{"pad":`)
	b.WriteString(strings.Repeat(`{"a":`, depthBandNesting))
	b.WriteString(`1`)
	b.WriteString(strings.Repeat(`}`, depthBandNesting))
	b.WriteString(",")
	b.WriteString(members)
	b.WriteString("}")
	return b.Bytes()
}

// brief truncates a payload for failure output: the band body is ~1.6 kB of
// nesting that says nothing once the tail (the duplicate keys) is shown.
func brief(payload string) string {
	const head, tail = 40, 120
	if len(payload) <= head+tail {
		return payload
	}
	return payload[:head] + fmt.Sprintf("…(%d bytes)…", len(payload)) + payload[len(payload)-tail:]
}

func TestRewriteDepthBandEscapedDuplicateNeverReachesTheClient(t *testing.T) {
	for _, tc := range []struct {
		label  string
		body   []byte
		nested string // stamped position whose model keys must number exactly 1
	}{
		{"ticket shape: escaped duplicate, folded value equals the stamp",
			deepBandBody(`"mo\u0064el":"evil","mo\u0064el":"member-x"`), ""},
		{"mixed spellings: escaped evil first, literal stamp second",
			deepBandBody(`"mo\u0064el":"evil","model":"member-x"`), ""},
		{"nested in the message box",
			deepBandBody(`"message":{"mo\u0064el":"evil","mo\u0064el":"member-x"},"id":"c1"`), "message"},
		{"nested in the response box",
			deepBandBody(`"response":{"mo\u0064el":"evil","mo\u0064el":"member-x"},"id":"c1"`), "response"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			// The premise of the hole, pinned so the test says so if the band ever
			// closes: the body is valid JSON the decoder folds, and the scan
			// refuses it for depth.
			if !json.Valid(tc.body) {
				t.Fatalf("test body is not valid JSON: %s", brief(string(tc.body)))
			}
			if _, res := spliceModel(tc.body, "member-x"); res != spliceNo {
				t.Fatalf("body no longer sits in the depth band (splice result %v); "+
					"the pin needs a body the scan refuses but the decoder folds", res)
			}
			buf, sse := runBoth(t, string(tc.body), "member-x")
			for _, out := range []string{buf, sse} {
				payload := strings.TrimSuffix(strings.TrimPrefix(out, "data: "), "\n")
				if !json.Valid([]byte(payload)) {
					t.Fatalf("output is not JSON: %s", brief(payload))
				}
				paths, err := keyPaths([]byte(payload))
				if err != nil {
					t.Fatalf("output does not tokenise: %v", err)
				}
				wantPath := "model"
				if tc.nested != "" {
					wantPath = tc.nested + ".model"
				}
				if n := countKeyPaths(paths, wantPath); n != 1 {
					t.Errorf("%d %q keys reached the client, want exactly 1 — a first-wins "+
						"reader of the forwarded bytes sees the upstream's earlier value: %s",
						n, wantPath, brief(payload))
				}
				if bytes.Contains([]byte(payload), []byte("evil")) {
					t.Errorf("the attacker's value reached the client: %s", brief(payload))
				}
				top, msg, resp := decodeModelFields(t, []byte(payload))
				got := top
				switch tc.nested {
				case "message":
					got = msg
				case "response":
					got = resp
				}
				if got != "member-x" {
					t.Errorf("attribution at %q = %q, want %q (%s)", wantPath, got, "member-x", brief(payload))
				}
			}
		})
	}
}

// The reconciliation's switch is the escape probe asked WITHOUT the prefilter's
// marker-first short circuit: admitsScan must keep paying one Contains on the
// hot path (#203's measured cost), so the refusal branch asks the probe on its
// own. Pinned directly, per shape, the same way TestKeyIsDecodesUnicodeEscapes
// pins the scanner's decode claim — a mutant that stops reporting which half
// knows about escapes dies here first.
func TestHasEscapedModelAttributeProbeSeparatesTheHalves(t *testing.T) {
	for _, tc := range []struct {
		label, in string
		want      bool
		wantAdmit bool // admitsScan's own answer — unchanged by the split (#203's narrowness)
	}{
		{"escaped model key (the ticket's spelling)", `{"mo\u0064el":"x"}`, true, true},
		{"uppercase hex in the band", `{"\u006Dodel":"x"}`, true, true},
		{"every letter escaped", `{"\u006d\u006f\u0064\u0065\u006c":"x"}`, true, true},
		{"escape below the band (A)", `{"a":"A"}`, false, false},
		{"escape outside the band (e-acute)", `{"choices":[{"delta":{"content":"caf\u00e9"}}]}`, false, false},
		{"literal marker only, no escape", `{"model":"x"}`, false, true},
		{"no model key, no escape", `{"usage":{"prompt_tokens":5}}`, false, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := hasEscapedModelAttributeProbe([]byte(tc.in)); got != tc.want {
				t.Errorf("hasEscapedModelAttributeProbe(%s) = %v, want %v", tc.in, got, tc.want)
			}
			if got := admitsScan([]byte(tc.in)); got != tc.wantAdmit {
				t.Errorf("admitsScan(%s) = %v, want %v", tc.in, got, tc.wantAdmit)
			}
		})
	}
}

// The reconciliation must be exactly as wide as the defect. A scan refusal with
// NO escape in the body keeps the lexical guard: the marker count is exact for
// literal spellings, so forcing there would re-encode payloads #224 never
// touched and churn the byte fidelity #183/#198 promise. Both halves of that
// are pinned — an already-correct deep body still travels byte-identical, and a
// stale deep body still gets exactly what the plain map round-trip produced
// before #224.
func TestDepthBandMarkerOnlyRefusalsKeepTheLexicalGuard(t *testing.T) {
	correct := deepBandBody(`"model":"member-x"`)
	if out := rewriteRespModel(correct, "member-x"); !bytes.Equal(out, correct) {
		t.Errorf("marker-only deep no-op lost its byte fidelity:\n in  %s\n out %s", brief(string(correct)), brief(string(out)))
	}
	line := append([]byte("data: "), append(append([]byte{}, correct...), '\n')...)
	if out := rewriteSSEModel(line, "member-x"); !bytes.Equal(out, line) {
		t.Errorf("marker-only deep no-op SSE line lost its byte fidelity: %s", brief(string(out)))
	}

	stale := deepBandBody(`"model":"upstream-qwen"`)
	out := rewriteRespModel(stale, "member-x")
	if top, _, _ := decodeModelFields(t, out); top != "member-x" {
		t.Errorf("marker-only deep stale body lost its attribution: %q", brief(string(out)))
	}
	if want := string(rewriteRespModelMap(stale, "member-x")); string(out) != want {
		t.Errorf("marker-only deep refusal changed shape vs the plain map round-trip:\n got  %s\n want %s", brief(string(out)), brief(want))
	}
}

// The cost side of the reconciliation, pinned rather than argued: a deep body
// whose escape sits in CONTENT rather than a stamped key is re-encoded on the
// refusal path. That is the documented trade — a false positive costs the
// slower correct path, never a wrong attribution (#183's rule) — and the
// re-encode keeps every nested value verbatim (RawMessage), so the content
// survives byte-for-byte inside the new framing.
func TestDepthBandEscapeInContentCostsOnlyTheSlowPath(t *testing.T) {
	// \u006b is "k" — inside the probe's band, outside every letter of "model":
	// the probe cannot tell it from a stamped key's escape, and must not have to.
	in := deepBandBody(`"model":"member-x","note":"o\u006bs"`)
	if !json.Valid(in) {
		t.Fatalf("test body is not valid JSON: %s", brief(string(in)))
	}
	out := rewriteRespModel(in, "member-x")
	if !json.Valid(out) {
		t.Fatalf("output is not JSON: %s", brief(string(out)))
	}
	if top, _, _ := decodeModelFields(t, out); top != "member-x" {
		t.Errorf("content escape changed the attribution: %q", brief(string(out)))
	}
	if !bytes.Contains(out, []byte(`"note":"o\u006bs"`)) {
		t.Errorf("content was not preserved verbatim through the forced re-encode: %s", brief(string(out)))
	}
}
