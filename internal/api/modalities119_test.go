// Modalities over the API (#119): the admin + owner PATCH doors (valid
// arrays, enum refusal, source flip, federated-row freeze), the probe's
// detected-modality proposal payload, the add-models seed path (new rows
// born auto, existing rows untouched), and the re-detect endpoint (writes
// the engine's current values + source auto; honest failures).
package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// m119Model seeds an admin-owned backend + model and returns the row.
func m119Model(t *testing.T, e *testEnv, name string) store.Model {
	t.Helper()
	b, err := store.CreateBackend(e.db, "b-"+name, "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "up-"+name, name)
	if err != nil {
		t.Fatal(err)
	}
	return *m
}

func m119Stored(t *testing.T, e *testEnv, id int64) *store.Model {
	t.Helper()
	m, err := store.ModelByID(e.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The admin door: valid arrays round-trip and flip the source to manual;
// an unknown enum value is a 400 with the row untouched; a federated row
// refuses the fields wholesale (the reflection freeze covers new pointer
// fields automatically).
func TestAdminPatchModalities(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	m := m119Model(t, e, "door-admin")

	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"input_modalities":["text","image"],"output_modalities":["text"]}`, admin)
	if resp.StatusCode != 200 {
		b := errMessage(t, resp)
		t.Fatalf("set modalities = %d: %s", resp.StatusCode, b)
	}
	var pm store.Model
	json.NewDecoder(resp.Body).Decode(&pm)
	resp.Body.Close()
	if strings.Join(pm.InputModalities, ",") != "image,text" || strings.Join(pm.OutputModalities, ",") != "text" {
		t.Errorf("response = %v/%v, want [image,text]/[text]", pm.InputModalities, pm.OutputModalities)
	}
	if pm.ModalitiesSource != "manual" {
		t.Errorf("source = %q, want manual", pm.ModalitiesSource)
	}

	// Unknown enum value → 400, stored values stand.
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"input_modalities":["text","holo"]}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("unknown enum = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	cur := m119Stored(t, e, m.ID)
	if strings.Join(cur.InputModalities, ",") != "image,text" || cur.ModalitiesSource != "manual" {
		t.Errorf("refused PATCH moved the row: %v / %q", cur.InputModalities, cur.ModalitiesSource)
	}

	// Federated row: modalities are peer-owned — refused like every other
	// field (#52 freeze covers new fields by reflection).
	fed := newFederatedModel(t, e, "peer-be", "peer://7", "fed-mod")
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", fed.ID),
		`{"input_modalities":["text","image"]}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("modalities on a federated row = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// The owner door (#36 surface): own rows editable both directions with
// the same enum rule and source flip; foreign rows keep the uniform 404
// even for an invalid body (anti-oracle).
func TestOwnerPatchModalities(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	bob, _ := ubUser(t, e, "bob")
	m := umModel(t, e, alice, "gpu1")
	idPath := pathf("/api/models/%d", m.ID)

	resp := e.do(t, "PATCH", idPath, `{"output_modalities":["audio"]}`, alice)
	if resp.StatusCode != 200 {
		b := errMessage(t, resp)
		t.Fatalf("owner PATCH modalities = %d: %s", resp.StatusCode, b)
	}
	var pm store.Model
	json.NewDecoder(resp.Body).Decode(&pm)
	resp.Body.Close()
	if strings.Join(pm.OutputModalities, ",") != "audio" || pm.ModalitiesSource != "manual" {
		t.Errorf("owner PATCH = %v / %q, want [audio]/manual", pm.OutputModalities, pm.ModalitiesSource)
	}
	if resp := e.do(t, "PATCH", idPath, `{"input_modalities":["bogus"]}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("unknown enum = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := e.do(t, "PATCH", idPath, `{"input_modalities":["bogus"]}`, bob); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("foreign row with invalid body = %d, want 404 (anti-oracle)", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// m119Engine is a fake engine whose /v1/models entries carry modality
// fields (and one entry with none, for the cue/heuristics/default arms).
func m119Engine(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"1.0"}`))
		case "/v1/models":
			fmt.Fprint(w, `{"data":[`+
				`{"id":"rich-vl","input_modalities":["text","image"],"output_modalities":["text"]},`+
				`{"id":"whisper-large"},`+
				`{"id":"plain-chat"}`+
				`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

// The probe PROPOSES detected modalities (never writes): entries whose
// detection says more than text/text carry the arrays + detected:true;
// plain text/text entries carry neither (the #37 chip idiom).
func TestProbeProposalModalities(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	up := m119Engine(t)
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "POST", pathf("/api/admin/backends/%d/probe", b.ID), "", admin)
	if resp.StatusCode != 200 {
		bd := errMessage(t, resp)
		t.Fatalf("probe = %d: %s", resp.StatusCode, bd)
	}
	var out struct {
		OK     bool `json:"ok"`
		Models []struct {
			ID               string   `json:"id"`
			InputModalities  []string `json:"input_modalities"`
			OutputModalities []string `json:"output_modalities"`
			Detected         bool     `json:"detected"`
		} `json:"models"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if !out.OK || len(out.Models) != 3 {
		t.Fatalf("probe payload = %+v", out)
	}
	byID := map[string]int{}
	for i, dm := range out.Models {
		byID[dm.ID] = i
	}
	rich := out.Models[byID["rich-vl"]]
	if !rich.Detected || strings.Join(rich.InputModalities, ",") != "image,text" {
		t.Errorf("rich entry = %+v, want detected with [image,text] input", rich)
	}
	wh := out.Models[byID["whisper-large"]]
	// #129 review B1: a specialized-pipeline cue REPLACES the text floor on
	// its side — a transcriber's input is audio, not audio+text.
	if !wh.Detected || strings.Join(wh.InputModalities, ",") != "audio" {
		t.Errorf("cue entry = %+v, want detected with [audio] input", wh)
	}
	plain := out.Models[byID["plain-chat"]]
	// #119 ocr: the arrays are ALWAYS emitted now (omitempty dropped) —
	// the default pair rides as ["text"]/["text"] with no detected marker.
	if plain.Detected || strings.Join(plain.InputModalities, ",") != "text" ||
		strings.Join(plain.OutputModalities, ",") != "text" {
		t.Errorf("default entry = %+v, want [text]/[text] and no detected marker", plain)
	}
	// The probe never writes: nothing in the catalog changed (no rows on
	// this backend at all).
	if ms, err := store.ListModels(e.db); err != nil {
		t.Fatal(err)
	} else {
		for _, mm := range ms {
			if mm.BackendID == b.ID {
				t.Fatalf("probe wrote a catalog row: %+v", mm)
			}
		}
	}
}

// The add path stores the seeds: new rows are BORN with the detected pair
// and source 'auto'; a bogus seed is a 400; re-adding an existing id
// skips the row and leaves its modalities (manual or not) untouched.
func TestAddModelsModalitiesSeed(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	b, err := store.CreateBackend(e.db, "eng", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	addPath := pathf("/api/admin/backends/%d/models", b.ID)
	resp := e.do(t, "POST", addPath,
		`{"model_ids":["whisper-large-v3","plain"],"modalities":{"whisper-large-v3":{"input_modalities":["audio"],"output_modalities":["text"]}}}`, admin)
	if resp.StatusCode != 201 {
		bd := errMessage(t, resp)
		t.Fatalf("add = %d: %s", resp.StatusCode, bd)
	}
	var added struct {
		Created []store.Model `json:"created"`
	}
	json.NewDecoder(resp.Body).Decode(&added)
	resp.Body.Close()
	if len(added.Created) != 2 {
		t.Fatalf("created = %d, want 2", len(added.Created))
	}
	for _, mm := range added.Created {
		switch mm.Name {
		case "whisper-large-v3":
			if strings.Join(mm.InputModalities, ",") != "audio" || mm.ModalitiesSource != "auto" {
				t.Errorf("seeded row = %v/%q, want [audio]/auto", mm.InputModalities, mm.ModalitiesSource)
			}
		case "plain":
			if strings.Join(mm.InputModalities, ",") != "text" {
				t.Errorf("unseeded row = %v, want [text]", mm.InputModalities)
			}
		}
	}
	// Bogus seed → 400, nothing created.
	if resp := e.do(t, "POST", addPath,
		`{"model_ids":["holo"],"modalities":{"holo":{"input_modalities":["holo"]}}}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("bogus seed = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Re-add with a different seed: skipped, stored pair survives (the
	// re-scan-cannot-touch-it guarantee at the API level).
	manual := []string{"text", "image"}
	w := added.Created[0].ID
	if _, err := store.UpdateModelPatch(e.db, w, store.ModelPatch{InputModalities: &manual}); err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "POST", addPath,
		`{"model_ids":["whisper-large-v3"],"modalities":{"whisper-large-v3":{"input_modalities":["video"]}}}`, admin); resp.StatusCode != 201 {
		resp.Body.Close()
		t.Fatalf("re-add = %d, want 201 (skipped)", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	cur := m119Stored(t, e, w)
	if strings.Join(cur.InputModalities, ",") != "image,text" || cur.ModalitiesSource != "manual" {
		t.Errorf("re-add touched the row: %v / %q", cur.InputModalities, cur.ModalitiesSource)
	}
}

// Re-detect: the drawer's one-click fix. A manual row re-seeds from the
// engine's CURRENT entry and the source resets to auto; an engine that no
// longer offers the row answers 400 (nothing to re-seed, values stand); a
// synthetic backend has no engine to ask (400); a dead engine answers 502
// and changes nothing.
func TestRedetectModel(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	up := m119Engine(t)
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "rich-vl", "rich-vl")
	if err != nil {
		t.Fatal(err)
	}
	// Make it manual + wrong first: re-detect must overwrite BOTH the
	// values and the source.
	manual := []string{"text"}
	if _, err := store.UpdateModelPatch(e.db, m.ID, store.ModelPatch{InputModalities: &manual}); err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "POST", pathf("/api/admin/models/%d/redetect", m.ID), "", admin)
	if resp.StatusCode != 200 {
		bd := errMessage(t, resp)
		t.Fatalf("redetect = %d: %s", resp.StatusCode, bd)
	}
	var rm store.Model
	json.NewDecoder(resp.Body).Decode(&rm)
	resp.Body.Close()
	if strings.Join(rm.InputModalities, ",") != "image,text" || rm.ModalitiesSource != "auto" {
		t.Errorf("after redetect = %v/%q, want [image,text]/auto", rm.InputModalities, rm.ModalitiesSource)
	}

	// Engine no longer offers the row → 400, stored values stand.
	gone, err := store.CreateModel(e.db, b.ID, "vanished", "vanished")
	if err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "POST", pathf("/api/admin/models/%d/redetect", gone.ID), "", admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("vanished entry = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Synthetic backend → 400 (no HTTP engine behind a peer:// row).
	fed := newFederatedModel(t, e, "peer-be", "peer://7", "fed-redetect")
	if resp := e.do(t, "POST", pathf("/api/admin/models/%d/redetect", fed.ID), "", admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("synthetic backend = %d, want 400", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Dead engine → 502, row untouched.
	dead, err := store.CreateBackend(e.db, "dead", "http://127.0.0.1:1/", "")
	if err != nil {
		t.Fatal(err)
	}
	dm, err := store.CreateModel(e.db, dead.ID, "x", "dead-model")
	if err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "POST", pathf("/api/admin/models/%d/redetect", dm.ID), "", admin); resp.StatusCode != 502 {
		resp.Body.Close()
		t.Errorf("dead engine = %d, want 502", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if cur := m119Stored(t, e, dm.ID); strings.Join(cur.InputModalities, ",") != "text" {
		t.Errorf("failed redetect touched the row: %v", cur.InputModalities)
	}

	// Unknown id → 404.
	if resp := e.do(t, "POST", "/api/admin/models/99999/redetect", "", admin); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("missing model = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

// /api/models (the user catalog): both arrays ALWAYS present — model rows
// their own values, group rows the eligible-member union.
func TestPublicModelsCarriesModalities(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	user := login(t, e)
	m := m119Model(t, e, "pub-mod")
	img := []string{"text", "image"}
	if _, err := store.UpdateModelPatch(e.db, m.ID, store.ModelPatch{InputModalities: &img}); err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "GET", "/api/models", "", user)
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("GET /api/models = %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out struct {
		Models []struct {
			Name             string   `json:"name"`
			InputModalities  []string `json:"input_modalities"`
			OutputModalities []string `json:"output_modalities"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Models) != 1 {
		t.Fatalf("models = %s", raw)
	}
	if strings.Join(out.Models[0].InputModalities, ",") != "image,text" ||
		strings.Join(out.Models[0].OutputModalities, ",") != "text" {
		t.Errorf("entry = %s, want [image,text]/[text]", raw)
	}
}

// Reviewer gap 1 (#119): modalities_source is NOT writable from the wire.
// A client must not forge 'manual' (which suppresses re-detect framing)
// without a real modality edit — the field rides no input struct, so a
// PATCH mentioning it must leave the source untouched.
func TestPatchIgnoresModalitiesSource(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	m := m119Model(t, e, "forge-src")

	// Alone: nothing writable was mentioned — source stays 'auto' either
	// way (no-op 200 or 400, both acceptable; the invariant is the column).
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"modalities_source":"manual"}`, admin)
	resp.Body.Close()
	if cur := m119Stored(t, e, m.ID); cur.ModalitiesSource != "auto" {
		t.Errorf("source after forge-only PATCH = %q, want auto", cur.ModalitiesSource)
	}

	// Mixed with a real field: the real field applies, the forged one does
	// not (and a modality edit flips the source — that is the ONLY path).
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"modalities_source":"manual","input_modalities":["text","image"]}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("mixed PATCH = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if cur := m119Stored(t, e, m.ID); cur.ModalitiesSource != "manual" {
		t.Errorf("source after real modality edit = %q, want manual", cur.ModalitiesSource)
	}
}
