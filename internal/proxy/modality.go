// The input modality gate (ticket #119): a declared input modality is a
// real control, not a label. A request that carries content parts for a
// modality the resolved row does not declare is answered 400 BEFORE any
// upstream work — no dial, no queue slot, no metered row. The gate reads
// the STORED row (effective = stored, Decision 2): the engine's live
// claims are never consulted at request time, so what the admin sees in
// the drawer is exactly what the relay means.
//
// Fail-open on text (Decision 3): the scanners below report only NON-TEXT
// modalities, so a corrupt or empty input set still admits plain text —
// bad data must never silence a working text model. Groups gate on the
// union over their eligible members (permissive; per-member capability
// stays the engine's problem, documented). The OUTPUT side is NOT
// enforced — declared output is advertising, not a wall (non-goal in the
// plan; documented at the field).
package proxy

import (
	"encoding/json"
	"net/http"

	"llm-relay/internal/store"
)

// dialectPartTypes maps, per dialect, the content-part type names that
// CLAIM a non-text modality. Kept minimal on purpose (Decision 4):
//   - chat/completions parts: image_url, input_audio (the OpenAI shapes);
//   - responses input parts: input_image, input_audio;
//   - Anthropic messages blocks: image, audio — a document block is NOT a
//     modality claim (documents are usually PDF-as-text pipelines, not
//     vision; mapping them to image would gate honest rows);
//   - {"type":"video"} has no standard OpenAI shape, so the scanner
//     recognizes exactly that spelling and nothing else, in every dialect.
//
// Anything not listed (text, tool_result, document, input_file, …) claims
// nothing. An unknown type is never a claim — only the listed ones are.
var dialectPartTypes = map[string]map[string]string{
	EpChat: {
		"image_url":   store.ModalityImage,
		"input_audio": store.ModalityAudio,
		"video":       store.ModalityVideo,
	},
	EpCompletions: {
		"image_url":   store.ModalityImage,
		"input_audio": store.ModalityAudio,
		"video":       store.ModalityVideo,
	},
	EpResponses: {
		"input_image": store.ModalityImage,
		"input_audio": store.ModalityAudio,
		"video":       store.ModalityVideo,
	},
	EpMessages: {
		"image": store.ModalityImage,
		"audio": store.ModalityAudio,
		"video": store.ModalityVideo,
	},
}

// carriedModalities reports which NON-TEXT modalities the request body
// carries for its dialect. A body that does not parse (or has no content
// arrays) claims nothing — the gate must never invent a refusal out of
// bytes it cannot read; malformed bodies fail open into the normal
// upstream validation they used to hit. Embeddings/images bodies have no
// content-part dialect at all and claim nothing.
func carriedModalities(endpoint string, body []byte) map[string]bool {
	carried := map[string]bool{}
	types, ok := dialectPartTypes[endpoint]
	if !ok || len(body) == 0 {
		return carried
	}
	if endpoint == EpResponses {
		// Responses dialect: input[] items are EITHER message-shaped (an
		// optional content array) OR bare content items —
		// {"input":[{"type":"input_image",…}]} is a valid request shape
		// (#119 ocr: reading only the message shape let a bare item walk
		// past the gate). Elements that are neither (bare strings) claim
		// nothing and must not abort the scan of their siblings, so each
		// element is read on its own.
		var in struct {
			Input []json.RawMessage `json:"input"`
		}
		if json.Unmarshal(body, &in) != nil {
			return carried
		}
		for _, raw := range in.Input {
			var item struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(raw, &item) != nil {
				continue // not an object (e.g. a bare string): claims nothing
			}
			if m, ok := types[item.Type]; ok {
				carried[m] = true
			}
			scanContentParts(item.Content, types, carried)
		}
		return carried
	}
	// Chat/completions and Anthropic messages share the messages[].content
	// shape; only the part type names differ (the maps above).
	var in struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &in) != nil {
		return carried
	}
	for _, msg := range in.Messages {
		scanContentParts(msg.Content, types, carried)
	}
	return carried
}

// scanContentParts walks one content array (a JSON array of typed parts)
// and marks every modality a part type claims. A string content (or any
// non-array) parses to nothing and claims nothing. Nested content is
// walked too (#119 ocr): an Anthropic tool_result block may itself carry a
// block list containing {"type":"image"} — agent traffic returning an
// image through a tool result IS an image input. The depth bound only
// stops pathological nesting; real payloads nest one, maybe two deep.
func scanContentParts(raw json.RawMessage, types map[string]string, carried map[string]bool) {
	scanPartsDepth(raw, types, carried, 0)
}

func scanPartsDepth(raw json.RawMessage, types map[string]string, carried map[string]bool, depth int) {
	if len(raw) == 0 || depth > 4 {
		return
	}
	var parts []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return
	}
	for _, p := range parts {
		if m, ok := types[p.Type]; ok {
			carried[m] = true
		}
		scanPartsDepth(p.Content, types, carried, depth+1)
	}
}

// modalityGate returns the first carried modality (canonical sorted order,
// so the answer is deterministic when several are missing) that the
// resolved target does not declare, or "" when the request may proceed.
func modalityGate(endpoint string, body []byte, tgt *store.Target) string {
	var carried map[string]bool
	switch endpoint {
	case EpTranscriptions, EpTranslations:
		// #120 Decision 5: an upload to an STT endpoint IS audio input,
		// endpoint-level and unconditionally — the JSON scanners cannot (and
		// need not) parse multipart to know it. Speech claims nothing: its
		// input is text, and text is never blocked.
		carried = map[string]bool{store.ModalityAudio: true}
	case EpImageEdits, EpImageVariations:
		// #121 Decision 3: an upload to an image-editing endpoint IS image
		// input, same endpoint-level law as the STT audio claim above —
		// regardless of what the JSON scanners can read.
		carried = map[string]bool{store.ModalityImage: true}
	default:
		carried = carriedModalities(endpoint, body)
	}
	if len(carried) == 0 {
		return ""
	}
	var declared []string
	switch tgt.Kind {
	case store.TargetGroup:
		// Group union (permissive): the union over ELIGIBLE members — a
		// disabled or price-gated member is not on offer, so its
		// capabilities must not open the gate either.
		declared, _ = store.UnionModalities(tgt.Members,
			func(mem store.GroupMember) bool { return store.MemberEligible(mem.Model, mem.Backend) })
	default:
		if tgt.Model != nil {
			declared = tgt.Model.InputModalities
		}
	}
	set := make(map[string]bool, len(declared))
	for _, d := range declared {
		set[d] = true
	}
	// Canonical order (sorted enum minus text — text is never carried and
	// never blocked): audio, image, video.
	for _, m := range []string{store.ModalityAudio, store.ModalityImage, store.ModalityVideo} {
		if carried[m] && !set[m] {
			return m
		}
	}
	return ""
}

// writeModalityError answers the gate's refusal in the OpenAI error shape
// with a machine-readable code, so clients can branch on
// unsupported_modality instead of string-matching the message.
func writeModalityError(w http.ResponseWriter, modality string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error": map[string]string{
			"message": "model does not accept " + modality + " input",
			"type":    "invalid_request_error",
			"code":    "unsupported_modality",
		},
	})
}
