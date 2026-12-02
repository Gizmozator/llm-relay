// Unit pins for the #118 dialect helpers: the gpt-image usage shape and the
// image-count precedence (response data length > request n > 1).
package proxy

import (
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
			if got := ImageCount(EpImages, []byte(tc.req), []byte(tc.resp)); got != tc.want {
				t.Errorf("ImageCount(%q, %q) = %d, want %d", tc.req, tc.resp, got, tc.want)
			}
		})
	}
	// Defensive: any other endpoint answers 1 (the recording path only
	// calls this for EpImages).
	if got := ImageCount(EpChat, []byte(`{"n":9}`), []byte(`{"data":[1,2,3]}`)); got != 1 {
		t.Errorf("ImageCount on a non-image endpoint = %d, want 1", got)
	}
}
