// The input modality gate (#119) end-to-end: per-dialect carried-vs-
// declared matrix, the 400 body shape, the group-union case, the
// text-never-blocked fail-open, and the zero-dial proof — a refused
// request must never reach the upstream stub (the gate rides after model
// resolution, before the dial). Plus the /v1/models arrays (always
// present, group union with disabled-member exclusion) and the probe's
// engine-field modality parsing.
package proxy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// dialCounter wraps a handler and counts how many requests reached it —
// the zero-dial proof for gate refusals.
type dialCounter struct {
	n     atomic.Int64
	inner http.Handler
}

func (c *dialCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.n.Add(1)
	c.inner.ServeHTTP(w, r)
}

// gateHarness: a full relay whose upstream counts dials. Model "pub-model"
// (id 1) is the gate subject; setModalities declares its pair.
type modGateHarness struct {
	h   *harness
	cnt *dialCounter
}

func newGateHarness(t *testing.T) *modGateHarness {
	t.Helper()
	cnt := &dialCounter{inner: chatUpstream(t)}
	h := newHarness(t, cnt)
	return &modGateHarness{h: h, cnt: cnt}
}

// newGateHarnessWith is newGateHarness over a caller-owned upstream — the
// group tests route to members with other upstream ids, so the strict
// chatUpstream rewrite assert does not apply.
func newGateHarnessWith(t *testing.T, inner http.Handler) *modGateHarness {
	t.Helper()
	cnt := &dialCounter{inner: inner}
	h := newHarness(t, cnt)
	return &modGateHarness{h: h, cnt: cnt}
}

// okUpstream answers any POST with a minimal chat reply.
func okUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
}

func (g *modGateHarness) setModalities(t *testing.T, in, out []string) {
	t.Helper()
	p := store.ModelPatch{}
	if in != nil {
		p.InputModalities = &in
	}
	if out != nil {
		p.OutputModalities = &out
	}
	if _, err := store.UpdateModelPatch(g.h.db, 1, p); err != nil {
		t.Fatal(err)
	}
}

func (g *modGateHarness) postJSON(t *testing.T, path, body string) (*http.Response, map[string]string) {
	t.Helper()
	resp := g.h.post(t, path, body, nil)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var errBody struct {
		Error map[string]string `json:"error"`
	}
	if err := json.Unmarshal(raw, &errBody); err != nil {
		t.Fatalf("body is not an error envelope: %q", raw)
	}
	return resp, errBody.Error
}

// The per-dialect bodies carrying each non-text modality.
var gateBodies = map[string]map[string]string{
	"/v1/chat/completions": {
		"image": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"http://x/y.png"}}]}]}`,
		"audio": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAA","format":"wav"}}]}]}`,
		"video": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"video","video_url":{"url":"http://x/y.mp4"}}]}]}`,
		"text":  `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
	},
	"/v1/responses": {
		"image": `{"model":"pub-model","input":[{"role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"http://x/y.png"}]}]}`,
		"audio": `{"model":"pub-model","input":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAA","format":"wav"}}]}]}`,
		"video": `{"model":"pub-model","input":[{"role":"user","content":[{"type":"video"}]}]}`,
		"text":  `{"model":"pub-model","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
	},
	"/v1/messages": {
		"image": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AAA"}}]}]}`,
		"audio": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"audio","source":{"type":"base64","data":"AAA"}}]}]}`,
		"video": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"video","source":{"type":"base64","data":"AAA"}}]}]}`,
		"text":  `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		// Decision 4: a document block is NOT a modality claim (documents
		// are usually PDF-as-text pipelines, not vision).
		"document": `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","data":"AAA"}}]}]}`,
	},
}

// Gate matrix: for every dialect × modality, a request carrying a modality
// the row does NOT declare answers 400 with the pinned body and ZERO
// upstream dials; once declared, the same request passes through (dial
// count rises). Text parts are never blocked — even with an empty input
// set (Decision 3: fail-open on text).
func TestModalityGateMatrix(t *testing.T) {
	for _, dialect := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		for _, mod := range []string{"image", "audio", "video"} {
			t.Run(dialect+"_"+mod+"_refused", func(t *testing.T) {
				g := newGateHarness(t) // default text/text
				resp, errBody := g.postJSON(t, dialect, gateBodies[dialect][mod])
				if resp.StatusCode != 400 {
					t.Fatalf("status = %d, want 400", resp.StatusCode)
				}
				if errBody["message"] != "model does not accept "+mod+" input" ||
					errBody["type"] != "invalid_request_error" ||
					errBody["code"] != "unsupported_modality" {
					t.Errorf("error body = %v, want message/type/code per contract", errBody)
				}
				if got := g.cnt.n.Load(); got != 0 {
					t.Errorf("refused request dialed upstream %d times, want 0", got)
				}
			})
			t.Run(dialect+"_"+mod+"_declared", func(t *testing.T) {
				g := newGateHarness(t)
				g.setModalities(t, []string{"text", mod}, []string{"text"})
				resp := g.h.post(t, dialect, gateBodies[dialect][mod], nil)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("declared %s: status = %d, want 200", mod, resp.StatusCode)
				}
				if got := g.cnt.n.Load(); got != 1 {
					t.Errorf("declared %s dialed %d times, want 1", mod, got)
				}
			})
		}
	}
}

// Text is never blocked — even when the stored input set is EMPTY (bad or
// deliberately emptied data must not silence a working text model).
func TestModalityGateTextNeverBlocked(t *testing.T) {
	for _, dialect := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		g := newGateHarness(t)
		// Empty the input set directly (the door allows []): the gate must
		// still admit plain text.
		if _, err := g.h.db.Exec(`UPDATE models SET input_modalities='' WHERE id=1`); err != nil {
			t.Fatal(err)
		}
		resp := g.h.post(t, dialect, gateBodies[dialect]["text"], nil)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s with empty input set: status = %d, want 200", dialect, resp.StatusCode)
		}
	}
	// A document block claims nothing (Decision 4): it passes a text-only row.
	g := newGateHarness(t)
	resp := g.h.post(t, "/v1/messages", gateBodies["/v1/messages"]["document"], nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("document block on a text row: status = %d, want 200", resp.StatusCode)
	}
}

// Groups gate on the union over ELIGIBLE members: a group with one
// image-capable member admits image; a disabled member's capabilities do
// NOT open the gate (exclusion pinned).
func TestModalityGateGroupUnion(t *testing.T) {
	g := newGateHarnessWith(t, okUpstream())
	// Two more models on the harness backend: one vision (will be
	// disabled), one plain.
	vision, err := store.CreateModel(g.h.db, 1, "up-vision", "vision-m")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := store.CreateModel(g.h.db, 1, "up-plain", "plain-m")
	if err != nil {
		t.Fatal(err)
	}
	img := []string{"text", "image"}
	if _, err := store.UpdateModelPatch(g.h.db, vision.ID, store.ModelPatch{InputModalities: &img}); err != nil {
		t.Fatal(err)
	}
	// Group over the PLAIN member only (the vision member joins later and
	// is then disabled): union = text → image refused.
	grp, err := store.CreateGroup(g.h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(g.h.db, grp.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: plain.ID, Position: 0}, {ModelID: vision.ID, Position: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(g.h.db, grp.ID, nil, ptrTrue(), nil); err != nil {
		t.Fatal(err)
	}
	// Both members enabled: union carries image → admitted.
	resp := g.h.post(t, "/v1/chat/completions", strings.Replace(gateBodies["/v1/chat/completions"]["image"],
		"pub-model", "pool", 1), nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("group union (vision member enabled): status = %d, want 200", resp.StatusCode)
	}
	// Disable the vision member: its capability must NOT keep the gate
	// open — the same request is now refused with zero NEW dials.
	off := false
	if _, err := store.UpdateModelPatch(g.h.db, vision.ID, store.ModelPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	dialsBefore := g.cnt.n.Load()
	resp, errBody := g.postJSON(t, "/v1/chat/completions", strings.Replace(gateBodies["/v1/chat/completions"]["image"],
		"pub-model", "pool", 1))
	if resp.StatusCode != 400 {
		t.Fatalf("disabled-member case: status = %d, want 400", resp.StatusCode)
	}
	if errBody["code"] != "unsupported_modality" {
		t.Errorf("body = %v, want unsupported_modality", errBody)
	}
	if g.cnt.n.Load() != dialsBefore {
		t.Errorf("refused group request dialed upstream, want zero new dials")
	}
}

// /v1/models: both arrays ALWAYS present on every entry (model rows and
// group rows), group entries the union over eligible members with the
// disabled member excluded.
func TestV1ModelsModalityArrays(t *testing.T) {
	g := newGateHarness(t)
	img := []string{"text", "image"}
	if _, err := store.UpdateModelPatch(g.h.db, 1, store.ModelPatch{
		InputModalities: &img, OutputModalities: &[]string{"text"}}); err != nil {
		t.Fatal(err)
	}
	resp := agentGet(t, g.h.server.URL+"/v1/models", g.h.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out struct {
		Data []struct {
			ID               string   `json:"id"`
			InputModalities  []string `json:"input_modalities"`
			OutputModalities []string `json:"output_modalities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 1 {
		t.Fatalf("data = %s, want one entry", body)
	}
	if strings.Join(out.Data[0].InputModalities, ",") != "image,text" ||
		strings.Join(out.Data[0].OutputModalities, ",") != "text" {
		t.Errorf("entry = %s, want input [image,text] output [text]", body)
	}

	// Group entry: union over eligible members, disabled excluded. The
	// group takes the pool name; members: pub-model (image) + a disabled
	// audio-only model (must not contribute audio).
	audioOnly, err := store.CreateModel(g.h.db, 1, "up-audio", "audio-m")
	if err != nil {
		t.Fatal(err)
	}
	aud := []string{"text", "audio"}
	if _, err := store.UpdateModelPatch(g.h.db, audioOnly.ID, store.ModelPatch{InputModalities: &aud}); err != nil {
		t.Fatal(err)
	}
	grp, err := store.CreateGroup(g.h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(g.h.db, grp.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: 1, Position: 0}, {ModelID: audioOnly.ID, Position: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(g.h.db, grp.ID, nil, ptrTrue(), nil); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := store.UpdateModelPatch(g.h.db, audioOnly.ID, store.ModelPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, g.h.server.URL+"/v1/models", g.h.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	pool := map[string][]string{}
	for _, e := range out.Data {
		pool[e.ID] = []string{strings.Join(e.InputModalities, ","), strings.Join(e.OutputModalities, ",")}
	}
	// The group shadows the plain model name; the pool row carries the
	// union of ONLY the eligible member (image,text — no audio).
	if got, ok := pool["pool"]; !ok {
		t.Fatalf("no pool entry in %s", body)
	} else if got[0] != "image,text" || got[1] != "text" {
		t.Errorf("pool union = %v, want [image,text]/[text] (disabled member excluded)", got)
	}
}

// The probe's modality detection from the engine JSON: engine-declared
// fields win over the name heuristics, supported_modalities feeds both
// directions, unknown tokens are filtered, and an engine that says nothing
// falls to the heuristics/default chain.
func TestProbeDetectsModalities(t *testing.T) {
	cases := []struct {
		name    string
		entry   string
		wantIn  string
		wantOut string
	}{
		{"engine fields win over heuristics",
			`{"id":"llava-vl","input_modalities":["text","image"],"output_modalities":["text"]}`,
			"image,text", "text"},
		{"supported_modalities feeds both",
			`{"id":"omni","supported_modalities":["text","audio"]}`,
			"audio,text", "audio,text"},
		{"input field beats supported, output falls to it",
			`{"id":"x","input_modalities":["text"],"supported_modalities":["text","image"]}`,
			"text", "image,text"},
		{"unknown engine tokens filtered",
			`{"id":"x","input_modalities":["text","holo"],"output_modalities":["holo"]}`,
			"text", "text"},
		{"garbage (not an array) falls to heuristics",
			`{"id":"whisper-large","input_modalities":"yes"}`,
			"audio", "text"},
		{"no fields: heuristics",
			`{"id":"sd-v1.5"}`,
			"text", "image"},
		{"no fields, no markers: default",
			`{"id":"qwen3-coder"}`,
			"text", "text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" {
					io.WriteString(w, `{"data":[`+tc.entry+`]}`)
				}
			}))
			defer up.Close()
			res := proxy.Probe(context.Background(), up.URL, "")
			if !res.OK || len(res.Models) != 1 {
				t.Fatalf("probe = %+v", res)
			}
			m := res.Models[0]
			if strings.Join(m.InputModalities, ",") != tc.wantIn || strings.Join(m.OutputModalities, ",") != tc.wantOut {
				t.Errorf("detected = %v/%v, want %q/%q",
					m.InputModalities, m.OutputModalities, tc.wantIn, tc.wantOut)
			}
		})
	}
}
