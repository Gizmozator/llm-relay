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
//     tokens and, on a hit, add a modality to a direction.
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
// at Fields (case-insensitively) and, when any Match token appears, adds
// Modality to Dir.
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
		// image IN — a vision LLM (image in, text out). 'vl' is the
		// llama.cpp/llava naming, 'mmproj' the vision projector file.
		{
			Fields:   []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:    []string{"vision", "vl", "mmproj", "multimodal"},
			Modality: ModalityImage,
			Dir:      dirIn,
		},
		// image OUT — generation (text in, image out).
		{
			Fields:   []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:    []string{"sd", "stable-diffusion", "sd-turbo", "flux", "dall-e", "imagen", "sd-cpp"},
			Modality: ModalityImage,
			Dir:      dirOut,
		},
		// audio IN — transcription.
		{
			Fields:   []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:    []string{"whisper", "whispercpp", "transcription", "asr", "speech-to-text"},
			Modality: ModalityAudio,
			Dir:      dirIn,
		},
		// audio OUT — synthesis.
		{
			Fields:   []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:    []string{"tts", "kokoro", "text-to-speech", "speech-synth"},
			Modality: ModalityAudio,
			Dir:      dirOut,
		},
	},
}

// parseModalityEntry decodes one raw /v1/models entry for the crawler.
// Anything that is not a JSON object — empty, oversized, malformed, deeply
// nested junk the decoder refuses, a bare string — decodes to nil, which
// every reader below treats as "the engine declared nothing".
func parseModalityEntry(raw []byte) map[string]any {
	if len(raw) == 0 || len(raw) > maxModalityEntryBytes {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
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
// A plain path yields its string value, or the string elements of an array;
// a ".*" suffix yields the KEYS of the object there. Numbers, objects, mixed
// arrays and anything past the size bounds read as nothing.
func modalityFieldStrings(entry map[string]any, spec string) []string {
	keyMode := strings.HasSuffix(spec, ".*")
	v := lookupModalityPath(entry, strings.TrimSuffix(spec, ".*"))
	var out []string
	collect := func(s string) {
		if len(out) >= maxModalityScanValues || len(s) > maxModalityScanString {
			return
		}
		out = append(out, s)
	}
	switch t := v.(type) {
	case string:
		collect(t)
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				collect(s)
			}
		}
	case map[string]any:
		if keyMode {
			for k := range t {
				collect(k)
			}
		}
	}
	return out
}

// keywordModalityHits applies the KEYWORD rules. A malformed rule (unknown
// modality, missing direction, no fields or no match tokens) is inert rather
// than fatal — the table is pinned by TestModalityDetectionConfig, but a
// detector that trusted its own config would be one typo from a bad probe.
func keywordModalityHits(entry map[string]any) (in, out []string) {
	if entry == nil {
		return nil, nil
	}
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
			in = append(in, r.Modality)
		}
		if r.Dir == dirOut || r.Dir == dirBoth {
			out = append(out, r.Modality)
		}
	}
	// Sorted + deduped through the enum parser, so the tier's output is
	// deterministic whatever order the map keys came in.
	in, _ = ParseModalities(strings.Join(in, ","))
	out, _ = ParseModalities(strings.Join(out, ","))
	return in, out
}
