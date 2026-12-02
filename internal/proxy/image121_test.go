// End-to-end tests for /v1/images/edits and /v1/images/variations (#121):
// the multipart upload rides the #120 plumbing unchanged (model resolved
// from the FORM FIELD, byte-surgical splice covering a SECOND file part —
// the mask — every other byte identical, original Content-Type forwarded),
// the #118 metering honesty extends (reply data length wins, the request-n
// fallback now reads the multipart FORM FIELD, price_image per image, no
// chars/4 estimate, an engine usage block always wins), and the gate claims
// {image} at the ENDPOINT level (#121 Decision 3): a text-only row answers
// 400 unsupported_modality with zero dials.
package proxy_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// editsBody hand-builds an edits/variations multipart body with a known
// layout: a `model` field, an `image` file part, an optional `mask` file
// part, then plain text fields (prompt, n, size, quality…). The public
// model name appears ONLY in the model field, so "received == original
// with the name replaced" is an exact byte-identity proof for every other
// byte — both file parts included.
func editsBody(boundary, modelField string, image, mask []byte, fields [][2]string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Disposition: form-data; name=\"model\"\r\n\r\n")
	b.WriteString(modelField + "\r\n")
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Disposition: form-data; name=\"image\"; filename=\"in.png\"\r\n")
	b.WriteString("Content-Type: image/png\r\n\r\n")
	b.Write(image)
	b.WriteString("\r\n")
	if mask != nil {
		fmt.Fprintf(&b, "--%s\r\n", boundary)
		b.WriteString("Content-Disposition: form-data; name=\"mask\"; filename=\"mask.png\"\r\n")
		b.WriteString("Content-Type: image/png\r\n\r\n")
		b.Write(mask)
		b.WriteString("\r\n")
	}
	for _, f := range fields {
		fmt.Fprintf(&b, "--%s\r\n", boundary)
		fmt.Fprintf(&b, "Content-Disposition: form-data; name=%q\r\n\r\n%s\r\n", f[0], f[1])
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

// maskBytes121 is a second hostile file payload (PNG magic + the wavBytes
// decoys in reverse order) so the two file parts are distinguishable by
// hash.
func maskBytes121(boundary string) []byte {
	src := wavBytes(boundary)
	rev := make([]byte, len(src))
	for i := range src {
		rev[i] = src[len(src)-1-i]
	}
	var b bytes.Buffer
	b.Write([]byte{0x89, 0x50, 0x4E, 0x47}) // "\x89PNG"
	b.Write(rev)
	return b.Bytes()
}

// multipartFileHashes parses the forwarded body as multipart (proving the
// engine can) and returns the SHA-256 of every FILE part keyed by form name.
func multipartFileHashes(t *testing.T, body []byte, boundary string) map[string]string {
	t.Helper()
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	out := map[string]string{}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("forwarded body does not parse as multipart: %v", err)
		}
		if p.FileName() == "" {
			continue
		}
		b, _ := io.ReadAll(p)
		sum := sha256.Sum256(b)
		out[p.FormName()] = hex.EncodeToString(sum[:])
	}
	return out
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// declareRowImage marks the harness model (row 1) image-input-capable —
// required for the gate to let edits/variations uploads through.
func declareRowImage(t *testing.T, h *harness) {
	t.Helper()
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{
		InputModalities: &[]string{"text", "image"}}); err != nil {
		t.Fatal(err)
	}
}

// image121Harness boots the relay against an upstream answering every
// request with the given raw JSON reply, declares the row image-capable and
// prices it at priceImage micro-units per image (token prices keep the
// harness defaults: in 100 / out 200 per 1M).
func image121Harness(t *testing.T, respBody string, priceImage int64) *harness {
	t.Helper()
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, respBody)
	}}
	h := newHarness(t, stub)
	declareRowImage(t, h)
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{PriceImage: ptr(priceImage)}); err != nil {
		t.Fatal(err)
	}
	return h
}

// postImageUpload posts an edits/variations upload (model=pub-model, image
// + optional mask file, prompt, and n when non-empty) to path.
func postImageUpload(t *testing.T, h *harness, path, n string) *http.Response {
	t.Helper()
	fields := [][2]string{{"prompt", "make it red"}}
	if n != "" {
		fields = append(fields, [2]string{"n", n})
	}
	body := editsBody("t121bnd", "pub-model", wavBytes("t121bnd"), maskBytes121("t121bnd"), fields)
	return h.postRaw(t, path, body, `multipart/form-data; boundary=t121bnd`)
}

// ---- splice / byte-identity ----------------------------------------------

// The core #121 byte-identity proof: an edits upload with TWO file parts
// (image + mask) reaches the engine as the ORIGINAL bytes with ONLY the
// model-field value spliced (renamed row: pub-model → up-id). Both file
// parts are hashed back at the upstream end; the forwarded Content-Type
// carries the client's boundary verbatim.
func TestImageEditsSpliceByteIdentityTwoFiles(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowImage(t, h)
	img, mask := wavBytes("t121bnd"), maskBytes121("t121bnd")
	orig := editsBody("t121bnd", "pub-model", img, mask, [][2]string{
		{"prompt", "a red fox"}, {"n", "2"}, {"size", "1024x1024"}, {"quality", "high"}})
	resp := h.postRaw(t, "/v1/images/edits", orig, `multipart/form-data; boundary=t121bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (model resolved from form field)", resp.StatusCode)
	}
	got := stub.body()
	want := bytes.Replace(orig, []byte("pub-model"), []byte("up-id"), 1)
	if !bytes.Equal(got, want) {
		t.Errorf("forwarded body is not the original with only the model value spliced (%d vs %d bytes)", len(got), len(want))
	}
	hashes := multipartFileHashes(t, got, "t121bnd")
	if hashes["image"] != shaHex(img) {
		t.Errorf("image part bytes changed upstream")
	}
	if hashes["mask"] != shaHex(mask) {
		t.Errorf("mask part bytes changed upstream")
	}
	if stub.ct() != `multipart/form-data; boundary=t121bnd` {
		t.Errorf("forwarded Content-Type = %q, want the client's original", stub.ct())
	}
}

// Variations: single image file + n + size, same splice law.
func TestImageVariationsSpliceByteIdentity(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowImage(t, h)
	img := wavBytes("t121bnd")
	orig := editsBody("t121bnd", "pub-model", img, nil, [][2]string{{"n", "2"}, {"size", "512x512"}})
	resp := h.postRaw(t, "/v1/images/variations", orig, `multipart/form-data; boundary=t121bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	want := bytes.Replace(orig, []byte("pub-model"), []byte("up-id"), 1)
	if !bytes.Equal(stub.body(), want) {
		t.Errorf("forwarded body is not the original with only the model value spliced (%d vs %d bytes)", len(stub.body()), len(want))
	}
	hashes := multipartFileHashes(t, stub.body(), "t121bnd")
	if hashes["image"] != shaHex(img) {
		t.Errorf("image part bytes changed upstream")
	}
}

// ---- metering matrix -------------------------------------------------------

// Reply byte-faithful + images from the reply data length + priced via
// price_image + no-estimate rule (0 tokens, estimated=false) — pinned per
// endpoint. The form asks n=3 but only 2 came back: the reply wins.
func TestImageEditsVariationsMeterDataLength(t *testing.T) {
	upstream := `{"created":1700000000,"data":[{"b64_json":"aQ=="},{"b64_json":"aQ=="}]}`
	cases := []struct{ path, endpoint string }{
		{"/v1/images/edits", "image_edits"},
		{"/v1/images/variations", "image_variations"},
	}
	for _, tc := range cases {
		t.Run(tc.endpoint, func(t *testing.T) {
			h := image121Harness(t, upstream, 5000)
			resp := postImageUpload(t, h, tc.path, "3")
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(got) != upstream {
				t.Errorf("reply not byte-faithful:\n got %q\nwant %q", got, upstream)
			}
			row := h.usageRow(t)
			if row.Endpoint != tc.endpoint || row.Status != 200 {
				t.Fatalf("endpoint/status = %s/%d", row.Endpoint, row.Status)
			}
			if row.Images != 2 {
				t.Errorf("images = %d, want 2 (data length beats form-field n)", row.Images)
			}
			if row.Prompt != 0 || row.Completion != 0 {
				t.Errorf("tokens = %d/%d, want 0/0 (no estimate for image replies)", row.Prompt, row.Completion)
			}
			if row.Estimated {
				t.Error("estimated must stay false: an image reply without usage is a real 0-token event")
			}
			if row.CostMicro != 10000 {
				t.Errorf("cost = %d, want 10000 (2×5000 via price_image)", row.CostMicro)
			}
		})
	}
}

// A gpt-image style usage block wins over the no-estimate rule (tokens
// recorded, not estimated); the image count still comes from the data
// length. Cost = images×price_image + token cost (41000×100/1e6 = 4).
func TestImageEditsUsageBlockWins(t *testing.T) {
	upstream := `{"created":1,"data":[{"b64_json":"aGVsbG8="}],` +
		`"usage":{"input_tokens":41000,"output_tokens":0,"total_tokens":41000}}`
	h := image121Harness(t, upstream, 40000)
	resp := postImageUpload(t, h, "/v1/images/edits", "")
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 41000 || row.Completion != 0 {
		t.Errorf("tokens = %d/%d, want 41000/0 (usage block must win)", row.Prompt, row.Completion)
	}
	if row.Estimated {
		t.Error("reported usage must not be flagged estimated")
	}
	if row.Images != 1 {
		t.Errorf("images = %d, want 1", row.Images)
	}
	if row.CostMicro != 40004 {
		t.Errorf("cost = %d, want 40004 (1×40000 + 41000×100/1e6)", row.CostMicro)
	}
}

// The #121 Decision-2 delta: a reply WITHOUT a data array falls back to the
// FORM FIELD n — the JSON-only fallback would silently bill 1 here.
func TestImageEditsNFallbackFromFormField(t *testing.T) {
	h := image121Harness(t, `{"created":1}`, 1000)
	resp := postImageUpload(t, h, "/v1/images/edits", "3")
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Images != 3 {
		t.Errorf("images = %d, want 3 (form-field n fallback)", row.Images)
	}
	if row.CostMicro != 3000 {
		t.Errorf("cost = %d, want 3000 (3×1000)", row.CostMicro)
	}
}

// Hostile form-field n (negative, non-numeric) and an absent n all land on
// the default 1 — same rules as the JSON path.
func TestImageEditsHostileNFloorsToOne(t *testing.T) {
	for _, n := range []string{"-4", "three", "0", ""} {
		name := "n=" + n
		if n == "" {
			name = "n absent"
		}
		t.Run(name, func(t *testing.T) {
			h := image121Harness(t, `{"created":1}`, 100)
			resp := postImageUpload(t, h, "/v1/images/edits", n)
			resp.Body.Close()
			row := h.usageRow(t)
			if row.Images != 1 {
				t.Errorf("images = %d, want 1", row.Images)
			}
		})
	}
}

// An upstream that STREAMS at an image request is broken or hostile — the
// #118 no-estimate rule extends to the new endpoints on the stream side:
// 0 tokens (the SSE text stats never run), image count from the form-field
// n (the data length of a stream is unknowable).
func TestImageEditsStreamNoEstimatorLie(t *testing.T) {
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		io.WriteString(w, "data: "+strings.Repeat("A", 4000)+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
	}}
	h := newHarness(t, stub)
	declareRowImage(t, h)
	resp := postImageUpload(t, h, "/v1/images/edits", "2")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Images != 2 {
		t.Errorf("images = %d, want 2 (form-field n on the stream path)", row.Images)
	}
	if row.Prompt != 0 || row.Completion != 0 {
		t.Errorf("tokens = %d/%d, want 0/0 (no SSE-text estimate for image endpoints)", row.Prompt, row.Completion)
	}
	if row.Estimated {
		t.Error("estimated must stay false (no-estimate rule, same as #118 stream side)")
	}
}

// ---- gate matrix (Decision 3) --------------------------------------------

// An upload to an image endpoint claims image at the ENDPOINT level: a
// text-only row gets the 400 unsupported_modality with ZERO dials; once
// image is declared the same request passes.
func TestImageEditsGateEndpointClaim(t *testing.T) {
	for _, path := range []string{"/v1/images/edits", "/v1/images/variations"} {
		t.Run(path+"_text_row_refused", func(t *testing.T) {
			stub := jsonAudioUpstream()
			g := newGateHarnessWith(t, stub) // default text/text
			body := editsBody("t121bnd", "pub-model", wavBytes("t121bnd"), nil, [][2]string{{"prompt", "x"}})
			resp := g.h.postRaw(t, path, body, `multipart/form-data; boundary=t121bnd`)
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 400 || !strings.Contains(string(raw), "unsupported_modality") {
				t.Fatalf("status = %d body = %s, want 400 unsupported_modality", resp.StatusCode, raw)
			}
			if g.cnt.n.Load() != 0 {
				t.Errorf("refused upload dialed %d times, want 0", g.cnt.n.Load())
			}
			if stub.count() != 0 {
				t.Errorf("stub dialed %d times, want 0", stub.count())
			}
		})
		t.Run(path+"_image_row_passes", func(t *testing.T) {
			stub := jsonAudioUpstream()
			g := newGateHarnessWith(t, stub)
			g.setModalities(t, []string{"text", "image"}, nil)
			body := editsBody("t121bnd", "pub-model", wavBytes("t121bnd"), nil, [][2]string{{"prompt", "x"}})
			resp := g.h.postRaw(t, path, body, `multipart/form-data; boundary=t121bnd`)
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if g.cnt.n.Load() != 1 {
				t.Errorf("declared image dialed %d times, want 1", g.cnt.n.Load())
			}
		})
	}
}
