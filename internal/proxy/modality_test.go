// The input modality gate (#119) end-to-end: per-dialect carried-vs-
// declared matrix, the 400 body shape, the group-union case, the
// text-never-blocked fail-open, and the zero-dial proof — a refused
// request must never reach the upstream stub (the gate rides after model
// resolution, before the dial). Plus the /v1/models arrays (always
// present, group union with disabled-member exclusion) and the probe's
// engine-field modality parsing.
package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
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
// fields win over the cues and the name heuristics, supported_modalities feeds
// both directions, unknown tokens are filtered, and an engine that says nothing
// falls to the cue / heuristics / default chain — with a specialized-pipeline
// cue (whisper, TTS, generation) replacing the text floor on its own side.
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
		{"garbage (not an array) falls to the cues",
			`{"id":"whisper-large","input_modalities":"yes"}`,
			"audio", "text"},
		{"no fields: cues over the id",
			`{"id":"sd-v1.5"}`,
			"text", "image"},
		{"no fields, no markers: default",
			`{"id":"qwen3-coder"}`,
			"text", "text"},
		// #129: the entry is read by the embedded detection table, so an
		// engine that declares modalities ANYWHERE ELSE is understood too.
		{"halogen model card (nested under architecture)",
			`{"id":"llama-3.2-3b-vision","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]}}`,
			"image,text", "text"},
		{"halogen declares input only: output still guessed",
			`{"id":"qwen2-vl-7b","architecture":{"input_modalities":["text","image"]}}`,
			"image,text", "text"},
		{"lemonade vision llm (labels + mmproj checkpoint)",
			`{"id":"Llama-3.2-3B-Instruct","labels":["chat","vision","tool-calling"],"recipe":"llamacpp",` +
				`"checkpoints":{"gguf":"llama-3.2-3b-Q4.gguf","mmproj":"mmproj-F16.bin"}}`,
			"image,text", "text"},
		// A specialized pipeline's side is EXACTLY the cue modality (#129
		// review B1): no text floor on the side the cue defines.
		{"lemonade whisper (recipe whispercpp)",
			`{"id":"whisper-base.en","labels":["transcription"],"recipe":"whispercpp"}`,
			"audio", "text"},
		{"lemonade kokoro tts (recipe kokoro)",
			`{"id":"kokoro-js-1x","labels":["chat","tts"],"recipe":"kokoro"}`,
			"text", "audio"},
		{"lemonade sd-cpp generation",
			`{"id":"stable-diffusion-v1-5","labels":["text-to-image"],"recipe":"sd-cpp"}`,
			"text", "image"},
		// Direction pins (#129 owner): a cue names ONE side. The exact values
		// above already pin these; they are repeated here by name so the rule
		// is visible in the probe's own matrix.
		{"vision cue never leaks into output",
			`{"id":"Llama-3.2-3B","labels":["vision"],"checkpoints":{"mmproj":"mmproj.bin"}}`,
			"image,text", "text"},
		{"generation cue never leaks into input",
			`{"id":"flux.1-dev","recipe":"sd-cpp"}`,
			"text", "image"},
		{"a bare ambiguous word claims nothing",
			`{"id":"mystery","labels":["image","audio","video"]}`,
			"text", "text"},
		{"lemonade live entry (labels array, checkpoints mapping)",
			`{"id":"Gemma-4-26B-A4B-it-GGUF","labels":["chat","hot","tool-calling","vision","llamacpp"],` +
				`"recipe":"llamacpp","owned_by":"lemonade","context_length":262144,` +
				`"checkpoints":{"main":"unsloth/gemma-4-26B-A4B-it-GGUF:UD-Q4_K_M",` +
				`"mmproj":"unsloth/gemma-4-26B-A4B-it-GGUF:mmproj-F16.gguf"}}`,
			"image,text", "text"},
		// Junk in any crawled field reads as unset; the probe still answers.
		{"garbage in every crawled field",
			`{"id":"m","architecture":[1,2],"labels":{"a":1},"recipe":99,` +
				`"checkpoints":[{"mmproj":true}],"input_modalities":"yes"}`,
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

// #129: detection crawls the whole entry, so a hostile entry must not be able
// to fail the probe. Junk entries (a bare string, a number, a megabyte of
// blob, JSON nested 500 deep) are skipped or read as "nothing declared" while
// the well-formed siblings in the SAME body still land — before #129 the entry
// decode was one struct over the whole list, so one non-object entry in
// `data` failed the entire probe with "unexpected JSON".
func TestProbeSurvivesHostileEntries(t *testing.T) {
	deep := `1`
	for range 500 {
		deep = `{"a":` + deep + `}`
	}
	body := `{"data":[` +
		`{"id":"good","labels":["vision"]},` +
		`"not-an-entry",` +
		`42,` +
		`{"id":"blob","blob":"` + strings.Repeat("a", 1<<20) + `"},` +
		`{"id":"deep","architecture":` + deep + `},` +
		`{"id":""}` +
		`]}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, body)
		}
	}))
	defer up.Close()
	var logBuf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logBuf)
	res := proxy.Probe(context.Background(), up.URL, "")
	log.SetOutput(old)
	if !res.OK || res.Error != "" {
		t.Fatalf("hostile entries failed the probe: %+v", res)
	}
	// #129 ocr2 1: the oversized entry is NOT skipped — it is decoded into a
	// model with a heuristics-only pair, so it must leave a trail naming the
	// entry and the reason, or the catalog silently fills with text/text.
	if lines := strings.Count(logBuf.String(), "modality detection degraded"); lines != 1 {
		t.Errorf("degrade lines = %d, want exactly 1 (only the oversized entry): %q", lines, logBuf.String())
	} else if !strings.Contains(logBuf.String(), `"blob"`) || !strings.Contains(logBuf.String(), "not decodable") {
		t.Errorf("the degrade line does not name the entry and the reason: %q", logBuf.String())
	}
	got := map[string][2]string{}
	for _, m := range res.Models {
		got[m.ID] = [2]string{strings.Join(m.InputModalities, ","), strings.Join(m.OutputModalities, ",")}
	}
	if len(got) != 3 {
		t.Fatalf("models = %v, want good/blob/deep (junk and empty-id entries skipped)", got)
	}
	if got["good"] != [2]string{"image,text", "text"} {
		t.Errorf("good entry = %v, want [image,text]/[text]", got["good"])
	}
	if got["blob"] != [2]string{"text", "text"} {
		t.Errorf("oversized entry = %v, want text/text", got["blob"])
	}
	if got["deep"] != [2]string{"text", "text"} {
		t.Errorf("deeply nested entry = %v, want text/text", got["deep"])
	}
}

// #119 ocr: the Responses input list accepts BARE content items, not only
// message-shaped ones — {"input":[{"type":"input_image",…}]} is a valid
// request and must not walk past the gate. Bare string items claim
// nothing and must not abort the scan of their siblings.
func TestModalityGateResponsesBareItems(t *testing.T) {
	t.Run("bare_item_refused", func(t *testing.T) {
		g := newGateHarness(t) // text/text
		body := `{"model":"pub-model","input":[{"type":"input_image","image_url":"http://x/y.png"}]}`
		resp, errBody := g.postJSON(t, "/v1/responses", body)
		if resp.StatusCode != 400 || errBody["code"] != "unsupported_modality" {
			t.Fatalf("bare input_image item: status = %d body = %v, want 400 unsupported_modality", resp.StatusCode, errBody)
		}
		if got := g.cnt.n.Load(); got != 0 {
			t.Errorf("refused bare item dialed %d times, want 0", got)
		}
	})
	t.Run("mixed_with_strings_still_caught", func(t *testing.T) {
		g := newGateHarness(t)
		body := `{"model":"pub-model","input":["hi",{"type":"input_image","image_url":"http://x/y.png"}]}`
		resp, errBody := g.postJSON(t, "/v1/responses", body)
		if resp.StatusCode != 400 || errBody["code"] != "unsupported_modality" {
			t.Fatalf("string-prefixed input: status = %d body = %v, want 400", resp.StatusCode, errBody)
		}
	})
}

// #119 ocr: an Anthropic tool_result block may itself carry a block list
// containing an image — agent traffic returning an image through a tool
// result IS an image input and must be gated.
func TestModalityGateNestedToolResult(t *testing.T) {
	g := newGateHarness(t) // text/text
	body := `{"model":"pub-model","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","data":"AAA"}}]}]}]}`
	resp, errBody := g.postJSON(t, "/v1/messages", body)
	if resp.StatusCode != 400 || errBody["code"] != "unsupported_modality" {
		t.Fatalf("nested tool_result image: status = %d body = %v, want 400 unsupported_modality", resp.StatusCode, errBody)
	}
	if got := g.cnt.n.Load(); got != 0 {
		t.Errorf("nested refusal dialed %d times, want 0", got)
	}
}

// #119 reviewer gap 3: fail-open on unparseable bodies pinned DEDICATED
// (was only implied by the string-content suite). A body the scanner
// cannot read claims nothing — it rides to the normal upstream validation
// instead of inventing a refusal.
func TestModalityGateMalformedFailsOpen(t *testing.T) {
	g := newGateHarness(t)
	for _, body := range []string{
		`not json at all`,
		`{"model":"pub-model","messages":"broken`,
		`{"model":"pub-model","messages":[1,2,3]}`,
		`{"model":"pub-model","input":[[[{"type":"input_image"}]]]}`,
	} {
		resp := g.h.post(t, "/v1/chat/completions", body, nil)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		// The normal pipeline may answer its own 400 (unreadable model
		// field) — that is the fail-open ride THROUGH the gate. The gate
		// lying about an unreadable body is specifically a refusal carrying
		// its unsupported_modality code.
		if strings.Contains(string(raw), "unsupported_modality") {
			t.Errorf("body %q: gate refused an unreadable body, want fail-open", body)
		}
	}
}

// #119 reviewer gap 2: a row whose column is corrupt-empty answers [] on
// /v1/models (never null) — the arrays are always-present fields.
func TestV1ModelsEmptySetNotNul(t *testing.T) {
	g := newGateHarness(t)
	if _, err := g.h.db.Exec(`UPDATE models SET input_modalities='', output_modalities='' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	resp := agentGet(t, g.h.server.URL+"/v1/models", g.h.key)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), `"input_modalities":null`) ||
		strings.Contains(string(raw), `"output_modalities":null`) {
		t.Errorf("/v1/models carries null modality arrays: %s", raw)
	}
	if !strings.Contains(string(raw), `"input_modalities":[]`) {
		t.Errorf("/v1/models must show [] for the empty set: %s", raw)
	}
}
