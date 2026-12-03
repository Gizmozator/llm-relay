// Modalities store tests (#119): migration defaults, the parse/validate
// helpers, the shared PATCH door (admin + owner, source flip, enum
// refusal), discovery seeding (new rows born with the detected pair,
// existing rows never touched by a re-scan), re-detect's write, and the
// group union fold. The detection pipeline's engine-field arm is pinned
// where the engine JSON is parsed (proxy discover tests); the heuristics
// table is pinned HERE, entry by entry — the table lives in ONE place and
// every entry must fail loudly if it drifts.
package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func newModalityDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/mod.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// Migration defaults: every row predating 0036 is honestly text↔text with
// nobody having chosen (auto). A raw INSERT that omits the new columns
// must land on the column defaults.
func TestModalitiesMigrationDefaults(t *testing.T) {
	d := newModalityDB(t)

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "plain", "plain")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.InputModalities, ",") != "text" || strings.Join(m.OutputModalities, ",") != "text" {
		t.Errorf("CreateModel modalities = %v/%v, want [text]/[text]", m.InputModalities, m.OutputModalities)
	}
	if m.ModalitiesSource != "auto" {
		t.Errorf("ModalitiesSource = %q, want auto", m.ModalitiesSource)
	}
	// Raw INSERT bypassing the helpers: the ALTER DEFAULTs carry it.
	if _, err := d.Exec(`INSERT INTO models(backend_id, upstream_model, name) VALUES(?,?,?)`,
		b.ID, "raw", "raw"); err != nil {
		t.Fatal(err)
	}
	var inCSV, outCSV, src string
	if err := d.QueryRow(`SELECT input_modalities, output_modalities, modalities_source
		FROM models WHERE name='raw'`).Scan(&inCSV, &outCSV, &src); err != nil {
		t.Fatal(err)
	}
	if inCSV != "text" || outCSV != "text" || src != "auto" {
		t.Errorf("raw row = %q/%q/%q, want text/text/auto", inCSV, outCSV, src)
	}
}

func TestParseModalities(t *testing.T) {
	cases := []struct {
		csv     string
		known   string
		unknown string
	}{
		{"", "", ""},
		{"text", "text", ""},
		{"image,text", "image,text", ""},      // sorted on the way out
		{"text,text,image", "image,text", ""}, // deduped
		{" text , image ", "image,text", ""},  // trimmed
		{"text,holo-3", "text", "holo-3"},     // unknown kept, verbatim
		{"Text", "", "Text"},                  // case-sensitive enum
		{"audio,video,image,text", "audio,image,text,video", ""},
	}
	for _, c := range cases {
		known, unknown := store.ParseModalities(c.csv)
		if strings.Join(known, ",") != c.known || strings.Join(unknown, ",") != c.unknown {
			t.Errorf("ParseModalities(%q) = %v/%v, want %q/%q",
				c.csv, known, unknown, c.known, c.unknown)
		}
	}
}

func TestModalitiesCSVAndValidate(t *testing.T) {
	csv, err := store.ModalitiesCSV([]string{"image", "text", "image"})
	if err != nil || csv != "image,text" {
		t.Errorf("ModalitiesCSV = %q, %v, want image,text", csv, err)
	}
	if _, err := store.ModalitiesCSV([]string{"text", "holo"}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("unknown value = %v, want ErrInvalid", err)
	}
	if err := store.ValidateModalities("input_modalities", []string{"text", "audio"}); err != nil {
		t.Errorf("valid list refused: %v", err)
	}
	err = store.ValidateModalities("input_modalities", []string{"text", "video "})
	if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "input_modalities") {
		t.Errorf("unknown value = %v, want ErrInvalid naming the field", err)
	}
}

// The PATCH door matrix, both doors: valid arrays write and flip the
// source to manual; an unknown enum value is ErrInvalid with the row
// untouched; a PATCH that mentions neither direction never disturbs the
// modalities (the re-scan-cannot-touch-it guarantee rides this).
func TestModalitiesPatchDoor(t *testing.T) {
	d := newModalityDB(t)

	alice, err := store.CreateUser(d, "alice", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}
	ownBE, err := store.CreateBackendWithOwner(d, "own", "http://a:8080", "", &alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	adminBE, err := store.CreateBackend(d, "adm", "http://b:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	adminM, err := store.CreateModel(d, adminBE.ID, "am", "am")
	if err != nil {
		t.Fatal(err)
	}
	ownM, err := store.CreateModel(d, ownBE.ID, "om", "om")
	if err != nil {
		t.Fatal(err)
	}

	in := []string{"text", "image"}
	out := []string{"text"}

	// Admin door: valid arrays both directions.
	upd, err := store.UpdateModelPatch(d, adminM.ID, store.ModelPatch{
		InputModalities: &in, OutputModalities: &out})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upd.InputModalities, ",") != "image,text" || strings.Join(upd.OutputModalities, ",") != "text" {
		t.Errorf("admin PATCH = %v/%v, want [image,text]/[text]", upd.InputModalities, upd.OutputModalities)
	}
	if upd.ModalitiesSource != "manual" {
		t.Errorf("source after admin PATCH = %q, want manual", upd.ModalitiesSource)
	}

	// Owner door: same field set, same flip.
	upd, err = store.UpdateModelPatchOwned(d, ownM.ID, alice.ID, store.ModelPatch{
		InputModalities: &in})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upd.InputModalities, ",") != "image,text" {
		t.Errorf("owner PATCH = %v, want [image,text]", upd.InputModalities)
	}
	if upd.ModalitiesSource != "manual" {
		t.Errorf("source after owner PATCH = %q, want manual", upd.ModalitiesSource)
	}
	// The unmentioned direction kept its default through the flip.
	if strings.Join(upd.OutputModalities, ",") != "text" {
		t.Errorf("unmentioned direction = %v, want [text]", upd.OutputModalities)
	}

	// Unknown enum value: ErrInvalid, row untouched (still manual from the
	// successful PATCH above — the refused write must not even flip back).
	bad := []string{"text", "holo"}
	if _, err := store.UpdateModelPatch(d, adminM.ID, store.ModelPatch{InputModalities: &bad}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("unknown enum = %v, want ErrInvalid", err)
	}
	got, err := store.ModelByID(d, adminM.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.InputModalities, ",") != "image,text" || got.ModalitiesSource != "manual" {
		t.Errorf("refused PATCH mutated the row: %v / %q", got.InputModalities, got.ModalitiesSource)
	}

	// A PATCH that mentions neither direction leaves all three columns
	// alone — including the source (an unrelated price edit must not
	// silently mark a detected pair manual).
	price := int64(5)
	if _, err := store.UpdateModelPatch(d, adminM.ID, store.ModelPatch{Prices: [4]*int64{&price, nil, nil, nil}}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ModelByID(d, adminM.ID)
	if got.ModalitiesSource != "manual" || strings.Join(got.InputModalities, ",") != "image,text" {
		t.Errorf("unrelated PATCH disturbed modalities: %v / %q", got.InputModalities, got.ModalitiesSource)
	}
	// And an auto row stays auto through an unrelated PATCH.
	if _, err := store.UpdateModelPatch(d, adminM.ID, store.ModelPatch{Prices: [4]*int64{&price, nil, nil, nil}}); err != nil {
		t.Fatal(err)
	}
	autoM, err := store.CreateModel(d, adminBE.ID, "auto", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, autoM.ID, store.ModelPatch{Prices: [4]*int64{&price, nil, nil, nil}}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ModelByID(d, autoM.ID)
	if got.ModalitiesSource != "auto" {
		t.Errorf("unrelated PATCH flipped source to %q, want auto", got.ModalitiesSource)
	}
}

// Every heuristics-table entry pinned by name (owner addendum: the table
// lives in ONE place and every entry is test-pinned — heuristics that
// drift silently are worse than none). Matching is case-insensitive
// substring on the model id. Heuristic hits EXTEND the text default
// (#119 ocr): a name match proves the extra modality, never that text
// went away.
func TestDetectModalitiesHeuristics(t *testing.T) {
	cases := []struct {
		name string
		in   string
		out  string
	}{
		{"whisper-large-v3", "audio,text", "text"},
		{"llava-vision", "image,text", "text"},
		{"llava-vl", "image,text", "text"},
		{"tts-1", "text", "audio,text"},
		{"gpt-4o-audio-preview", "text", "audio,text"},
		{"speech-synthesis-1", "text", "audio,text"},
		{"sd-v1.5", "text", "image,text"},
		{"sdxl-turbo", "text", "image,text"},
		{"flux.1-dev", "text", "image,text"},
		{"dall-e-3", "text", "image,text"},
		{"imagen-3-generative", "text", "image,text"},
		// No marker at all → the honest default.
		{"qwen3-coder", "text", "text"},
		// Markers accumulate per direction (in from -vision, out from -audio).
		{"foo-vision-audio", "image,text", "audio,text"},
		// Case-insensitive.
		{"WHISPER-LARGE", "audio,text", "text"},
	}
	for _, c := range cases {
		in, out := store.DetectModalitiesByName(c.name, nil, nil)
		if strings.Join(in, ",") != c.in || strings.Join(out, ",") != c.out {
			t.Errorf("detect(%q) = %v/%v, want %q/%q", c.name, in, out, c.in, c.out)
		}
	}
}

// Engine-declared values win over the heuristics, per direction; unknown
// engine tokens are filtered (and a list that filters to NOTHING is not a
// declaration — the heuristics still apply); an engine that declares only
// one direction leaves the other to the fallback chain.
func TestDetectModalitiesEngineWins(t *testing.T) {
	in, out := store.DetectModalitiesByName("llava-vl", []string{"text", "image", "audio"}, []string{"text"})
	if strings.Join(in, ",") != "audio,image,text" || strings.Join(out, ",") != "text" {
		t.Errorf("engine-declared = %v/%v, want [audio,image,text]/[text]", in, out)
	}
	// Engine field present but garbage: filters to empty → NOT a
	// declaration, heuristics apply (a lie must not beat a good guess).
	in, out = store.DetectModalitiesByName("whisper-large", []string{"holo"}, nil)
	if strings.Join(in, ",") != "audio,text" {
		t.Errorf("garbage engine input = %v, want heuristics [audio,text]", in)
	}
	// Partially known engine list: the known part contributes, the
	// unknown token is dropped (sorted, deduped on the way out).
	in, _ = store.DetectModalitiesByName("plain-model", []string{"image", "holo", "image"}, nil)
	if strings.Join(in, ",") != "image" {
		t.Errorf("partial engine list = %v, want [image]", in)
	}
	// Engine declares input only: output falls to heuristics (tts).
	_, out = store.DetectModalitiesByName("mytts", []string{"text"}, nil)
	if strings.Join(out, ",") != "audio,text" {
		t.Errorf("output fallback = %v, want [audio,text]", out)
	}
}

// Creation-from-proposal: a seeded row is BORN with the detected values
// and source 'auto' (the seed is a guess, not a choice — it never passes
// through the PATCH door and never flips the source). A seed with an
// unknown token refuses the whole batch (validate-then-mutate). A re-scan
// that re-adds an existing id SKIPS it — the row's modalities (manual or
// auto) survive untouched: nothing in the add path writes them.
func TestAddModelsModalitySeeds(t *testing.T) {
	d := newModalityDB(t)

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	seeds := map[string]store.ModalitySeed{
		"whisper-large-v3": {InputModalities: []string{"audio"}, OutputModalities: []string{"text"}},
	}
	created, skipped, err := store.AddModels(d, b.ID, []string{"whisper-large-v3", "plain"}, seeds)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 || len(skipped) != 0 {
		t.Fatalf("created=%d skipped=%d, want 2/0", len(created), len(skipped))
	}
	for _, m := range created {
		switch m.Name {
		case "whisper-large-v3":
			if strings.Join(m.InputModalities, ",") != "audio" || strings.Join(m.OutputModalities, ",") != "text" {
				t.Errorf("seeded row = %v/%v, want [audio]/[text]", m.InputModalities, m.OutputModalities)
			}
		case "plain":
			if strings.Join(m.InputModalities, ",") != "text" {
				t.Errorf("unseeded row = %v, want [text] default", m.InputModalities)
			}
		}
		if m.ModalitiesSource != "auto" {
			t.Errorf("%s source = %q, want auto", m.Name, m.ModalitiesSource)
		}
	}

	// Re-scan pin: re-adding the same ids (with DIFFERENT seeds) skips
	// both rows and writes nothing — the stored pair survives, whatever
	// its source.
	manual := []string{"text"}
	if _, err := store.UpdateModelPatch(d, created[0].ID, store.ModelPatch{InputModalities: &manual}); err != nil {
		t.Fatal(err)
	}
	created2, skipped2, err := store.AddModels(d, b.ID, []string{"whisper-large-v3"},
		map[string]store.ModalitySeed{"whisper-large-v3": {InputModalities: []string{"video"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(created2) != 0 || len(skipped2) != 1 {
		t.Fatalf("re-add created=%d skipped=%d, want 0/1", len(created2), len(skipped2))
	}
	got, err := store.ModelByID(d, created[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.InputModalities, ",") != "text" || got.ModalitiesSource != "manual" {
		t.Errorf("re-scan touched the row: %v / %q", got.InputModalities, got.ModalitiesSource)
	}

	// A bogus seed token refuses the batch before any row lands.
	if _, _, err := store.AddModels(d, b.ID, []string{"holo-a", "holo-b"},
		map[string]store.ModalitySeed{"holo-a": {InputModalities: []string{"holo"}}}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("bogus seed = %v, want ErrInvalid", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name IN ('holo-a','holo-b')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("bogus seed batch landed %d rows, want 0", n)
	}
}

// Re-detect's write: values land and the source resets to auto (the pair
// is the engine's again until someone chooses). Unknown values refuse.
func TestSetModelModalitiesAuto(t *testing.T) {
	d := newModalityDB(t)

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "rd", "rd")
	if err != nil {
		t.Fatal(err)
	}
	manual := []string{"text", "video"}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{InputModalities: &manual}); err != nil {
		t.Fatal(err)
	}
	upd, err := store.SetModelModalitiesAuto(d, m.ID, []string{"audio"}, []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upd.InputModalities, ",") != "audio" || upd.ModalitiesSource != "auto" {
		t.Errorf("re-detect = %v/%q, want [audio]/auto", upd.InputModalities, upd.ModalitiesSource)
	}
	if _, err := store.SetModelModalitiesAuto(d, m.ID, []string{"holo"}, nil); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("unknown value = %v, want ErrInvalid", err)
	}
	if _, err := store.SetModelModalitiesAuto(d, 9999, []string{"text"}, []string{"text"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing row = %v, want ErrNotFound", err)
	}
}

// The group union fold: union over the members `keep` accepts, empty fold
// = text/text (never an empty set).
func TestUnionModalities(t *testing.T) {
	mem := func(in, out string, enabled bool) store.GroupMember {
		m := &store.Model{InputModalities: strings.Split(in, ","), OutputModalities: strings.Split(out, ",")}
		m.Enabled = enabled
		return store.GroupMember{Model: m, Backend: &store.Backend{Enabled: true}}
	}
	members := []store.GroupMember{
		mem("text", "text", true),
		mem("text,image", "text", true),
		mem("text,audio", "audio", false), // disabled: contributes nothing
	}
	in, out := store.UnionModalities(members, func(gm store.GroupMember) bool { return gm.Model.Enabled })
	if strings.Join(in, ",") != "image,text" || strings.Join(out, ",") != "text" {
		t.Errorf("union = %v/%v, want [image,text]/[text] (disabled member excluded)", in, out)
	}
	in, out = store.UnionModalities(nil, nil)
	if strings.Join(in, ",") != "text" || strings.Join(out, ",") != "text" {
		t.Errorf("empty union = %v/%v, want [text]/[text]", in, out)
	}
}

// #119 ocr: a heuristic hit EXTENDS the text default — llava-vl is
// text+image in, not image-only (a name match does not prove the model
// dropped text). Only engine-declared lists are taken verbatim.
func TestDetectModalitiesHeuristicsExtendText(t *testing.T) {
	in, out := store.DetectModalitiesByName("llava-vl", nil, nil)
	if strings.Join(in, ",") != "image,text" {
		t.Errorf("llava-vl input = %v, want [image,text]", in)
	}
	if strings.Join(out, ",") != "text" {
		t.Errorf("llava-vl output = %v, want [text]", out)
	}
	in, out = store.DetectModalitiesByName("whisper-large", nil, nil)
	if strings.Join(in, ",") != "audio,text" {
		t.Errorf("whisper input = %v, want [audio,text]", in)
	}
	// Engine-declared stays verbatim — the engine knows best.
	in, _ = store.DetectModalitiesByName("llava-vl", []string{"image"}, nil)
	if strings.Join(in, ",") != "image" {
		t.Errorf("engine-declared input = %v, want verbatim [image]", in)
	}
}

// #119 ocr: re-detect must never persist an empty pair (an empty input set
// would advertise nothing while the fail-open rule admits everything).
func TestSetModelModalitiesAutoRejectsEmpty(t *testing.T) {
	d := newModalityDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "mm")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetModelModalitiesAuto(d, m.ID, nil, []string{"text"}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty input = %v, want ErrInvalid", err)
	}
	if _, err := store.SetModelModalitiesAuto(d, m.ID, []string{"text"}, []string{}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty output = %v, want ErrInvalid", err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.InputModalities, ",") != "text" {
		t.Errorf("refused re-detect leaked: %v", got.InputModalities)
	}
}
