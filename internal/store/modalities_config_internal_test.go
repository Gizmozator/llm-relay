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
	"fmt"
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
		// The vision cue is ADDITIVE: a vision LLM still reads text.
		{Fields: []string{"labels", "recipe", "id", "checkpoints.*"},
			Match: []string{"vision", "vl", "mmproj", "multimodal"}, Modality: ModalityImage, Dir: dirIn},
		// The three specialized-pipeline cues are EXCLUSIVE: they replace the
		// text floor on their side (#129 review B1) — out{image}, in{audio},
		// out{audio}, not those sets plus text. #136: the matcher anchors
		// every cue at word boundaries, so a short token cannot fire inside a
		// longer word on free text and delete the floor from there.
		{Fields: []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"sd", "stable-diffusion", "sd-turbo", "flux", "dall-e", "imagen", "sd-cpp"},
			Modality:  ModalityImage,
			Dir:       dirOut,
			Exclusive: true},
		{Fields: []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"whisper", "whispercpp", "transcription", "asr", "speech-to-text"},
			Modality:  ModalityAudio,
			Dir:       dirIn,
			Exclusive: true},
		{Fields: []string{"labels", "recipe", "id", "checkpoints.*"},
			Match:     []string{"tts", "kokoro", "text-to-speech", "speech-synth"},
			Modality:  ModalityAudio,
			Dir:       dirOut,
			Exclusive: true},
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
	in, out := mustDetect(t, "fn-1", entry)
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Fatalf("unknown shape = %v/%v, want text/text before the rules exist", in, out)
	}

	// Add the rules — this is all a new engine needs. One cue is EXCLUSIVE (a
	// dedicated synth: its output is audio, not audio+text) and one is
	// ADDITIVE (a text model that gained video out), so both floor behaviours
	// are reachable from config alone.
	modalityDetection.Paths = append(modalityDetection.Paths,
		modalityPathRule{Path: "freenet.modes.in", Dir: dirIn},
		modalityPathRule{Path: "freenet.modes.out", Dir: dirOut})
	modalityDetection.Keywords = append(modalityDetection.Keywords,
		modalityKeywordRule{Fields: []string{"tags"}, Match: []string{"voicebox"},
			Modality: ModalityAudio, Dir: dirOut, Exclusive: true},
		modalityKeywordRule{Fields: []string{"tags"}, Match: []string{"panorama"},
			Modality: ModalityVideo, Dir: dirOut})

	in, out = mustDetect(t, "fn-1", entry)
	if strings.Join(in, ",") != "text,video" || strings.Join(out, ",") != "text" {
		t.Errorf("after the path rules = %v/%v, want [text,video]/[text]", in, out)
	}
	// The exclusive keyword rule fires on an entry with no declared lists at
	// all, and its side is EXACTLY the cue modality — no text floor.
	in, out = mustDetect(t, "fn-2", []byte(`{"id":"fn-2","tags":["voicebox-mini"]}`))
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "audio" {
		t.Errorf("exclusive keyword rule = %v/%v, want [text]/[audio]", in, out)
	}
	// The additive rule keeps the floor.
	in, out = mustDetect(t, "fn-3", []byte(`{"id":"fn-3","tags":["panorama-pro"]}`))
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text,video" {
		t.Errorf("additive keyword rule = %v/%v, want [text]/[text,video]", in, out)
	}
	// And neither leaked across directions.
	if strings.Contains(strings.Join(in, ","), "audio") {
		t.Errorf("the new rules leaked into input: %v", in)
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
	in, out := mustDetect(t, "m", []byte(`{"id":"m","labels":["chat"],"input_modalities":["text"]}`))
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Errorf("malformed rules produced %v/%v, want text/text", in, out)
	}
}

// mustDetect runs the entry pipeline and fails when the detection degraded: a
// test that expects a tier to answer must not be looking at the heuristics
// fallback without knowing it.
func mustDetect(t *testing.T, name string, entry []byte) (in, out []string) {
	t.Helper()
	in, out, degrade := DetectEntryModalities(name, entry)
	if degrade != "" {
		t.Errorf("detection degraded (%s) for %s", degrade, entry)
	}
	return in, out
}

// The panic containment in DetectEntryModalities is real, not decorative: a
// crawler that panics still hands the caller a usable pair (heuristics + text)
// AND reports why, because a silent degradation is a wrong catalog with no
// trail (#129 ocr 3, ocr2 3). crawlModalityEntry is a var precisely so this
// path can be forced without bending the production code.
func TestDetectEntryModalitiesPanicIsReported(t *testing.T) {
	real := crawlModalityEntry
	t.Cleanup(func() { crawlModalityEntry = real })
	crawlModalityEntry = func(map[string]any) ([]string, []string, []string, []string, string) {
		panic("boom from a crawler defect")
	}
	in, out, degrade := DetectEntryModalities("whisper-large",
		[]byte(`{"id":"whisper-large","labels":["transcription"]}`))
	if degrade == "" {
		t.Error("no degradation reported after a crawler panic")
	}
	if !strings.Contains(degrade, "crawler panic") || !strings.Contains(degrade, "boom from a crawler defect") {
		t.Errorf("the reason does not name the panic: %q", degrade)
	}
	// The stack excerpt is what makes the line actionable — the value alone
	// never names the frame — and it is bounded so one panic cannot flood the
	// log with a goroutine dump.
	if !strings.Contains(degrade, "[stack:") {
		t.Errorf("the reason carries no stack excerpt: %q", degrade)
	}
	if len(degrade) > 1200 {
		t.Errorf("the reason is %d bytes, the stack excerpt must stay bounded", len(degrade))
	}
	if strings.ContainsAny(degrade, "\n") {
		t.Errorf("the reason must be one log line: %q", degrade)
	}
	// The pair is the name-heuristics fallback: the exclusive keyword cue
	// (audio-only input) is gone, the id marker still says audio in.
	if strings.Join(in, ",") != "audio,text" || strings.Join(out, ",") != "text" {
		t.Errorf("fallback pair = %v/%v, want heuristics [audio,text]/[text]", in, out)
	}
}

// The field walk stops AT the bound instead of traversing the whole field and
// dropping what it finds on the way (#129 ocr 4). The filler is numbers, so
// nothing is collectable and only the element bound can stop the walk: a cue
// past it is never reached, a cue inside it always is.
func TestModalityFieldWalkStopsAtBound(t *testing.T) {
	nums := strings.TrimSuffix(strings.Repeat("1,", maxModalityScanElements+50), ",")
	in, out, degrade := DetectEntryModalities("m", []byte(`{"id":"m","labels":[`+nums+`,"vision"]}`))
	if degrade != "" {
		t.Errorf("the element bound degraded the detection (%s)", degrade)
	}
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Errorf("cue past the element bound = %v/%v, want text/text — the walk must stop at the bound", in, out)
	}
	half := strings.TrimSuffix(strings.Repeat("1,", maxModalityScanElements/2), ",")
	in, _, degrade = DetectEntryModalities("m", []byte(`{"id":"m","labels":[`+half+`,"vision"]}`))
	if degrade != "" || !strings.Contains(strings.Join(in, ","), "image") {
		t.Errorf("cue inside the bound = %v (degrade=%q), want image in", in, degrade)
	}
}

// A bound that cuts a MAP walk must not make detection a coin flip: Go
// randomises map iteration, so the walk sorts the keys first and the same
// entry detects the same way every run (#129 ocr2 2 — an admin pressing
// Re-detect must be able to reproduce what the drawer wrote).
func TestModalityMapWalkCutIsDeterministic(t *testing.T) {
	// A map of maxModalityScanElements+ filler entries, so the cut lands
	// inside it, plus one cue entry whose SORTED position decides the outcome.
	filler := func() string {
		var b strings.Builder
		for i := range maxModalityScanElements + 20 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%q:%d", fmt.Sprintf("k%04d", i), i)
		}
		return b.String()
	}()
	cutMap := func(extra string) []byte {
		return []byte(`{"id":"m","checkpoints":{` + filler + (",") + extra + `}}`)
	}
	// "zzzz-vision" sorts AFTER the filler, so it sits past the cut: never
	// seen. "!!!vision" sorts BEFORE it: always seen. Under the old random
	// walk both were a coin flip.
	late := cutMap(`"zzzz-vision":1`)
	early := cutMap(`"!!!vision":1`)
	for run := range 5 {
		in, _, degrade := DetectEntryModalities("m", late)
		if degrade != "" {
			t.Fatalf("run %d degraded (%s)", run, degrade)
		}
		if strings.Contains(strings.Join(in, ","), "image") {
			t.Errorf("run %d: cue past the sorted cut was seen: %v", run, in)
		}
		in, _, _ = DetectEntryModalities("m", early)
		if !strings.Contains(strings.Join(in, ","), "image") {
			t.Errorf("run %d: cue before the sorted cut was missed: %v", run, in)
		}
	}
	// Same for the VALUE walk (a mapping-shaped labels field).
	vals := func(extra string) []byte {
		var b strings.Builder
		b.WriteString(`{"id":"m","labels":{`)
		for i := range maxModalityScanElements + 20 {
			fmt.Fprintf(&b, "%q:%q,", fmt.Sprintf("k%04d", i), fmt.Sprintf("junk%04d", i))
		}
		b.WriteString(extra)
		b.WriteString(`}}`)
		return []byte(b.String())
	}
	for run := range 5 {
		in, _, _ := DetectEntryModalities("m", vals(`"zzzz":"vision"`))
		if strings.Contains(strings.Join(in, ","), "image") {
			t.Errorf("run %d: value cue past the sorted cut was seen: %v", run, in)
		}
		in, _, _ = DetectEntryModalities("m", vals(`"!!!":"vision"`))
		if !strings.Contains(strings.Join(in, ","), "image") {
			t.Errorf("run %d: value cue before the sorted cut was missed: %v", run, in)
		}
	}
}
