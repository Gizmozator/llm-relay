// Unit pins for the #118 dialect helpers: the gpt-image usage shape and the
// image-count precedence (response data length > request n > 1), plus the
// #121 multipart-aware n fallback (form-field read, boundary="" keeps the
// JSON path byte-for-byte).
package proxy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestExtractUsageImages(t *testing.T) {
	tok, ok := ExtractUsage(EpImages, []byte(
		`{"data":[],"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}`))
	if !ok || tok.Prompt != 100 || tok.Completion != 50 {
		t.Errorf("gpt-image usage: %+v ok=%v", tok, ok)
	}
	// No usage block at all (DALL-E 3): not authoritative.
	if _, ok := ExtractUsage(EpImages, []byte(`{"created":1,"data":[{"b64_json":"x"}]}`)); ok {
		t.Error("missing usage must be ok=false")
	}
	// An all-zero usage block is "no usage reported" (same rule as chat).
	if _, ok := ExtractUsage(EpImages, []byte(`{"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`)); ok {
		t.Error("all-zero usage must be ok=false")
	}
	// Any negative field poisons the block.
	if _, ok := ExtractUsage(EpImages, []byte(`{"usage":{"input_tokens":-5,"output_tokens":50}}`)); ok {
		t.Error("negative input must be ok=false")
	}
	if _, ok := ExtractUsage(EpImages, []byte(`{"usage":{"input_tokens":50,"output_tokens":-1}}`)); ok {
		t.Error("negative output must be ok=false")
	}
	if _, ok := ExtractUsage(EpImages, []byte(`{"usage":{"input_tokens":50,"output_tokens":1,"total_tokens":-9}}`)); ok {
		t.Error("negative total must be ok=false")
	}
}

func TestImageCount(t *testing.T) {
	cases := []struct {
		name string
		req  string
		resp string
		want int64
	}{
		{"data length wins", `{"n":1}`, `{"data":[{"b64_json":"a"},{"url":"u"}]}`, 2},
		{"data length beats n", `{"n":5}`, `{"data":[{"b64_json":"a"}]}`, 1},
		{"empty data falls to n", `{"n":3}`, `{"data":[]}`, 3},
		{"malformed data falls to n", `{"n":3}`, `{"data":"broken"}`, 3},
		{"unparseable reply falls to n", `{"n":4}`, `not json`, 4},
		{"no n defaults to 1", `{"prompt":"x"}`, `{"created":1}`, 1},
		{"null n defaults to 1", `{"n":null}`, `{}`, 1},
		{"string n is not a count", `{"n":"3"}`, `{}`, 1},
		{"negative n floors to 1", `{"n":-2}`, `{}`, 1},
		{"zero n floors to 1", `{"n":0}`, `{}`, 1},
		{"huge n rides through", `{"n":64}`, `{}`, 64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ImageCount(EpImages, []byte(tc.req), []byte(tc.resp), ""); got != tc.want {
				t.Errorf("ImageCount(%q, %q) = %d, want %d", tc.req, tc.resp, got, tc.want)
			}
		})
	}
	// Defensive: any other endpoint answers 1 (the recording path only
	// calls this for EpImages).
	if got := ImageCount(EpChat, []byte(`{"n":9}`), []byte(`{"data":[1,2,3]}`), ""); got != 1 {
		t.Errorf("ImageCount on a non-image endpoint = %d, want 1", got)
	}
}

// mpForm121 builds a multipart body (boundary "bnd") from non-file fields
// plus one file part — enough shape for the form-field `n` read.
func mpForm121(fields [][2]string) []byte {
	var b bytes.Buffer
	for _, f := range fields {
		fmt.Fprintf(&b, "--bnd\r\nContent-Disposition: form-data; name=%q\r\n\r\n%s\r\n", f[0], f[1])
	}
	b.WriteString("--bnd\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\nPNGDATA\r\n")
	b.WriteString("--bnd--\r\n")
	return b.Bytes()
}

// The #121 matrix: reply data length wins on BOTH new endpoints; no/empty
// data falls back to the FORM FIELD n; hostile n (negative, string, zero,
// empty, oversized, absent) and a broken body floor to 1; a FILE part named
// "n" is not the form field; boundary="" keeps the JSON path on the new
// endpoints too.
func TestImageCountMultipart(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		req      []byte
		resp     string
		want     int64
	}{
		{"data wins edits", EpImageEdits, mpForm121([][2]string{{"n", "5"}}), `{"data":[{"b64_json":"a"},{"url":"u"}]}`, 2},
		{"data wins variations", EpImageVariations, mpForm121([][2]string{{"n", "5"}}), `{"data":[{"b64_json":"a"}]}`, 1},
		{"form n fallback edits", EpImageEdits, mpForm121([][2]string{{"n", "3"}}), `{"created":1}`, 3},
		{"form n fallback variations", EpImageVariations, mpForm121([][2]string{{"n", "3"}}), `{}`, 3},
		// Reviewer gap (#121): duplicate DIFFERING fields resolve to the
		// FIRST (same first-match law as the model peek — #120's ambiguity
		// pin used identical values, so it could not tell first from last).
		{"duplicate n fields first wins", EpImageEdits, mpForm121([][2]string{{"n", "3"}, {"n", "5"}}), `{}`, 3},
		{"empty data falls to form n", EpImageEdits, mpForm121([][2]string{{"n", "4"}}), `{"data":[]}`, 4},
		{"negative n floors to 1", EpImageEdits, mpForm121([][2]string{{"n", "-4"}}), `{}`, 1},
		{"string n floors to 1", EpImageEdits, mpForm121([][2]string{{"n", "three"}}), `{}`, 1},
		{"zero n floors to 1", EpImageEdits, mpForm121([][2]string{{"n", "0"}}), `{}`, 1},
		{"empty n floors to 1", EpImageEdits, mpForm121([][2]string{{"n", ""}}), `{}`, 1},
		{"absent n defaults to 1", EpImageEdits, mpForm121([][2]string{{"prompt", "x"}}), `{}`, 1},
		{"huge n rides through", EpImageEdits, mpForm121([][2]string{{"n", "64"}}), `{}`, 64},
		{"oversized n floors to 1", EpImageEdits, mpForm121([][2]string{{"n", strings.Repeat("9", 30)}}), `{}`, 1},
		{"file part named n is not the field", EpImageEdits,
			[]byte("--bnd\r\nContent-Disposition: form-data; name=\"n\"; filename=\"n\"\r\n\r\n9\r\n--bnd--\r\n"), `{}`, 1},
		{"broken body floors to 1", EpImageEdits, []byte("this is not multipart"), `{}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ImageCount(tc.endpoint, tc.req, []byte(tc.resp), "bnd"); got != tc.want {
				t.Errorf("ImageCount(%s, boundary=bnd) = %d, want %d", tc.endpoint, got, tc.want)
			}
		})
	}
	// boundary="" on the new endpoints keeps the JSON path unchanged.
	if got := ImageCount(EpImageEdits, []byte(`{"n":3}`), []byte(`{}`), ""); got != 3 {
		t.Errorf("JSON-path n on edits = %d, want 3", got)
	}
	if got := ImageCount(EpImageVariations, []byte(`{"n":"3"}`), []byte(`{}`), ""); got != 1 {
		t.Errorf("JSON-path hostile n on variations = %d, want 1", got)
	}
	// A non-image endpoint answers 1 even with a boundary.
	if got := ImageCount(EpChat, mpForm121([][2]string{{"n", "9"}}), []byte(`{"data":[1]}`), "bnd"); got != 1 {
		t.Errorf("ImageCount(chat, boundary) = %d, want 1", got)
	}
}

// The #121 endpoints read the same gpt-image usage shape as generations.
func TestExtractUsageImageEndpoints(t *testing.T) {
	for _, ep := range []string{EpImageEdits, EpImageVariations} {
		tok, ok := ExtractUsage(ep, []byte(
			`{"data":[],"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}`))
		if !ok || tok.Prompt != 100 || tok.Completion != 50 {
			t.Errorf("%s gpt-image usage: %+v ok=%v", ep, tok, ok)
		}
		if _, ok := ExtractUsage(ep, []byte(`{"created":1,"data":[{"b64_json":"x"}]}`)); ok {
			t.Errorf("%s: missing usage must be ok=false", ep)
		}
	}
}
