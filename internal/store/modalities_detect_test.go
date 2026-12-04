// The #129 detection matrix: what one /v1/models entry says, per engine SHAPE.
// The pipeline itself (explicit → keyword → name heuristics → text) is pinned
// in modalities_test.go; this file pins the EMBEDDED CONFIG — the three real
// engine shapes it is seeded with, the direction rule the owner made hard
// (#129 comment: every discovered modality lands on a NAMED side, a bare
// ambiguous word never fills both) and its review B1 refinement (a specialized
// pipeline's side is EXACTLY the cue modality — whisper in{audio}, generator
// out{image}, TTS out{audio} — while a vision cue merely ADDS image to the
// text floor), and the tolerance the crawler owes a
// hostile engine (garbage, oversized, deeply nested fields read as unset and
// never fail the probe).
package store_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// detectEntry runs the entry pipeline on a literal entry JSON. A degradation
// (undecodable entry or a crawler panic) fails the helper: every case in this
// file must reach the tiers, garbage included — junk is supposed to read as
// UNSET, cleanly, not to degrade.
func detectEntry(t *testing.T, entry string) (in, out []string) {
	t.Helper()
	if !json.Valid([]byte(entry)) {
		t.Fatalf("test entry is not valid JSON: %s", entry)
	}
	in, out, degrade := store.DetectEntryModalities(entryID(t, entry), []byte(entry))
	if degrade != "" {
		t.Errorf("detection degraded (%s) for %s", degrade, entry)
	}
	return in, out
}

func entryID(t *testing.T, entry string) string {
	t.Helper()
	var e struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(entry), &e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// The seeded engine shapes. Every case is a real engine's JSON: OpenAI-aligned
// (the #119 shape, unchanged), the halogen / llama.cpp model card (nested
// under "architecture"), and Lemonade v11.9 (no arrays at all — labels, a
// recipe name and a vision-projector checkpoint are the whole declaration).
func TestDetectEntryModalitiesEngineShapes(t *testing.T) {
	cases := []struct {
		name    string
		entry   string
		wantIn  string
		wantOut string
	}{
		// --- OpenAI-aligned (regression: #119 behaviour must not move) ---
		{"openai explicit fields win over heuristics",
			`{"id":"llava-vl","input_modalities":["text","image"],"output_modalities":["text"]}`,
			"image,text", "text"},
		{"openai supported_modalities feeds both",
			`{"id":"omni","supported_modalities":["text","audio"]}`,
			"audio,text", "audio,text"},
		{"openai specific field outranks supported",
			`{"id":"x","input_modalities":["text"],"supported_modalities":["text","image"]}`,
			"text", "image,text"},
		// (The all-unknown-token case moved to
		// TestDetectEntryDroppedDeclarationIsReported: since #136 a dropped
		// declaration must leave a trail, so it no longer reads as clean.)
		// --- halogen / llama.cpp model card: nested one level ---
		{"halogen architecture both directions",
			`{"id":"llama-3.2-3b-vision","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]}}`,
			"image,text", "text"},
		{"halogen input only, output still guessed",
			`{"id":"qwen2-vl-7b","architecture":{"input_modalities":["text","image"]}}`,
			"image,text", "text"},
		{"halogen garbage architecture is not a declaration",
			`{"id":"whisper-large-v3","architecture":{"input_modalities":"yes"}}`,
			"audio", "text"},
		{"halogen top level wins over architecture",
			`{"id":"m","input_modalities":["text"],"architecture":{"input_modalities":["text","video"]}}`,
			"text", "text"},
		// --- Lemonade v11.9: labels + recipe + checkpoint keys, no arrays ---
		{"lemonade vision llm",
			`{"id":"Llama-3.2-3B-Instruct","owned_by":"lemonade","labels":["chat","vision","tool-calling"],` +
				`"recipe":"llamacpp","checkpoints":{"gguf":"llama-3.2-3b-Q4.gguf","mmproj":"mmproj-F16.bin"}}`,
			"image,text", "text"},
		{"lemonade whisper",
			`{"id":"whisper-base.en","labels":["transcription"],"recipe":"whispercpp",` +
				`"checkpoints":{"gguf":"ggml-base.en.bin"}}`,
			"audio", "text"},
		{"lemonade kokoro tts",
			`{"id":"kokoro-js-1x","labels":["chat","tts"],"recipe":"kokoro","checkpoints":{"onnx":"model.onnx"}}`,
			"text", "audio"},
		{"lemonade sd-cpp image generation",
			`{"id":"stable-diffusion-v1-5","labels":["text-to-image"],"recipe":"sd-cpp",` +
				`"checkpoints":{"gguf":"sd-v1-5-Q4.gguf"}}`,
			"text", "image"},
		// An engine that spells `labels` as a MAPPING instead of an array must
		// still yield its cues (#129 ocr 5): a plain field spec reads an
		// object's string VALUES; its keys need the ".*" spec.
		{"mapping-shaped labels: additive cue",
			`{"id":"m","labels":{"kind":"vision-llm","lang":"en"}}`,
			"image,text", "text"},
		{"mapping-shaped labels: exclusive cue",
			`{"id":"m","labels":{"task":"transcription","lang":"en"}}`,
			"audio", "text"},
		{"mapping-shaped labels: values only, keys need .*",
			`{"id":"m","labels":{"vision":"true"}}`,
			"text", "text"},
		// Verbatim shapes from a live Lemonade v11.9 /v1/models (labels is an
		// ARRAY there; checkpoints is the mapping, with mmproj as a key).
		{"lemonade live entry: vision llm",
			`{"id":"Gemma-4-26B-A4B-it-GGUF","labels":["chat","hot","tool-calling","vision","llamacpp"],` +
				`"recipe":"llamacpp","owned_by":"lemonade","context_length":262144,` +
				`"checkpoints":{"main":"unsloth/gemma-4-26B-A4B-it-GGUF:UD-Q4_K_M",` +
				`"mmproj":"unsloth/gemma-4-26B-A4B-it-GGUF:mmproj-F16.gguf"}}`,
			"image,text", "text"},
		{"lemonade live entry: image generation",
			`{"id":"Flux-2-Klein-9B-GGUF","labels":["image","edit"],"recipe":"sd-cpp","owned_by":"lemonade",` +
				`"checkpoints":{"main":"unsloth/FLUX.2-klein-9B-GGUF:flux-2-klein-9b-Q8_0.gguf",` +
				`"text_encoder":"unsloth/Qwen3-8B-GGUF:Qwen3-8B-Q8_0.gguf",` +
				`"vae":"Comfy-Org/vae:flux2-vae.safetensors"}}`,
			"text", "image"},
		// --- direction pins: a cue names ONE side ---
		{"bare ambiguous tokens fill neither side",
			`{"id":"mystery","labels":["image","audio","video"]}`,
			"text", "text"},
		{"vision cue does not leak into output",
			`{"id":"mmproj-helper","labels":["vision"]}`,
			"image,text", "text"},
		{"generation cue does not leak into input",
			`{"id":"flux.1-dev","recipe":"sd-cpp"}`,
			"text", "image"},
		// An exclusive cue drops the text floor on ITS side; an additive cue on
		// the same side still survives inside the set (a vision transcriber
		// takes audio AND image, and neither one makes it a text reader).
		{"exclusive cue drops text, additive cue on the same side survives",
			`{"id":"m","labels":["vision","transcription"]}`,
			"audio,image", "text"},
		// --- garbage: reads as unset, never a failure ---
		// (A MIXED declared array is no longer silent garbage — #136 gives
		// it a trail; pinned in TestDetectEntryDroppedDeclarationIsReported.)
		{"garbage everywhere",
			`{"id":"m","architecture":"nope","labels":"nope","recipe":42,` +
				`"checkpoints":[1,2,{"a":1}],"input_modalities":{"a":1}}`,
			"text", "text"},
		{"nulls and empties",
			`{"id":"m","architecture":null,"labels":[],"recipe":"","checkpoints":{},"input_modalities":null}`,
			"text", "text"},
		{"not an object at all",
			`{"id":"m"}`,
			"text", "text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, out := detectEntry(t, tc.entry)
			if strings.Join(in, ",") != tc.wantIn || strings.Join(out, ",") != tc.wantOut {
				t.Errorf("detect = %v/%v, want %q/%q", in, out, tc.wantIn, tc.wantOut)
			}
		})
	}
}

// The owner's four lines (#129 + the review B1 refinement), asserted as EXACT
// sets: a cue names ONE side, and a specialized pipeline's side is EXACTLY its
// cue modality — no text floor. A vision LLM keeps text on both sides because
// it is a text model that gained image input; a whisper, a generator and a TTS
// are not.
func TestDetectEntryModalitiesDirectionPins(t *testing.T) {
	eq := func(vals []string, want string) bool { return strings.Join(vals, ",") == want }
	t.Run("vision llm: in{text,image} / out{text}", func(t *testing.T) {
		in, out := detectEntry(t, `{"id":"Llama-3.2-3B","labels":["chat","vision","tool-calling"],`+
			`"checkpoints":{"gguf":"a.gguf","mmproj":"mmproj.bin"}}`)
		if !eq(in, "image,text") {
			t.Errorf("vision input = %v, want exactly [image,text]", in)
		}
		if !eq(out, "text") {
			t.Errorf("vision output = %v, want exactly [text] — image input must not become image output", out)
		}
	})
	t.Run("image generation: in{text} / out{image} only", func(t *testing.T) {
		in, out := detectEntry(t, `{"id":"sd-turbo","recipe":"sd-cpp"}`)
		if !eq(in, "text") {
			t.Errorf("generation input = %v, want exactly [text] (no image)", in)
		}
		if !eq(out, "image") {
			t.Errorf("generation output = %v, want EXACTLY [image] — the exclusive cue drops the text floor", out)
		}
	})
	t.Run("whisper: in{audio} only / out{text}", func(t *testing.T) {
		in, out := detectEntry(t, `{"id":"whisper-large-v3","recipe":"whispercpp"}`)
		if !eq(in, "audio") {
			t.Errorf("whisper input = %v, want EXACTLY [audio] — a transcriber does not read text", in)
		}
		if !eq(out, "text") {
			t.Errorf("whisper output = %v, want exactly [text]", out)
		}
	})
	t.Run("tts: in{text} / out{audio} only", func(t *testing.T) {
		in, out := detectEntry(t, `{"id":"kokoro-v1","labels":["text-to-speech"]}`)
		if !eq(in, "text") {
			t.Errorf("tts input = %v, want exactly [text]", in)
		}
		if !eq(out, "audio") {
			t.Errorf("tts output = %v, want EXACTLY [audio] — a synthesizer does not answer in text", out)
		}
	})
	t.Run("exclusive cue keeps an additive cue but drops text", func(t *testing.T) {
		in, out := detectEntry(t, `{"id":"m","labels":["vision","transcription"]}`)
		if !eq(in, "audio,image") {
			t.Errorf("mixed cue input = %v, want exactly [audio,image]", in)
		}
		if !eq(out, "text") {
			t.Errorf("mixed cue output = %v, want exactly [text]", out)
		}
	})
	t.Run("bare ambiguous token fills neither side", func(t *testing.T) {
		for _, label := range []string{"image", "audio", "video"} {
			in, out := detectEntry(t, `{"id":"m","labels":[`+fmt.Sprintf("%q", label)+`],"recipe":"plain"}`)
			if !eq(in, "text") || !eq(out, "text") {
				t.Errorf("bare label %q leaked: %v/%v, want text/text", label, in, out)
			}
		}
	})
}

// A hostile entry must read as unset, not as a probe failure: an oversized
// array in a path field (past the crawler's cap), a megabyte-scale string in
// a scanned field, and JSON nested far past the crawler's depth bound.
func TestDetectEntryModalitiesGarbageIsBounded(t *testing.T) {
	t.Run("oversized declared array is not a declaration", func(t *testing.T) {
		vals := make([]string, 0, 5000)
		for i := range 5000 {
			vals = append(vals, fmt.Sprintf("junk-%d", i))
		}
		raw, err := json.Marshal(map[string]any{
			"id":               "m",
			"input_modalities": vals,
			"architecture":     map[string]any{"output_modalities": vals},
		})
		if err != nil {
			t.Fatal(err)
		}
		in, out, degrade := store.DetectEntryModalities("m", raw)
		// #136: an oversized list is a real declaration the crawler cannot
		// honour — it still reads as UNSET (the pair falls through to the
		// tiers), but the drop now leaves a trail.
		if degrade == "" {
			t.Error("oversized declared arrays vanished without a trail; want a degrade reason")
		}
		if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
			t.Errorf("oversized lists = %v/%v, want text/text (past the crawler cap)", in, out)
		}
	})
	t.Run("oversized scanned strings and arrays are skipped", func(t *testing.T) {
		// The ENTRY stays under the decode cap (that is a different, louder
		// case pinned below): here the entry is readable and only the fields
		// inside it are oversized, so the crawler must skip them cleanly.
		labels := make([]string, 0, 5000)
		for i := range 5000 {
			labels = append(labels, fmt.Sprintf("label-%d", i))
		}
		labels = append(labels, strings.Repeat("x", 300<<10))
		raw, err := json.Marshal(map[string]any{"id": "m", "labels": labels, "recipe": strings.Repeat("y", 300<<10)})
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > 1<<20 {
			t.Fatalf("test entry is %d bytes, over the decode cap — shrink it", len(raw))
		}
		in, out, degrade := store.DetectEntryModalities("m", raw)
		if degrade != "" {
			t.Errorf("oversized scanned fields degraded the detection (%s)", degrade)
		}
		if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
			t.Errorf("oversized scan = %v/%v, want text/text", in, out)
		}
	})
	t.Run("deep nesting is not walked", func(t *testing.T) {
		junk := `1`
		for range 500 {
			junk = `{"a":` + junk + `}`
		}
		entry := `{"id":"m","architecture":{"input_modalities":` + junk + `}}`
		in, out, degrade := store.DetectEntryModalities("m", []byte(entry))
		if degrade != "" {
			t.Errorf("deep nesting degraded the detection (%s)", degrade)
		}
		if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
			t.Errorf("deep junk = %v/%v, want text/text", in, out)
		}
	})
	t.Run("undecodable entries degrade with a reason, never silently", func(t *testing.T) {
		// #129 ocr2 1: an entry the decoder refuses is NOT "the engine said
		// nothing" — the tiers were starved, and the row that lands is a
		// heuristics guess. The pair is still usable (the id still counts: a
		// whisper whose JSON is junk is still a whisper), but the caller must
		// be told, so the reason comes back non-empty and names the cause.
		in, out, degrade := store.DetectEntryModalities("whisper-large", []byte(`{"id":"whisper-large",`))
		if !strings.Contains(degrade, "not decodable") {
			t.Errorf("invalid JSON gave no reason: %q", degrade)
		}
		if strings.Join(in, ",") != "audio,text" || strings.Join(out, ",") != "text" {
			t.Errorf("broken entry = %v/%v, want heuristics [audio,text]/[text]", in, out)
		}
		huge := `{"id":"m","blob":"` + strings.Repeat("a", (1<<20)+8) + `"}`
		in, out, degrade = store.DetectEntryModalities("m", []byte(huge))
		if !strings.Contains(degrade, "not decodable") || !strings.Contains(degrade, "cap") {
			t.Errorf("oversized entry gave no sized reason: %q", degrade)
		}
		if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
			t.Errorf("oversized entry = %v/%v, want text/text", in, out)
		}
		// A JSON value that is not an object is the same class of starvation.
		_, _, degrade = store.DetectEntryModalities("m", []byte(`"just-a-string"`))
		if !strings.Contains(degrade, "not a JSON object") {
			t.Errorf("non-object entry gave no reason: %q", degrade)
		}
		// No entry at all is NOT a degradation: nothing was withheld.
		_, _, degrade = store.DetectEntryModalities("m", nil)
		if degrade != "" {
			t.Errorf("an absent entry reported %q, want clean", degrade)
		}
	})
}
