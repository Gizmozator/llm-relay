// End-to-end tests for the three OpenAI audio endpoints (#120): the
// form-aware peek (model resolved from the multipart FORM FIELD), the
// byte-surgical model splice (file parts byte-identical upstream, only the
// model value changes, ambiguous structures forward untouched), the
// per-direction metering honesty (speech bills the input text and never
// runs the text estimator over binary bytes; STT bills the reply's text
// field; an engine usage block always wins), the endpoint-level audio claim
// in the #119 gate (zero-dial refusal), and byte-faithful binary replies.
package proxy_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// audioStub records the raw body and Content-Type of every request that
// reaches it (the splice byte-identity proof reads these back) and answers
// per its resp function. The dial count doubles as the gate's zero-dial
// proof.
type audioStub struct {
	dials  atomic.Int64
	mu     sync.Mutex
	last   []byte
	lastCT string
	resp   func(w http.ResponseWriter, path string)
}

func (s *audioStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.dials.Add(1)
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.last = body
	s.lastCT = r.Header.Get("Content-Type")
	s.mu.Unlock()
	if s.resp != nil {
		s.resp(w, r.URL.Path)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"text":"ok"}`)
}

func (s *audioStub) count() int64 { return s.dials.Load() }

func (s *audioStub) body() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *audioStub) ct() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCT
}

// jsonAudioUpstream answers any request with a minimal STT-shaped JSON
// reply (used where the reply shape is irrelevant and only the request
// plumbing matters).
func jsonAudioUpstream() *audioStub {
	return &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"text":"ok"}`)
	}}
}

// postRaw sends raw bytes with an explicit Content-Type (harness.post
// always pins application/json, which multipart uploads must not use).
func (h *harness) postRaw(t *testing.T, path string, body []byte, contentType string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// multipartBody hand-builds a multipart body with a known layout: a
// `model` field, a binary `file` part (with decoy boundary text inside),
// and the closing delimiter. The public model name appears ONLY in the
// model field, so "received == original with the name replaced" is an exact
// byte-identity proof for every other byte.
func multipartBody(boundary, modelField string, fileBytes []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Disposition: form-data; name=\"model\"\r\n\r\n")
	b.WriteString(modelField + "\r\n")
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n")
	b.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	b.Write(fileBytes)
	b.WriteString("\r\n")
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

// wavBytes is hostile-ish file content: NULs, high bytes, and TWO decoy
// boundary strings that must not be mistaken for delimiter lines — one is
// preceded by a line break but not followed by one, one is followed by a
// closing-looking "--" but not preceded by one.
func wavBytes(boundary string) []byte {
	fake := []byte("--" + boundary)
	var b bytes.Buffer
	b.Write([]byte{0x52, 0x49, 0x46, 0x46}) // "RIFF"
	b.Write([]byte{0x00, 0xFF, 0x01, 0xFE})
	b.Write([]byte{0x0A})   // a line break...
	b.Write(fake)           // ...immediately followed by the boundary text...
	b.Write([]byte("junk")) // ...but NOT by a line break or the closing "--"
	b.Write([]byte{0x00})
	b.Write(fake)
	b.Write([]byte("--x\r\n")) // closing-shaped, but preceded by NUL
	b.Write([]byte{0x00, 0x7F, 0x80, 0xFF})
	return b.Bytes()
}

// declareRowAudio marks the harness model (row 1) audio-capable.
func declareRowAudio(t *testing.T, h *harness) {
	t.Helper()
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{
		InputModalities: &[]string{"text", "audio"}}); err != nil {
		t.Fatal(err)
	}
}

// postAudio posts a minimal multipart upload (model=pub-model) to path.
func postAudio(t *testing.T, h *harness, path string) *http.Response {
	t.Helper()
	body := multipartBody("t120bnd", "pub-model", wavBytes("t120bnd"))
	return h.postRaw(t, path, body, `multipart/form-data; boundary=t120bnd`)
}

// assertMultipartFields parses the forwarded body as multipart (proving
// the engine can) and pins the model field value and the file part bytes.
func assertMultipartFields(t *testing.T, body []byte, boundary, wantModel string, wantFile []byte) {
	t.Helper()
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	var gotModel string
	var gotFile []byte
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("forwarded body does not parse as multipart: %v", err)
		}
		switch {
		case p.FormName() == "model" && p.FileName() == "":
			b, _ := io.ReadAll(p)
			gotModel = string(b)
		case p.FormName() == "file":
			gotFile, _ = io.ReadAll(p)
		}
	}
	if gotModel != wantModel {
		t.Errorf("upstream model field = %q, want %q", gotModel, wantModel)
	}
	gotSum := sha256.Sum256(gotFile)
	wantSum := sha256.Sum256(wantFile)
	if hex.EncodeToString(gotSum[:]) != hex.EncodeToString(wantSum[:]) {
		t.Errorf("file part bytes changed: got %d B, want %d B (hash mismatch)", len(gotFile), len(wantFile))
	}
}

// ---- peek matrix ---------------------------------------------------------

// multipart with a model field: the peek resolves it (the JSON peek would
// have answered 400) and the request rides the normal pipeline.
func TestAudioPeekMultipartResolvesModel(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowAudio(t, h)
	resp := postAudio(t, h, "/v1/audio/transcriptions")
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (model resolved from form field)", resp.StatusCode)
	}
}

// multipart without a model field → the same 400 envelope as the JSON peek
// failure, zero dials.
func TestAudioPeekMissingModel(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	var b bytes.Buffer
	fmt.Fprintf(&b, "--t120bnd\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\nxx\r\n--t120bnd--\r\n")
	resp := h.postRaw(t, "/v1/audio/transcriptions", b.Bytes(), `multipart/form-data; boundary=t120bnd`)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(raw), "missing or invalid 'model' field") {
		t.Fatalf("status = %d body = %s, want 400 missing-or-invalid-model", resp.StatusCode, raw)
	}
	if stub.count() != 0 {
		t.Errorf("refused upload dialed %d times, want 0", stub.count())
	}
}

// structurally broken multipart (valid-looking boundary, garbage body) →
// the same 400 envelope, zero dials.
func TestAudioPeekMalformedMultipart(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	resp := h.postRaw(t, "/v1/audio/transcriptions", []byte("this is not multipart at all"),
		`multipart/form-data; boundary=t120bnd`)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(raw), "missing or invalid 'model' field") {
		t.Fatalf("status = %d body = %s, want 400 missing-or-invalid-model", resp.StatusCode, raw)
	}
	if stub.count() != 0 {
		t.Errorf("malformed upload dialed %d times, want 0", stub.count())
	}
}

// speech is plain JSON: the JSON peek is unchanged for it, and the
// upstream request keeps the hardcoded application/json Content-Type.
func TestAudioPeekSpeechJSONUnchanged(t *testing.T) {
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write([]byte{0xFF, 0xFB, 0x90})
	}}
	h := newHarness(t, stub)
	resp := h.post(t, "/v1/audio/speech", `{"model":"pub-model","input":"hello","voice":"alloy"}`, nil)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(stub.ct(), "application/json") {
		t.Errorf("speech forwarded Content-Type %q, want application/json", stub.ct())
	}
}

// ---- splice matrix -------------------------------------------------------

// The core byte-identity proof: the upstream receives the ORIGINAL bytes
// with ONLY the model-field value replaced (renamed row: pub-model →
// up-id). Everything else — boundaries, part headers, the binary file part
// with its decoy boundary text — is byte-identical, and the forwarded
// Content-Type carries the client's boundary verbatim.
func TestAudioSpliceByteIdentityRenamedRow(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowAudio(t, h)
	orig := multipartBody("t120bnd", "pub-model", wavBytes("t120bnd"))
	resp := h.postRaw(t, "/v1/audio/transcriptions", orig, `multipart/form-data; boundary=t120bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	got := stub.body()
	want := bytes.Replace(orig, []byte("pub-model"), []byte("up-id"), 1)
	if !bytes.Equal(got, want) {
		t.Errorf("forwarded body is not the original with only the model value spliced (%d vs %d bytes)", len(got), len(want))
	}
	// The engine can parse the result: model field = upstream name, file
	// part bytes hash back to exactly what the client sent.
	assertMultipartFields(t, got, "t120bnd", "up-id", wavBytes("t120bnd"))
	// The boundary lives in the Content-Type — it must ride verbatim.
	if stub.ct() != `multipart/form-data; boundary=t120bnd` {
		t.Errorf("forwarded Content-Type = %q, want the client's original", stub.ct())
	}
}

// A group member gets the MEMBER's upstream name (forwarding the client's
// public group name verbatim would silently break group routing — the
// rejected alternative in Decision 1).
func TestAudioSpliceGroupMember(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	member, err := store.CreateModel(h.db, 1, "member-up", "member-pub")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(h.db, member.ID, store.ModelPatch{
		InputModalities: &[]string{"text", "audio"}}); err != nil {
		t.Fatal(err)
	}
	grp, err := store.CreateGroup(h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, grp.ID, nil, ptrTrue(),
		[]store.GroupMemberInput{{ModelID: member.ID, Position: 0}}); err != nil {
		t.Fatal(err)
	}
	orig := multipartBody("t120bnd", "pool", wavBytes("t120bnd"))
	resp := h.postRaw(t, "/v1/audio/transcriptions", orig, `multipart/form-data; boundary=t120bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	assertMultipartFields(t, stub.body(), "t120bnd", "member-up", wavBytes("t120bnd"))
}

// Ambiguous structure (two model fields): the peek resolves the first, the
// splice refuses to guess and forwards the ORIGINAL bytes untouched — the
// engine gets exactly what the client sent (Decision 1's honest fallback).
func TestAudioSpliceAmbiguousForwardsOriginal(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowAudio(t, h)
	var b bytes.Buffer
	fmt.Fprintf(&b, "--t120bnd\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npub-model\r\n")
	fmt.Fprintf(&b, "--t120bnd\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npub-model\r\n")
	fmt.Fprintf(&b, "--t120bnd--\r\n")
	orig := b.Bytes()
	resp := h.postRaw(t, "/v1/audio/transcriptions", orig, `multipart/form-data; boundary=t120bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (the engine sorts out the duplicate)", resp.StatusCode)
	}
	if !bytes.Equal(stub.body(), orig) {
		t.Errorf("ambiguous multipart was rewritten, want the original bytes forwarded")
	}
}

// ---- metering matrix -----------------------------------------------------

// Decision 4: an engine usage block wins over the per-endpoint rules —
// pinned for all three endpoints.
func TestAudioUsageBlockWins(t *testing.T) {
	cases := []struct {
		path string
		resp string
		p, c int64
	}{
		{"/v1/audio/speech", `{"usage":{"prompt_tokens":123,"completion_tokens":45}}`, 123, 45},
		{"/v1/audio/transcriptions", `{"text":"hi","usage":{"prompt_tokens":7,"completion_tokens":9}}`, 7, 9},
		{"/v1/audio/translations", `{"text":"hi","usage":{"prompt_tokens":7,"completion_tokens":9}}`, 7, 9},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.resp)
			}}
			h := newHarness(t, stub)
			declareRowAudio(t, h)
			var resp *http.Response
			if tc.path == "/v1/audio/speech" {
				resp = h.post(t, tc.path, `{"model":"pub-model","input":"hello","voice":"alloy"}`, nil)
			} else {
				resp = postAudio(t, h, tc.path)
			}
			resp.Body.Close()
			row := h.usageRow(t)
			if row.Prompt != tc.p || row.Completion != tc.c {
				t.Errorf("tokens = %d/%d, want %d/%d (usage block must win)", row.Prompt, row.Completion, tc.p, tc.c)
			}
			if row.Estimated {
				t.Error("reported usage must not be flagged estimated")
			}
		})
	}
}

// speech without usage: prompt = chars/4 of the request's `input` field
// (NOT the whole body), completion 0, estimated — and the binary reply must
// never reach the text estimator (if it had, completion would be >0 for
// these bytes). The reply itself is byte-faithful.
func TestAudioSpeechMeteringNoBinaryLie(t *testing.T) {
	binary := bytes.Repeat([]byte{0xFF, 0xFB, 0x90, 0x64}, 1000) // 4000 B of MP3-ish bytes
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(binary)
	}}
	h := newHarness(t, stub)
	input := strings.Repeat("a", 80) // 80 chars → 20 estimated prompt tokens
	body, _ := json.Marshal(map[string]string{"model": "pub-model", "input": input, "voice": "alloy"})
	resp := h.post(t, "/v1/audio/speech", string(body), nil)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, binary) {
		t.Errorf("binary reply not byte-faithful (%d vs %d bytes)", len(got), len(binary))
	}
	row := h.usageRow(t)
	if row.Endpoint != "speech" || row.Status != 200 {
		t.Fatalf("endpoint/status = %s/%d", row.Endpoint, row.Status)
	}
	if row.Prompt != 20 {
		t.Errorf("prompt = %d, want 20 (chars/4 of the input field only, not the whole body)", row.Prompt)
	}
	if row.Completion != 0 {
		t.Errorf("completion = %d, want 0 — the text estimator ran over binary bytes", row.Completion)
	}
	if !row.Estimated {
		t.Error("estimated must be true for the fallback")
	}
}

// transcriptions/translations without usage: the reply's `text` field is
// estimated as the completion, prompt 0 (duration is not measured).
func TestAudioSTTMeteringTextAsCompletion(t *testing.T) {
	for _, path := range []string{"/v1/audio/transcriptions", "/v1/audio/translations"} {
		t.Run(path, func(t *testing.T) {
			stub := &audioStub{resp: func(w http.ResponseWriter, p string) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"text":"hello world this is transcribed text","language":"en"}`)
			}}
			h := newHarness(t, stub)
			declareRowAudio(t, h)
			resp := postAudio(t, h, path)
			resp.Body.Close()
			row := h.usageRow(t)
			if row.Endpoint != strings.TrimPrefix(path, "/v1/audio/") {
				t.Errorf("endpoint = %s", row.Endpoint)
			}
			// 36 chars → 9 tokens (word floor 6 is lower).
			if row.Completion != 9 {
				t.Errorf("completion = %d, want 9 (chars/4 of the text field)", row.Completion)
			}
			if row.Prompt != 0 {
				t.Errorf("prompt = %d, want 0 (audio duration is not measured)", row.Prompt)
			}
			if !row.Estimated {
				t.Error("estimated must be true for the fallback")
			}
		})
	}
}

// An upstream that STREAMS at an audio request is broken or hostile — it
// still gets the per-endpoint rule (#118 discipline): speech bills the
// input text, completion 0; the SSE text stats never run.
func TestAudioSpeechStreamNoEstimatorLie(t *testing.T) {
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
	input := strings.Repeat("b", 40) // 40 chars → 10
	resp := h.post(t, "/v1/audio/speech", `{"model":"pub-model","input":"`+input+`"}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != 10 {
		t.Errorf("prompt = %d, want 10 (input-field estimate on the stream path too)", row.Prompt)
	}
	if row.Completion != 0 {
		t.Errorf("completion = %d, want 0 (no SSE-text estimate for audio)", row.Completion)
	}
	if !row.Estimated {
		t.Error("estimated must be true")
	}
}

// ---- gate matrix (Decision 5) --------------------------------------------

// An upload to an STT endpoint claims audio at the ENDPOINT level: a
// text-only row gets the same 400 unsupported_modality with ZERO dials;
// once audio is declared the same request passes. Speech claims nothing —
// its input is text and text is never blocked.
func TestAudioGateEndpointClaim(t *testing.T) {
	for _, path := range []string{"/v1/audio/transcriptions", "/v1/audio/translations"} {
		t.Run(path+"_text_row_refused", func(t *testing.T) {
			stub := jsonAudioUpstream()
			g := newGateHarnessWith(t, stub) // default text/text
			body := multipartBody("t120bnd", "pub-model", wavBytes("t120bnd"))
			resp := g.h.postRaw(t, path, body, `multipart/form-data; boundary=t120bnd`)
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
		t.Run(path+"_audio_row_passes", func(t *testing.T) {
			stub := jsonAudioUpstream()
			g := newGateHarnessWith(t, stub)
			g.setModalities(t, []string{"text", "audio"}, nil)
			body := multipartBody("t120bnd", "pub-model", wavBytes("t120bnd"))
			resp := g.h.postRaw(t, path, body, `multipart/form-data; boundary=t120bnd`)
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if g.cnt.n.Load() != 1 {
				t.Errorf("declared audio dialed %d times, want 1", g.cnt.n.Load())
			}
		})
	}
	t.Run("speech_text_row_passes", func(t *testing.T) {
		stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write([]byte{0xFF})
		}}
		g := newGateHarnessWith(t, stub) // text/text — speech claims nothing
		resp := g.h.post(t, "/v1/audio/speech", `{"model":"pub-model","input":"hi"}`, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("speech on a text row: status = %d, want 200 (text is never blocked)", resp.StatusCode)
		}
	})
}

// ---- binary reply + attribution ------------------------------------------

// A binary speech reply through an expose_members pool: the attribution
// rewrite (rewriteRespModel) must no-op on binary — the client gets the
// engine's bytes byte-for-byte, model field rewrite or not.
func TestAudioBinaryAttributionNoRewrite(t *testing.T) {
	binary := []byte{0xFF, 0xFB, 0x90, 0x00, 0x64, 0xFF}
	stub := &audioStub{resp: func(w http.ResponseWriter, path string) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(binary)
	}}
	h := newHarness(t, stub)
	grp, err := store.CreateGroup(h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, grp.ID, nil, ptrTrue(),
		[]store.GroupMemberInput{{ModelID: 1, Position: 0}}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	resp := h.post(t, "/v1/audio/speech", `{"model":"pool","input":"hi","voice":"alloy"}`, nil)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !bytes.Equal(got, binary) {
		t.Errorf("binary reply was rewritten by the attribution pass: got %v, want %v", got, binary)
	}
}

// Reviewer gap (a) (#120): the PRECEDED-BY-LF half of the delimiter rule,
// pinned on its own. The builder's wavBytes decoys are each defeated by at
// least one of the two rules; this shape is defeated ONLY by the
// preceded-by-LF check — a boundary string preceded by a non-LF byte but
// followed by a real CRLF, in front of a model-shaped header block. If the
// splice counted it as a delimiter, the fake part would read as a second
// model field, the splice would call the structure ambiguous and forward
// the ORIGINAL bytes — this pin demands the correct SPLICE instead.
func TestAudioSpliceDecoyPrecededByNonLF(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	declareRowAudio(t, h)
	var file bytes.Buffer
	file.Write([]byte{0x00, 0x41}) // NUL + 'A': NOT a line break
	file.WriteString("--t120bnd\r\n")
	file.WriteString("Content-Disposition: form-data; name=\"model\"\r\n\r\n")
	file.WriteString("decoy\r\n")
	file.Write([]byte{0xFF, 0xFE})
	orig := multipartBody("t120bnd", "pub-model", file.Bytes())
	resp := h.postRaw(t, "/v1/audio/transcriptions", orig, `multipart/form-data; boundary=t120bnd`)
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	want := bytes.Replace(orig, []byte("pub-model"), []byte("up-id"), 1)
	if !bytes.Equal(stub.body(), want) {
		t.Errorf("preceded-by-LF rule not enforced: forwarded body is not the correct splice "+
			"(got %d B, want %d B — ambiguous fallback means the decoy counted as a delimiter)",
			len(stub.body()), len(want))
	}
	assertMultipartFields(t, stub.body(), "t120bnd", "up-id", file.Bytes())
}

// Reviewer gap (g) (#120): the bounded model-field read. A model name
// longer than maxModelField (256 B) is in no catalog; the peek must refuse
// it with the standard 400 envelope and zero dials, not resolve or forward
// the garbage.
func TestAudioPeekModelFieldTooLong(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	body := multipartBody("t120bnd", strings.Repeat("m", 300), wavBytes("t120bnd"))
	resp := h.postRaw(t, "/v1/audio/transcriptions", body, `multipart/form-data; boundary=t120bnd`)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(raw), "missing or invalid 'model' field") {
		t.Fatalf("status = %d body = %s, want 400 missing-or-invalid-model", resp.StatusCode, raw)
	}
	if stub.count() != 0 {
		t.Errorf("oversized model field dialed %d times, want 0", stub.count())
	}
}

// ocr finding (#120): the fed refusal set and the mux's media routes are
// ONE set now (proxy.FedRefusedPaths, #122 fold of the old MediaPaths) —
// pinned in both directions so no endpoint can drift one side without a red
// test:
//  1. every FedRefusedPaths entry is actually routed by the mux (behavior);
//  2. every media/moderations generation route the mux's own table
//     registers is IN FedRefusedPaths (source pin on features.go).
//
// A missed entry on the fed side would silently federate bodies with no
// fairness row — the exact invariant fedRefusedPath exists to hold.
func TestRefusedPathsLockStep(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	for _, p := range proxy.FedRefusedPaths {
		resp := h.post(t, p, `{"model":"pub-model"}`, nil)
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			t.Errorf("FedRefusedPaths entry %s is not routed by the mux (refusal list without a local route)", p)
		}
	}
	src, err := os.ReadFile("features.go")
	if err != nil {
		t.Fatal(err)
	}
	inList := func(path string) bool {
		for _, p := range proxy.FedRefusedPaths {
			if p == path {
				return true
			}
		}
		return false
	}
	for _, line := range strings.Split(string(src), "\n") {
		i := strings.Index(line, `{"POST /v1/`)
		if i < 0 {
			continue
		}
		rest := line[i+len(`{"POST `):]
		path := rest[:strings.Index(rest, `"`)]
		// The media families and moderations are the refused families:
		// every such table route must be in the refusal list.
		if strings.HasPrefix(path, "/v1/images/") || strings.HasPrefix(path, "/v1/audio/") || path == "/v1/moderations" {
			if !inList(path) {
				t.Errorf("route table registers %s but FedRefusedPaths does not list it (fed would federate it unmetered)", path)
			}
		}
	}
}
