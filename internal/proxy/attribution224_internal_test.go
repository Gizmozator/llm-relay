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
				top, msg, _ := decodeModelFields(t, []byte(payload))
				got := top
				if tc.nested == "message" {
					got = msg
				}
				if got != "member-x" {
					t.Errorf("attribution at %q = %q, want %q (%s)", wantPath, got, "member-x", brief(payload))
				}
			}
		})
	}
}
