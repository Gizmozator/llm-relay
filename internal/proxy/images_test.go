// End-to-end tests for the /v1/images/generations passthrough (#118):
// byte-faithful reply, honest metering (image count from the reply's data
// length with request-n fallback), and the no-estimate rule — an image
// reply without a usage block is a real 0-token billable image event.
package proxy_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// imageHarness boots the relay against an upstream that answers
// /v1/images/generations with the given raw body, and prices the model at
// priceImage micro-units per image (token prices keep the harness
// defaults: in 100 / out 200 per 1M).
func imageHarness(t *testing.T, respBody string, priceImage int64) *harness {
	t.Helper()
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, respBody)
	}))
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{PriceImage: ptr(priceImage)}); err != nil {
		t.Fatal(err)
	}
	return h
}

// The gpt-image-1 shape: data + a usage block. The reply must pass through
// byte-for-byte and the row must carry images=1, the reported tokens, and
// cost = images×price_image + token costs.
func TestImageGenerationPassthroughAndMetering(t *testing.T) {
	upstream := `{"created":1700000000,"data":[{"b64_json":"aGVsbG8=","revised_prompt":"a red fox"}],` +
		`"usage":{"input_tokens":41000,"output_tokens":0,"total_tokens":41000}}`
	h := imageHarness(t, upstream, 40000)

	resp := h.post(t, "/v1/images/generations", `{"model":"pub-model","prompt":"a red fox","n":1}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	got := make([]byte, 0, len(upstream))
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			break
		}
	}
	resp.Body.Close()
	if string(got) != upstream {
		t.Errorf("reply not byte-faithful:\n got %q\nwant %q", got, upstream)
	}

	row := h.usageRow(t)
	if row.Endpoint != "images" || row.Status != 200 {
		t.Errorf("endpoint/status: %s %d", row.Endpoint, row.Status)
	}
	if row.Images != 1 {
		t.Errorf("images = %d, want 1", row.Images)
	}
	if row.Prompt != 41000 || row.Completion != 0 {
		t.Errorf("tokens: prompt=%d completion=%d, want 41000/0", row.Prompt, row.Completion)
	}
	if row.Estimated {
		t.Error("usage was reported: row must not be flagged estimated")
	}
	// cost: images 1×40000 = 40000; in = 41000×100/1e6 = 4.1 → 4
	// (round-half-up); out 0 → total 40004.
	if row.CostMicro != 40004 {
		t.Errorf("cost = %d, want 40004 (1×40000 + 41000×100/1e6)", row.CostMicro)
	}
}

// A multi-MB b64 reply must arrive intact (no truncation): the proxy buffers
// the whole body under the 64 MiB cap and copies it verbatim.
func TestImageGenerationLargeB64Passthrough(t *testing.T) {
	big := strings.Repeat("A", 6<<20) // 6 MiB of b64 payload
	upstream := fmt.Sprintf(`{"created":1,"data":[{"b64_json":%q}]}`, big)
	h := imageHarness(t, upstream, 1000)

	resp := h.post(t, "/v1/images/generations", `{"model":"pub-model","prompt":"poster"}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	sum := sha256.New()
	buf := make([]byte, 64<<10)
	var n int
	for {
		read, err := resp.Body.Read(buf)
		sum.Write(buf[:read])
		n += read
		if err != nil {
			break
		}
	}
	want := sha256.Sum256([]byte(upstream))
	if got := hex.EncodeToString(sum.Sum(nil)); got != hex.EncodeToString(want[:]) {
		t.Errorf("6 MiB reply hash mismatch (bytes=%d): truncation or rewrite", n)
	}
	if n != len(upstream) {
		t.Errorf("bytes = %d, want %d", n, len(upstream))
	}
	row := h.usageRow(t)
	if row.Images != 1 {
		t.Errorf("images = %d, want 1", row.Images)
	}
}

// n=3 with a data array of 3 → images=3, billed 3×price_image.
func TestImageGenerationCountFromDataLength(t *testing.T) {
	upstream := `{"created":1,"data":[{"b64_json":"aQ=="},{"b64_json":"aQ=="},{"b64_json":"aQ=="}]}`
	h := imageHarness(t, upstream, 5000)
	resp := h.post(t, "/v1/images/generations", `{"model":"pub-model","prompt":"three","n":3}`, nil)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Images != 3 {
		t.Errorf("images = %d, want 3", row.Images)
	}
	if row.CostMicro != 15000 {
		t.Errorf("cost = %d, want 15000 (3×5000)", row.CostMicro)
	}
}

// The reply is what the client got: a PARTIAL reply (n=3 asked, 2 came back)
// meters 2, not the requested 3.
func TestImageGenerationPartialReplyMetersDataLength(t *testing.T) {
	upstream := `{"created":1,"data":[{"b64_json":"aQ=="},{"b64_json":"aQ=="}]}`
	h := imageHarness(t, upstream, 5000)
	resp := h.post(t, "/v1/images/generations", `{"model":"pub-model","prompt":"two","n":3}`, nil)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Images != 2 {
		t.Errorf("images = %d, want 2 (data length beats request n)", row.Images)
	}
}

// Malformed or absent data falls back to the request n; no n defaults to 1.
func TestImageGenerationCountFallbackToRequestN(t *testing.T) {
	cases := []struct {
		name string
		body string // upstream reply
		req  string // request body
		want int64
	}{
		{"data not an array", `{"created":1,"data":"broken"}`, `{"model":"pub-model","prompt":"x","n":2}`, 2},
		{"data empty array", `{"created":1,"data":[]}`, `{"model":"pub-model","prompt":"x","n":5}`, 5},
		{"no data no n", `{"created":1}`, `{"model":"pub-model","prompt":"x"}`, 1},
		{"hostile n", `{"created":1}`, `{"model":"pub-model","prompt":"x","n":-4}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := imageHarness(t, tc.body, 100)
			resp := h.post(t, "/v1/images/generations", tc.req, nil)
			resp.Body.Close()
			row := h.usageRow(t)
			if row.Images != tc.want {
				t.Errorf("images = %d, want %d", row.Images, tc.want)
			}
		})
	}
}

// DALL-E 3 shape: no usage block at all. The row meters 0 tokens with
// estimated=false (NO chars/4 estimate — decision #118-3) and still records
// the image; the cost is the image line alone.
func TestImageGenerationNoUsageNoEstimate(t *testing.T) {
	upstream := `{"created":1700000000,"data":[{"b64_json":"aGVsbG8="}]}`
	h := imageHarness(t, upstream, 40000)
	resp := h.post(t, "/v1/images/generations",
		`{"model":"pub-model","prompt":"a very long prompt that the chars/4 estimate would happily bill","n":1}`, nil)
	resp.Body.Close()

	row := h.usageRow(t)
	if row.Prompt != 0 || row.Completion != 0 {
		t.Errorf("tokens = %d/%d, want 0/0 (no estimate for images)", row.Prompt, row.Completion)
	}
	if row.Estimated {
		t.Error("estimated must stay false: an image reply without usage is a real 0-token event")
	}
	if row.Images != 1 {
		t.Errorf("images = %d, want 1", row.Images)
	}
	if row.CostMicro != 40000 {
		t.Errorf("cost = %d, want 40000 (image line alone)", row.CostMicro)
	}
}
