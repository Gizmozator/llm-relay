// The detection table pin (#129), same idiom as the name-heuristics pin above
// it: the table lives in ONE place and every entry is pinned literally, so a
// rule added, dropped or retyped fails loudly. On top of the literal pin it
// checks the table is WELL-FORMED (every rule names a direction, a real
// modality, a reachable path) — a typo in a compiled-in table is invisible
// otherwise, because a rule that never matches simply looks like an engine
// that declares nothing.
//
// The second test is the ticket's extensibility pin: a NEW engine shape is
// supported by adding a CONFIG ENTRY and a test, with no change to the
// detection algorithm. It appends rules for a shape the seed table does not
// know and asserts they take effect.
package store

import (
	"reflect"
	"strings"
	"testing"
)

func TestModalityDetectionConfig(t *testing.T) {
	wantPaths := []modalityPathRule{
		{"input_modalities", dirIn},
		{"output_modalities", dirOut},
		{"architecture.input_modalities", dirIn},
		{"architecture.output_modalities", dirOut},
		{"supported_modalities", dirBoth},
	}
	if !reflect.DeepEqual(modalityDetection.Paths, wantPaths) {
		t.Errorf("path rules drifted:\n got %v\nwant %v", modalityDetection.Paths, wantPaths)
	}
	wantKeywords := []modalityKeywordRule{
		{[]string{"labels", "recipe", "id", "checkpoints.*"},
			[]string{"vision", "vl", "mmproj", "multimodal"}, ModalityImage, dirIn},
		{[]string{"labels", "recipe", "id", "checkpoints.*"},
			[]string{"sd", "stable-diffusion", "sd-turbo", "flux", "dall-e", "imagen", "sd-cpp"},
			ModalityImage, dirOut},
		{[]string{"labels", "recipe", "id", "checkpoints.*"},
			[]string{"whisper", "whispercpp", "transcription", "asr", "speech-to-text"},
			ModalityAudio, dirIn},
		{[]string{"labels", "recipe", "id", "checkpoints.*"},
			[]string{"tts", "kokoro", "text-to-speech", "speech-synth"}, ModalityAudio, dirOut},
	}
	if !reflect.DeepEqual(modalityDetection.Keywords, wantKeywords) {
		t.Errorf("keyword rules drifted:\n got %v\nwant %v", modalityDetection.Keywords, wantKeywords)
	}

	// Well-formedness, independent of the literal pin above.
	for i, r := range modalityDetection.Paths {
		if r.Path == "" || r.Dir == "" {
			t.Errorf("path rule %d (%q): path and dir are required", i, r.Path)
		}
		if r.Dir != dirIn && r.Dir != dirOut && r.Dir != dirBoth {
			t.Errorf("path rule %d (%q): dir %q is not in|out|both", i, r.Path, r.Dir)
		}
		if parts := strings.Split(r.Path, "."); len(parts) > maxModalityPathDepth {
			t.Errorf("path rule %d (%q): %d segments, over the bound of %d",
				i, r.Path, len(parts), maxModalityPathDepth)
		} else {
			for _, p := range parts {
				if p == "" {
					t.Errorf("path rule %d (%q): empty segment", i, r.Path)
				}
			}
		}
	}
	for i, r := range modalityDetection.Keywords {
		if r.Dir != dirIn && r.Dir != dirOut && r.Dir != dirBoth {
			t.Errorf("keyword rule %d: dir is REQUIRED and must be in|out|both, got %q", i, r.Dir)
		}
		if !isKnownModality(r.Modality) {
			t.Errorf("keyword rule %d: modality %q is outside the enum", i, r.Modality)
		}
		if len(r.Fields) == 0 || len(r.Match) == 0 {
			t.Errorf("keyword rule %d: needs fields and match tokens", i)
		}
		for _, f := range r.Fields {
			path := strings.TrimSuffix(f, ".*")
			if path == "" || len(strings.Split(path, ".")) > maxModalityPathDepth {
				t.Errorf("keyword rule %d: field %q is empty or past the depth bound", i, f)
			}
		}
		for _, m := range r.Match {
			if strings.ToLower(m) != m {
				t.Errorf("keyword rule %d: match token %q should be written lowercase (matching is case-insensitive)", i, m)
			}
		}
	}
	// The owner's direction rule (#129): the seed table guesses a DIRECTION
	// for every cue it knows, and it never guesses "both" — a bidirectional
	// keyword cue would mean a word that means the same thing on both sides,
	// and none of these is one.
	for i, r := range modalityDetection.Keywords {
		if r.Dir == dirBoth {
			t.Errorf("keyword rule %d: a seeded keyword rule must name ONE direction (got both)", i)
		}
	}
}

// #129 acceptance: "a new engine shape is supported by ADDING A CONFIG ENTRY +
// A TEST, with NO change to the detection algorithm". This test is the proof:
// it appends one path rule and one keyword rule for a shape the seed table
// has never seen (a fictional "freenet" engine), and the detector reads it
// correctly with nothing else touched. The table is restored on cleanup —
// compiled-in means compiled-in, and a test must not leave it changed.
func TestModalityDetectionRuleIsDataNotCode(t *testing.T) {
	savePaths := append([]modalityPathRule(nil), modalityDetection.Paths...)
	saveKeywords := append([]modalityKeywordRule(nil), modalityDetection.Keywords...)
	t.Cleanup(func() {
		modalityDetection.Paths = savePaths
		modalityDetection.Keywords = saveKeywords
	})

	// Before: the shape means nothing to the detector.
	entry := []byte(`{"id":"fn-1","freenet":{"modes":{"in":["text","video"],"out":["text"]}},` +
		`"tags":["voicebox-mini"]}`)
	in, out := DetectEntryModalities("fn-1", entry)
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Fatalf("unknown shape = %v/%v, want text/text before the rules exist", in, out)
	}

	// Add the rules — this is all a new engine needs.
	modalityDetection.Paths = append(modalityDetection.Paths,
		modalityPathRule{Path: "freenet.modes.in", Dir: dirIn},
		modalityPathRule{Path: "freenet.modes.out", Dir: dirOut})
	modalityDetection.Keywords = append(modalityDetection.Keywords,
		modalityKeywordRule{Fields: []string{"tags"}, Match: []string{"voicebox"},
			Modality: ModalityAudio, Dir: dirOut})

	in, out = DetectEntryModalities("fn-1", entry)
	if strings.Join(in, ",") != "text,video" || strings.Join(out, ",") != "text" {
		t.Errorf("after the path rules = %v/%v, want [text,video]/[text]", in, out)
	}
	// The keyword rule fires on an entry with no declared lists at all.
	in, out = DetectEntryModalities("fn-2", []byte(`{"id":"fn-2","tags":["voicebox-mini"]}`))
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "audio,text" {
		t.Errorf("keyword rule = %v/%v, want [text]/[audio,text]", in, out)
	}
	// And it is still direction-pinned: the cue adds audio OUT only.
	if strings.Contains(strings.Join(in, ","), "audio") {
		t.Errorf("the new rule leaked audio into input: %v", in)
	}
}

// A malformed rule must be inert, never fatal: the detector does not trust its
// own table (the pin above checks it, but a bad probe is worse than a bad
// guess).
func TestModalityDetectionMalformedRulesAreInert(t *testing.T) {
	savePaths := append([]modalityPathRule(nil), modalityDetection.Paths...)
	saveKeywords := append([]modalityKeywordRule(nil), modalityDetection.Keywords...)
	t.Cleanup(func() {
		modalityDetection.Paths = savePaths
		modalityDetection.Keywords = saveKeywords
	})
	modalityDetection.Keywords = []modalityKeywordRule{
		{Fields: []string{"labels"}, Match: []string{"chat"}, Modality: "holo", Dir: dirIn},
		{Fields: []string{"labels"}, Match: []string{"chat"}, Modality: ModalityVideo, Dir: ""},
		{Fields: nil, Match: []string{"chat"}, Modality: ModalityVideo, Dir: dirIn},
		{Fields: []string{"labels"}, Match: nil, Modality: ModalityVideo, Dir: dirIn},
		{Fields: []string{"nope.*"}, Match: []string{"chat"}, Modality: ModalityVideo, Dir: dirIn},
	}
	modalityDetection.Paths = []modalityPathRule{
		{Path: "", Dir: dirIn},
		{Path: "a.b.c.d.e.f.g", Dir: dirIn},
		{Path: "input_modalities", Dir: "sideways"},
	}
	in, out := DetectEntryModalities("m", []byte(`{"id":"m","labels":["chat"],"input_modalities":["text"]}`))
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Errorf("malformed rules produced %v/%v, want text/text", in, out)
	}
}
