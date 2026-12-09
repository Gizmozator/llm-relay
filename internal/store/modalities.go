// Modalities (ticket #119): the declared input/output capabilities of a
// catalog model. The enum is FIXED (text|image|video|audio) on purpose — a
// free-text field hides typos from the clients that read these values, a
// closed set turns every unknown token into a visible, ignorable thing.
//
// Storage is CSV ("text,image") on the models row: three tiny fixed values
// read whole-row with the model, so a join table would buy nothing. The
// parse/validate helpers here are the ONLY readers/writers of that CSV —
// every door (admin PATCH, owner PATCH, discovery seed, re-detect) goes
// through them, so sorted+deduped storage and the unknown-token rule hold
// everywhere at once.
//
// The detection pipeline is here; the ENGINE-SHAPE table it reads (the
// embedded path + keyword rules of #129) and its entry crawler live in
// modalities_config.go.
package store

import (
	"fmt"
	"runtime/debug"
	"sort"
	"strings"
	"unicode/utf8"
)

// The modality enum. Values are the wire spellings (OpenAI-aligned): they
// appear verbatim in /v1/models, the PATCH bodies and the gate's 400.
const (
	ModalityText  = "text"
	ModalityImage = "image"
	ModalityVideo = "video"
	ModalityAudio = "audio"
)

// modalitiesSource values: 'auto' = nobody chose (discovery seeded the
// values, or they are the plain default); 'manual' = an admin or owner set
// them. ANY admin/owner PATCH flips the pair to manual (Decision 5: "auto"
// must mean nobody chose); re-detect re-seeds and resets to auto.
const (
	ModalitiesAuto   = "auto"
	ModalitiesManual = "manual"
)

func isKnownModality(v string) bool {
	switch v {
	case ModalityText, ModalityImage, ModalityVideo, ModalityAudio:
		return true
	}
	return false
}

// ParseModalities splits a stored CSV into a sorted, deduped set of known
// tokens. Unknown tokens are returned separately, verbatim: they are still
// displayed (a corrupt value must be visible, not silently deleted) but
// never matched — the gate and the catalog only ever read `known`.
func ParseModalities(csv string) (known, unknown []string) {
	// Non-nil empties: a row whose column is '' must serialize as [] on
	// /v1/models, never null (the arrays are ALWAYS-present fields —
	// #119 ocr / reviewer gap 2).
	known, unknown = []string{}, []string{}
	seen := map[string]bool{}
	for _, part := range strings.Split(csv, ",") {
		p := strings.TrimSpace(part)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if isKnownModality(p) {
			known = append(known, p)
		} else {
			unknown = append(unknown, p)
		}
	}
	sort.Strings(known)
	sort.Strings(unknown)
	return known, unknown
}

// ValidateModalities is the door check: every value must be in the enum,
// else ErrInvalid (→ 400) naming the field and the closed set.
func ValidateModalities(field string, values []string) error {
	for _, v := range values {
		if !isKnownModality(v) {
			return fmt.Errorf("%w: %s must be a subset of text, image, video, audio (bad value %q)",
				ErrInvalid, field, v)
		}
	}
	return nil
}

// ModalitiesCSV validates a client/engine list and serializes it to the
// stored form (sorted, deduped; empty list → empty CSV, which parses back
// to the empty set — the gate still admits text, Decision 3).
func ModalitiesCSV(values []string) (string, error) {
	set := map[string]bool{}
	for _, v := range values {
		if !isKnownModality(v) {
			return "", fmt.Errorf("%w: value %q is not a modality (text, image, video, audio)", ErrInvalid, v)
		}
		set[v] = true
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return strings.Join(out, ","), nil
}

// modalityHeuristics is THE name-heuristics table (ticket #119 owner
// addendum: "the table lives in ONE place and every entry is test-pinned").
// Matching is a case-insensitive SUBSTRING test on the lowercased id —
// stated plainly since #257 adjudicated this comment against the code:
// there is NO delimiter requirement. The two markers carrying a leading dash
// ("-vision", "-audio") match that separator literally, so those alone
// cannot fire mid-word; every other marker fires anywhere its letters
// appear adjacently — "sd" inside an "sdpa"-shaped id, "vl" inside a
// concatenated family name ("internvl"), "tts" inside "gtts-*". The
// limitation is ACCEPTED, not overlooked: delimiter-aware matching would
// miss the genuine seeds concatenation hides (there is no dashed "vl" in
// "internvl2"), and the blast radius is bounded three ways — these are
// SEEDS only (they apply to new rows at discovery time, never to existing
// ones), an admin edit outranks them forever, and the drawer's re-detect
// re-runs detection on demand.
var modalityHeuristics = []struct {
	marker    string
	direction string // "in" or "out"
	modality  string
}{
	{"whisper", "in", ModalityAudio},
	{"-vision", "in", ModalityImage},
	{"vl", "in", ModalityImage},
	{"tts", "out", ModalityAudio},
	{"-audio", "out", ModalityAudio},
	{"speech", "out", ModalityAudio},
	{"sd", "out", ModalityImage},
	{"sdxl", "out", ModalityImage},
	{"flux", "out", ModalityImage},
	{"dall-e", "out", ModalityImage},
	{"imagen", "out", ModalityImage},
}

// DetectModalitiesByName is the NO-ENTRY variant of the pipeline: it knows the
// explicit engine lists a caller may already have read, the pinned name
// heuristics and the text default — and nothing else. It has no production
// caller (#129 ocr 3): discovery and re-detect hold the raw entry JSON and use
// DetectEntryModalities, which adds the PATH and KEYWORD tiers. Callers that
// have the entry MUST use that one; this exists for the heuristics tier's own
// pins and for any future caller that genuinely has only a name.
// engineIn/engineOut arrive raw (any tokens); unknown ones are dropped, and a
// list that filters to nothing is "the engine said garbage", not a
// declaration.
func DetectModalitiesByName(name string, engineIn, engineOut []string) (in, out []string) {
	return detectModalityPair(name, engineIn, engineOut, nil, nil)
}

// crawlModalityEntry runs the two entry tiers over a decoded entry. It is a
// var so a test can make it panic and prove the containment in
// DetectEntryModalities is real (#129 ocr 3); production only ever runs this
// one implementation. `note` carries a dropped engine declaration from the
// PATH tier (#136) — see declaredModalityPaths.
var crawlModalityEntry = func(decoded map[string]any) (pathIn, pathOut, kwIn, kwOut []string, note string) {
	pathIn, pathOut, note = declaredModalityPaths(decoded)
	kwIn, kwOut = keywordModalityHits(decoded)
	return pathIn, pathOut, kwIn, kwOut, note
}

// DetectEntryModalities is the full pipeline for one raw /v1/models entry
// (#129), used by discovery when it seeds new rows and by the drawer's
// re-detect. Per direction, in order:
//
//  1. engine-declared PATH tokens (modalityDetection.Paths) — verbatim;
//  2. KEYWORD rules over the entry (modalityDetection.Keywords) — an
//     ADDITIVE cue extends the text floor (a vision LLM reads text and
//     image), an EXCLUSIVE cue replaces it on its own side (a whisper's
//     input is audio, a generator's output is image);
//  3. the pinned name heuristics;
//  4. the text default.
//
// `entry` is the entry's raw JSON; anything unparseable reads as "nothing
// declared" and the pipeline falls through to 3. Detection is a PROPOSAL made
// during a probe, so it can never fail one: no input makes it panic, and a
// surprise anywhere in the crawler degrades to "the engine said nothing".
//
// degrade is "" when the tiers got a fair chance at the entry, and a
// human-readable reason when they did not (#129 ocr2 1 and 3):
//
//   - the entry could not be decoded at all (oversized, invalid JSON, not an
//     object) — the tiers read nothing because there was nothing to read;
//   - the crawler panicked — the reason names the panic value and a bounded
//     stack excerpt, because "it degraded" is not something an operator can
//     act on;
//   - the engine DID declare a direction but the declaration had to be
//     dropped (#136): every token outside the fixed enum, or a mixed or
//     oversized list — the direction fell through to the keyword and name
//     tiers instead of being honoured.
//
// A degradation is not a failure: the pair is still safe to propose (heuristics
// beat a hole in the catalog). The CALLER decides what it is worth saying,
// because internal/store has no logger and the probe that owns this answer does.
func DetectEntryModalities(name string, entry []byte) (in, out []string, degrade string) {
	var pathIn, pathOut, kwIn, kwOut []string
	decoded, degrade := parseModalityEntry(entry)
	func() {
		defer func() {
			if r := recover(); r != nil {
				degrade = appendDegrade(degrade, crawlerPanicNote(r))
			}
		}()
		var note string
		pathIn, pathOut, kwIn, kwOut, note = crawlModalityEntry(decoded)
		degrade = appendDegrade(degrade, note)
	}()
	in, out = detectModalityPair(name, pathIn, pathOut, kwIn, kwOut)
	return in, out, degrade
}

// appendDegrade joins one more reason into the human-readable degrade string
// ("" is the "nothing to report" sentinel, so the first reason rides alone).
func appendDegrade(degrade, note string) string {
	if note == "" {
		return degrade
	}
	if degrade == "" {
		return note
	}
	return degrade + "; " + note
}

// maxModalityPanicStack bounds the stack excerpt that leaves the recover: long
// enough to name the frame that broke, short enough for one log line.
const maxModalityPanicStack = 500

// truncateFlat cuts s to at most max bytes WITHOUT splitting a multi-byte
// UTF-8 rune (#136): byte-slicing at the cap can cut a rune in half (Go
// identifiers and paths are not guaranteed ASCII), which would put an
// invalid sequence into the log line and into anything that later
// re-encodes it as JSON. Back off to the last rune start at or before the
// cap — the bound stays honest and the output valid.
func truncateFlat(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// crawlerPanicNote turns a recovered value into the degradation reason the
// caller logs. The stack is flattened to one line (log lines are one line) and
// truncated: the panic value alone ("runtime error: invalid memory address")
// almost never names the frame, and a trail nobody can read is not a trail.
func crawlerPanicNote(r any) string {
	flat := strings.Join(strings.Fields(string(debug.Stack())), " ")
	flat = truncateFlat(flat, maxModalityPanicStack)
	return fmt.Sprintf("crawler panic: %v [stack: %s]", r, flat)
}

// detectModalityPair runs the per-direction chain for both directions.
func detectModalityPair(name string, pathIn, pathOut, kwIn, kwOut []string) (in, out []string) {
	return detectOneDirection(name, dirIn, pathIn, kwIn), detectOneDirection(name, dirOut, pathOut, kwOut)
}

// detectOneDirection resolves one direction: explicit engine tokens verbatim,
// else the keyword tier (already floor-resolved), else the name heuristics,
// else text.
func detectOneDirection(name, direction string, engine, keyword []string) []string {
	if filtered, _ := ParseModalities(strings.Join(engine, ",")); len(filtered) > 0 {
		return filtered
	}
	if len(keyword) > 0 {
		// The keyword tier resolved its own text floor (an additive cue kept
		// it, an exclusive cue dropped it — see keywordModalityHits), so its
		// set is taken as written and the name heuristics do not run for this
		// direction.
		return keyword
	}
	var hits []string
	lower := strings.ToLower(name)
	for _, h := range modalityHeuristics {
		if h.direction == direction && strings.Contains(lower, h.marker) {
			hits = append(hits, h.modality)
		}
	}
	if len(hits) > 0 {
		// Name-heuristic hits EXTEND the text default (#119 ocr): a match
		// proves the extra modality, never that text went away — llava-vl is
		// text+image in, a whisper still answers in text. Only engine-declared
		// lists are taken verbatim: the engine knows, a substring match does
		// not.
		set := map[string]bool{ModalityText: true}
		for _, h := range hits {
			if isKnownModality(h) {
				set[h] = true
			}
		}
		out := make([]string, 0, len(set))
		for v := range set {
			out = append(out, v)
		}
		sort.Strings(out)
		return out
	}
	return []string{ModalityText}
}

// UnionModalities folds a group's declared modalities: the union over the
// members `keep` accepts (callers pass the enabled/eligible predicate — a
// disabled member's capabilities are not on offer). An empty fold is
// text/text: a group with nothing counted advertises the honest default,
// never an empty set.
func UnionModalities(members []GroupMember, keep func(GroupMember) bool) (in, out []string) {
	var inSet, outSet []string
	for _, mem := range members {
		if keep != nil && !keep(mem) {
			continue
		}
		if mem.Model == nil {
			continue
		}
		inSet = append(inSet, mem.Model.InputModalities...)
		outSet = append(outSet, mem.Model.OutputModalities...)
	}
	return modalitySet(inSet), modalitySet(outSet)
}

// MergeModalities folds the union over stored CSV lists (ticket #147): the
// same fold UnionModalities does, one level down — it reads the stored
// "text,image" form instead of already-parsed model rows, which is what the
// spoke group publish fold has in hand (it merges SQL columns, not loaded
// models). Unknown tokens are dropped (the wire and the gate read the closed
// enum), and an empty fold is the text default.
func MergeModalities(csvs []string) []string {
	var vals []string
	for _, csv := range csvs {
		known, _ := ParseModalities(csv)
		vals = append(vals, known...)
	}
	return modalitySet(vals)
}

// modalitySet is the shared tail of both folds: sort + dedupe down to the
// known enum and apply the text floor, so a fold that says nothing still
// says "text" out loud. One implementation keeps UnionModalities (the local
// group view) and MergeModalities (the federation wire) from drifting.
func modalitySet(vals []string) []string {
	set := map[string]bool{}
	for _, v := range vals {
		if isKnownModality(v) {
			set[v] = true
		}
	}
	if len(set) == 0 {
		return []string{ModalityText}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
