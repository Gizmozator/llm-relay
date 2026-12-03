// The EMBEDDED modality detection config (#129) plus the generic extractor
// that reads a /v1/models entry through it.
//
// Engines declare model capabilities in whatever shape their author picked.
// OpenAI-aligned engines put input_modalities / output_modalities on the
// entry itself; a llama.cpp-style (halogen) server nests them under
// "architecture"; Lemonade has no arrays at all and implies modality from
// `labels`, a `recipe` name and the presence of a vision-projector
// checkpoint. #119 read three hardcoded top-level fields, so the last two
// shapes fell through to the name heuristics and landed on text/text. The read
// is now DATA: the table below is compiled into the binary and the extractor
// is generic, so supporting a new engine shape is one table entry + one test,
// never a change to the algorithm.
//
// Compiled-in ON PURPOSE (owner decision on #129): no admin-editable settings
// key, no migration, no UI. A maintainer extends it by PR, with the real
// engine in hand to test against.
//
// Two rule kinds, evaluated per model-listing entry, engine-declared first:
//
//   - PATH rules read engine-declared tokens at a dot-path of the entry.
//     They are ordered and the FIRST rule whose path yields valid tokens fills
//     its direction, so a specific field outranks a general one listed after
//     it (input_modalities before supported_modalities).
//   - KEYWORD rules are the heuristic tier for engines that declare nothing
//     readable: they scan the string values at the named fields for match
//     tokens and, on a hit, put a modality on a direction. A cue is either
//     ADDITIVE (adds to the text floor — a vision LLM still reads text) or
//     EXCLUSIVE (the cue is that side's whole capability — a whisper's input
//     is audio, a generator's output is image). See modalityKeywordRule.
//
// DIRECTION IS MANDATORY (#129 owner refinement): every modality a rule
// discovers lands on one named side, never on both by default. `both` exists
// only for genuinely bidirectional engine declarations (an engine describing
// itself with one list). A bare ambiguous word ('image', 'audio') is NOT a cue
// anywhere in this table — the context decides: 'vision' means image IN, 'sd'
// means image OUT, 'whisper' means audio IN, 'tts' means audio OUT.
//
// Everything here is TOTAL: a missing, wrong-typed, oversized or absurdly
// nested field reads as "the engine said nothing" and never fails the probe
// (same tolerance the probe already applies to engine meta, #37).
package store

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Rule direction values. The name heuristics table (modalities.go) uses the
// same "in"/"out" vocabulary.
const (
	dirIn   = "in"
	dirOut  = "out"
	dirBoth = "both"
)

// Bounds on the crawler. Detection runs inside a backend probe: an engine
// that answers with a megabyte of junk must cost nothing, not memory or time,
// and must never be able to recurse the relay into an overflow.
const (
	// maxModalityEntryBytes caps the entry JSON one detection call will
	// parse. The probe already caps the whole /v1/models body (4 MiB); this
	// bounds a single pathological entry.
	maxModalityEntryBytes = 1 << 20
	// maxModalityPathDepth bounds a rule's dot-path in segments.
	maxModalityPathDepth = 6
	// maxModalityScanValues caps how many strings one field read collects,
	// so a 100k-element array cannot make discovery crawl all of it.
	maxModalityScanValues = 64
	// maxModalityScanElements bounds how many array elements or object entries
	// one field read LOOKS AT, collectable or not: a field of 100k numbers or
	// 100k over-long strings must stop at a bound too (#129 ocr 4). Well above
	// any real label/checkpoint set, so it only ever fires on junk.
	maxModalityScanElements = 256
	// maxModalityScanString caps the length of a scanned string: a megabyte
	// of base64 sitting in a crawled field is not a modality cue.
	maxModalityScanString = 4096
)

// modalityPathRule reads engine-declared modality tokens from one dot-path of
// a /v1/models entry. Path rules are evaluated in table order and the first
// one that yields tokens fills its direction.
type modalityPathRule struct {
	// Path is a dot-path into the entry JSON ("architecture.input_modalities").
	// Keys containing dots are not addressable; depth is bounded.
	Path string
	// Dir is dirIn, dirOut or dirBoth. The path itself names the direction,
	// so there is no guessing here.
	Dir string
}

// modalityKeywordRule is the heuristic tier: it scans the STRING values found
// at Fields (case-insensitively) and, when any Match token appears, puts
// Modality on Dir.
type modalityKeywordRule struct {
	// Fields are dot-paths whose string values are scanned: a string yields
	// itself, an array yields its string elements. A path ending in ".*"
	// scans the KEYS of the object at that path (Lemonade's checkpoints: the
	// key "mmproj" is the cue, its value is a file path).
	Fields []string
	// Match tokens are matched as case-insensitive substrings. Keep them
	// specific: a keyword rule is a guess, and a wrong guess is bounded by
	// the manual override, not by this matcher.
	Match []string
	// Modality must be one of the enum values (pinned by
	// TestModalityDetectionConfig).
	Modality string
	// Dir is REQUIRED (dirIn | dirOut; dirBoth only for a genuinely
	// bidirectional cue). An empty dir makes the rule inert.
	Dir string
	// Exclusive says the cue describes a SPECIALIZED PIPELINE: when it fires,
	// that direction's capability IS the cue modality and the text floor is
	// dropped for it (#129 review B1 — a whisper's input is audio, not
	// audio+text; a generator's output is image, not image+text). Left false
	// the cue is ADDITIVE: it adds its modality to the text floor, which is
	// what a cue on a text model means (a vision LLM takes text AND image).
	Exclusive bool
}

// modalityDetection is THE detection table. It lives in one place and every
// entry is test-pinned (TestModalityDetectionConfig), same rule as the name
// heuristics table above it.
var modalityDetection = struct {
	Paths    []modalityPathRule
	Keywords []modalityKeywordRule
}{
	Paths: []modalityPathRule{
		// OpenAI-aligned: the entry names its own directions.
		{Path: "input_modalities", Dir: dirIn},
		{Path: "output_modalities", Dir: dirOut},
		// halogen / llama.cpp model-card convention: nested one level.
		{Path: "architecture.input_modalities", Dir: dirIn},
		{Path: "architecture.output_modalities", Dir: dirOut},
		// One list for both directions — the only genuinely bidirectional
		// shape, listed LAST so a specific field always wins.
		{Path: "supported_modalities", Dir: dirBoth},
	},
	Keywords: []modalityKeywordRule{
		// Every rule scans the same four places: the human labels, the
		// engine's recipe name, the model id, and the checkpoint keys.
		//
		// ADDITIVE vs EXCLUSIVE is the #129 review B1 line: a cue on a text
		// model ADDS a modality to the text floor, a cue that names a
		// SPECIALIZED pipeline replaces the floor on its side. The four net
		// effects the owner pinned: vision LLM in{text,image}/out{text},
		// image generation in{text}/out{image}, whisper in{audio}/out{text},
		// TTS in{text}/out{audio}.
		//
		// image IN — a vision LLM (image in, text out), so text stays: this is
		// the additive case. 'vl' is the llama.cpp/llava naming, 'mmproj' the
		// vision projector file.
		{
			Fields:   []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:    []string{"vision", "vl", "mmproj", "multimodal"},
			Modality: ModalityImage,
			Dir:      dirIn,
		},
		// image OUT — generation (text in, image out): the model does not
		// produce text, so the floor goes.
		{
			Fields:    []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"sd", "stable-diffusion", "sd-turbo", "flux", "dall-e", "imagen", "sd-cpp"},
			Modality:  ModalityImage,
			Dir:       dirOut,
			Exclusive: true,
		},
		// audio IN — transcription: it does not read text.
		{
			Fields:    []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"whisper", "whispercpp", "transcription", "asr", "speech-to-text"},
			Modality:  ModalityAudio,
			Dir:       dirIn,
			Exclusive: true,
		},
		// audio OUT — synthesis: it does not answer in text.
		{
			Fields:    []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"tts", "kokoro", "text-to-speech", "speech-synth"},
			Modality:  ModalityAudio,
			Dir:       dirOut,
			Exclusive: true,
		},
	},
}

// parseModalityEntry decodes one raw /v1/models entry for the crawler and
// reports WHY it could not be read. The reason is "" when there is nothing to
// report — a clean entry, or no entry at all (empty raw: the engine simply did
// not describe this id, which is not a degradation). A non-empty reason means
// the tiers were given nothing to read (#129 ocr2 1): an oversized entry,
// invalid JSON, or a value that is not an object. Every reader below treats a
// nil map as "nothing declared", so without this reason the row would be seeded
// from the name heuristics with no trail — the exact silent degradation this
// change set out to close.
func parseModalityEntry(raw []byte) (map[string]any, string) {
	if len(raw) == 0 {
		return nil, ""
	}
	if len(raw) > maxModalityEntryBytes {
		return nil, fmt.Sprintf("entry not decodable (%d bytes, over the %d byte cap)", len(raw), maxModalityEntryBytes)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, "entry not decodable (invalid JSON)"
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, "entry not decodable (not a JSON object)"
	}
	return m, ""
}

// lookupModalityPath walks a dot-path into a decoded entry. A missing
// segment, a non-object in the middle of the path, or a path deeper than the
// bound all read as nil.
func lookupModalityPath(entry map[string]any, path string) any {
	if entry == nil || path == "" {
		return nil
	}
	parts := strings.Split(path, ".")
	if len(parts) > maxModalityPathDepth {
		return nil
	}
	var cur any = entry
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[p]
		if !ok {
			return nil
		}
	}
	return cur
}

// modalityPathTokens reads one declared token list: a JSON array of strings.
// Absent, null, a string, an object, a mixed or oversized array is NOT a
// declaration and reads as unset — the same rule engineModalityList applied
// before #129.
func modalityPathTokens(v any) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 || len(arr) > maxModalityScanValues {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

// declaredModalityPaths applies the PATH rules: for each direction, the first
// rule whose path yields enum-valid tokens fills it (later rules cannot add to
// or overwrite a filled direction — that is what keeps input_modalities ahead
// of supported_modalities).
func declaredModalityPaths(entry map[string]any) (in, out []string) {
	for _, r := range modalityDetection.Paths {
		toks, _ := ParseModalities(strings.Join(modalityPathTokens(lookupModalityPath(entry, r.Path)), ","))
		if len(toks) == 0 {
			continue
		}
		if (r.Dir == dirIn || r.Dir == dirBoth) && len(in) == 0 {
			in = toks
		}
		if (r.Dir == dirOut || r.Dir == dirBoth) && len(out) == 0 {
			out = toks
		}
	}
	return in, out
}

// modalityFieldStrings collects the strings one keyword field spec points at.
// A plain path yields its string value, the string elements of an array, or —
// for an OBJECT-valued field — its string VALUES: engines disagree about
// whether "labels" is an array or a mapping, and both spellings must yield
// their cues (#129 ocr 5). A ".*" suffix instead yields the KEYS of the object
// there (Lemonade's checkpoints: the key "mmproj" is the cue, its value is a
// file path), so a mapping whose cues live in its keys needs a ".*" spec.
// Numbers, booleans, nested objects/arrays and anything past the size bounds
// read as nothing.
//
// Both walks STOP at the bound instead of dropping elements and walking on:
// the cap exists so a 100k-element field cannot be traversed once per field
// per rule, and an element budget covers the case where nothing is collectable
// at all (all numbers, all over-long strings) (#129 ocr 4). There is no deeper
// walk — a nested object or array inside a field is one element, not a
// subtree.
func modalityFieldStrings(entry map[string]any, spec string) []string {
	keyMode := strings.HasSuffix(spec, ".*")
	v := lookupModalityPath(entry, strings.TrimSuffix(spec, ".*"))
	var out []string
	// full reports whether either bound has been hit: enough strings collected
	// (the useful bound) or enough elements looked at (the hostile one).
	full := func(looked int) bool {
		return len(out) >= maxModalityScanValues || looked >= maxModalityScanElements
	}
	add := func(s string) {
		if len(s) <= maxModalityScanString {
			out = append(out, s)
		}
	}
	switch t := v.(type) {
	case string:
		add(t)
	case []any:
		for i, e := range t {
			if full(i) {
				break
			}
			if s, ok := e.(string); ok {
				add(s)
			}
		}
	case map[string]any:
		// The bound can cut a map walk, and Go randomises map iteration — so
		// the keys are sorted first. Dedup and sorting only make the RESULT of
		// a partial walk deterministic; without the sort the walk itself decides
		// whether a cue is seen at all, and the same entry could detect two
		// different ways on two runs, which makes a re-detect irreproducible
		// (#129 ocr2 2). Sorting touches every key (the bound stops the WALK,
		// not the decode that already built this map), and it only ever matters
		// on junk: a real label or checkpoint set is a handful of entries.
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if full(i) {
				break
			}
			if keyMode {
				add(k)
				continue
			}
			if s, ok := t[k].(string); ok {
				add(s)
			}
		}
	}
	return out
}

// keywordModalityHits applies the KEYWORD rules and resolves the text floor
// per direction, so what it returns is that direction's finished keyword-tier
// set (or nil — "no cue", which lets the name heuristics run):
//
//   - an ADDITIVE cue (Exclusive=false) ADDS its modality to the text floor:
//     a vision LLM reads text AND image;
//   - an EXCLUSIVE cue (Exclusive=true) says the pipeline on that side has
//     exactly one modality, so the floor is dropped and the set is the
//     exclusive cues (plus any additive cue that also fired): a whisper's
//     input is audio, a generator's output is image (#129 review B1).
//
// Exclusive wins when both fire on one direction — a model that transcribes
// audio does not start reading text on that side just because it also carries
// a vision label — and the additive cue still survives inside the set.
//
// A malformed rule (unknown modality, missing direction, no fields or no match
// tokens) is inert rather than fatal — the table is pinned by
// TestModalityDetectionConfig, but a detector that trusted its own config would
// be one typo from a bad probe.
func keywordModalityHits(entry map[string]any) (in, out []string) {
	if entry == nil {
		return nil, nil
	}
	var addIn, addOut, excIn, excOut []string
	for _, r := range modalityDetection.Keywords {
		if !isKnownModality(r.Modality) || len(r.Match) == 0 || len(r.Fields) == 0 {
			continue
		}
		if r.Dir != dirIn && r.Dir != dirOut && r.Dir != dirBoth {
			continue
		}
		hit := false
		for _, f := range r.Fields {
			for _, v := range modalityFieldStrings(entry, f) {
				lv := strings.ToLower(v)
				for _, m := range r.Match {
					if strings.Contains(lv, strings.ToLower(m)) {
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
			if hit {
				break
			}
		}
		if !hit {
			continue
		}
		if r.Dir == dirIn || r.Dir == dirBoth {
			if r.Exclusive {
				excIn = append(excIn, r.Modality)
			} else {
				addIn = append(addIn, r.Modality)
			}
		}
		if r.Dir == dirOut || r.Dir == dirBoth {
			if r.Exclusive {
				excOut = append(excOut, r.Modality)
			} else {
				addOut = append(addOut, r.Modality)
			}
		}
	}
	// Sorted + deduped through the enum parser, so the tier's output is
	// deterministic whatever order the map keys came in.
	resolve := func(add, exc []string) []string {
		if len(exc) == 0 && len(add) == 0 {
			return nil
		}
		vals := append(append([]string{}, exc...), add...)
		if len(exc) == 0 {
			// Nothing specialized fired: this is a text model that gained a
			// modality, so the floor stands (#119 ocr).
			vals = append(vals, ModalityText)
		}
		set, _ := ParseModalities(strings.Join(vals, ","))
		return set
	}
	return resolve(addIn, excIn), resolve(addOut, excOut)
}
