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
package store

import (
	"fmt"
	"sort"
	"strings"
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

// modalityEnum is the closed set, in canonical (sorted) order — the order
// ParseModalities and ModalitiesCSV produce, so stored CSV, JSON arrays
// and the gate's first-miss report are all deterministic.
var modalityEnum = []string{ModalityAudio, ModalityImage, ModalityText, ModalityVideo}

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
// Matching is a case-insensitive substring test on the model id: the
// markers with a leading dash match the separator literally ("-vision"
// hits "llava-vision", not "llavavision"), which keeps short markers from
// firing inside unrelated words. These are SEEDS only — they apply to new
// rows at discovery time, never to existing ones, and an admin edit
// outranks them forever.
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

// DetectModalities is the full detection pipeline for one model id, used by
// discovery (seeding new rows) and by the drawer's re-detect action:
// engine-declared fields win (filtered to the enum; a list that filters to
// nothing is "the engine said garbage", which is not a declaration), then
// the pinned name heuristics, then the text default — per direction, so an
// engine that declares only input still gets its output guessed.
// engineIn/engineOut arrive raw (any tokens); unknown ones are dropped.
func DetectModalities(name string, engineIn, engineOut []string) (in, out []string) {
	detect := func(engine []string, direction string) []string {
		if filtered, _ := ParseModalities(strings.Join(engine, ",")); len(filtered) > 0 {
			return filtered
		}
		lower := strings.ToLower(name)
		var hits []string
		for _, h := range modalityHeuristics {
			if h.direction == direction && strings.Contains(lower, h.marker) {
				hits = append(hits, h.modality)
			}
		}
		if len(hits) > 0 {
			// Heuristics EXTEND the text default (#119 ocr): a name-matched
			// model still takes text — llava-vl is text+image in, not
			// image-only. Only engine-declared lists are taken verbatim:
			// the engine knows, a substring match does not.
			set := map[string]bool{ModalityText: true}
			for _, h := range hits {
				set[h] = true
			}
			hits = hits[:0]
			for v := range set {
				hits = append(hits, v)
			}
			sort.Strings(hits)
			return hits
		}
		return []string{ModalityText}
	}
	return detect(engineIn, "in"), detect(engineOut, "out")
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
	merge := func(vals []string) []string {
		set := map[string]bool{}
		for _, v := range vals {
			set[v] = true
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
	return merge(inSet), merge(outSet)
}
