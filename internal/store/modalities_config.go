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
	// Match tokens are matched as case-insensitive WHOLE WORDS (#136): the
	// occurrence must sit at non-alphanumeric boundaries (see
	// containsModalityCue). Keep them specific: a keyword rule is a guess,
	// and a wrong guess is bounded by the manual override, not by this
	// matcher.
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
		// produce text, so the floor goes. #136: these tokens are matched at
		// WORD BOUNDARIES (see containsModalityCue) — an unanchored short cue
		// on free text is strictly worse here than in the additive table,
		// because an Exclusive hit DELETES the text floor: "imagen" used to
		// match every *imagenet* classifier and publish it as a generator.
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
// Absent, null, a string, an object is NOT a declaration and reads as unset —
// the same rule engineModalityList applied before #129. A MIXED or oversized
// array is different: it IS a declaration the crawler cannot honour, so it
// returns nil plus the reason why it was dropped (#136) — throwing a real
// engine declaration away in silence is the trail-less degradation the
// parseModalityEntry docblock forbids.
func modalityPathTokens(v any) ([]string, string) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, ""
	}
	if len(arr) > maxModalityScanValues {
		return nil, fmt.Sprintf("declared list exceeds %d elements: ignored", maxModalityScanValues)
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, "declared list mixes non-string elements: ignored"
		}
		out = append(out, s)
	}
	return out, ""
}

// declaredModalityPaths applies the PATH rules: for each direction, the first
// rule whose path yields enum-valid tokens fills it (later rules cannot add to
// or overwrite a filled direction — that is what keeps input_modalities ahead
// of supported_modalities).
//
// #136: a declaration that is THROWN AWAY is reported in `note` — a list whose
// every token is outside the fixed enum (["file"], a newer spelling), or a
// mixed/oversized list — but only when the direction it targeted ends up
// UNFILLED. A dropped list that a later rule filled anyway is noise, not a
// degradation; an unfilled direction silently falls through to the keyword
// and name tiers, and the operator deserves to know the engine did speak.
func declaredModalityPaths(entry map[string]any) (in, out []string, note string) {
	// Dropped declarations wait per direction; a direction that fills never
	// reports what fell before it.
	var droppedIn, droppedOut []string
	drop := func(dir, msg string) {
		if dir == dirIn || dir == dirBoth {
			droppedIn = append(droppedIn, msg)
		}
		if dir == dirOut || dir == dirBoth {
			droppedOut = append(droppedOut, msg)
		}
	}
	for _, r := range modalityDetection.Paths {
		raw, why := modalityPathTokens(lookupModalityPath(entry, r.Path))
		if why != "" {
			drop(r.Dir, r.Path+": "+why)
			continue
		}
		toks, unknown := ParseModalities(strings.Join(raw, ","))
		if len(toks) == 0 {
			if len(unknown) > 0 {
				drop(r.Dir, fmt.Sprintf("declared tokens outside the enum dropped: %s", strings.Join(unknown, ",")))
			}
			continue
		}
		if (r.Dir == dirIn || r.Dir == dirBoth) && len(in) == 0 {
			in = toks
		}
		if (r.Dir == dirOut || r.Dir == dirBoth) && len(out) == 0 {
			out = toks
		}
	}
	if len(in) == 0 {
		note = strings.Join(droppedIn, "; ")
	}
	if len(out) == 0 {
		if note != "" {
			note += "; "
		}
		note += strings.Join(droppedOut, "; ")
	}
	return in, out, note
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
// containsModalityCue reports whether the (already lowercased) value contains
// the cue as a WHOLE word: the bytes around the occurrence must not be
// alphanumeric (#136). Plain substring matching let short cues fire inside
// longer words on free-text fields — "imagen" matched every *imagenet*
// classifier, "vision" matched "envision", "sd"/"vl"/"asr" matched inside
// unrelated words — and on an EXCLUSIVE rule a false hit does not add a
// modality, it DELETES the text floor. Separators the engines actually use
// (dash, dot, slash, space, string edges) still count as boundaries, so
// "whisper" still fires on "whisper-large-v3" and "flux" on "flux.1-dev".
func containsModalityCue(lowered, cue string) bool {
	for i := 0; i+len(cue) <= len(lowered); {
		j := strings.Index(lowered[i:], cue)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(cue)
		before := j == 0 || !isCueWordByte(lowered[j-1])
		after := end == len(lowered) || !isCueWordByte(lowered[end])
		if before && after {
			return true
		}
		i = j + 1
	}
	return false
}

// isCueWordByte reports an alphanumeric ASCII byte; anything else (dash, dot,
// slash, space, non-ASCII) is a boundary.
func isCueWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func keywordModalityHits(entry map[string]any) (in, out []string) {
	if entry == nil {
		return nil, nil
	}
	// #136 (perf): resolve each distinct field spec ONCE per entry (the rules
	// all scan the same handful of fields — without this, one entry costs
	// rules × fields lookup walks and each map-valued field is re-collected
	// and re-sorted once per rule), values already lowercased. The Match
	// tokens are lowered once per entry too — the table is not frozen at
	// init: test harnesses swap rules into the global mid-run (fixture
	// injection, pinned by TestModalityDetectionRuleIsDataNotCode — a new
	// engine shape is config alone; no production code ever writes it), so
	// nothing derived from the table may assume a compile-time shape, but
	// per-entry resolution kills the re-lowering in the inner (value,
	// token) loop either way.
	fields := make(map[string][]string, 4)
	fieldVals := func(spec string) []string {
		if v, ok := fields[spec]; ok {
			return v
		}
		raw := modalityFieldStrings(entry, spec)
		lower := make([]string, len(raw))
		for i, s := range raw {
			lower[i] = strings.ToLower(s)
		}
		fields[spec] = lower
		return lower
	}
	rules := modalityDetection.Keywords
	matchLower := make([][]string, len(rules))
	for i, r := range rules {
		m := make([]string, len(r.Match))
		for j, tok := range r.Match {
			m[j] = strings.ToLower(tok)
		}
		matchLower[i] = m
	}
	var addIn, addOut, excIn, excOut []string
	for i, r := range rules {
		if !isKnownModality(r.Modality) || len(r.Match) == 0 || len(r.Fields) == 0 {
			continue
		}
		if r.Dir != dirIn && r.Dir != dirOut && r.Dir != dirBoth {
			continue
		}
		hit := false
		for _, f := range r.Fields {
			for _, lv := range fieldVals(f) {
				for _, m := range matchLower[i] {
					if containsModalityCue(lv, m) {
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
