// The raw /v1/models entry over the API (#132): the probe persists what the
// engine replied for the rows it saw, re-detect writes the pair and its
// evidence together, the admin endpoint serves stored vs absent honestly, a
// manual PATCH never clears it, and the door is admin-only. Plus the #132
// half of /api/version: issues_url rides the one repo-path constant.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/store"
	"llm-relay/internal/updatecheck"
)

// r132Engine is a fake engine whose entries are known byte-for-byte, so a
// test can assert the stored copy is what the engine actually sent (not a
// re-marshalled approximation of it).
func r132Engine(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"1.0"}`))
		case "/v1/models":
			fmt.Fprint(w, `{"data":[`+
				`{"id":"rich-vl","input_modalities":["text","image"],"labels":["vision"]},`+
				`{"id":"plain-chat"}`+
				`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

// r132Raw reads GET /api/admin/models/{id}/raw-entry.
func r132Raw(t *testing.T, e *testEnv, tok string, id int64) store.RawEntryView {
	t.Helper()
	resp := e.do(t, "GET", pathf("/api/admin/models/%d/raw-entry", id), "", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("raw-entry = %d: %s", resp.StatusCode, errMessage(t, resp))
	}
	var v store.RawEntryView
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The probe stores the entry it read for every catalog row it saw, verbatim,
// and the catalog row says so (has_raw_entry) so the drawer can offer the
// affordance without fetching the body first. A row the engine no longer
// lists keeps its previous answer rather than being erased.
func TestProbeStoresRawEntry(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	up := r132Engine(t)
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	rich, err := store.CreateModel(e.db, b.ID, "rich-vl", "rich-vl")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := store.CreateModel(e.db, b.ID, "retired", "retired")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetModelRawEntries(e.db, map[int64][]byte{
		gone.ID: []byte(`{"id":"retired","stale":true}`),
	}); err != nil {
		t.Fatal(err)
	}

	resp := e.do(t, "POST", pathf("/api/admin/backends/%d/probe", b.ID), "", admin)
	if resp.StatusCode != 200 {
		t.Fatalf("probe = %d: %s", resp.StatusCode, errMessage(t, resp))
	}
	resp.Body.Close()

	v := r132Raw(t, e, admin, rich.ID)
	if !v.Stored || v.Truncated {
		t.Fatalf("view = %+v, want stored and whole", v)
	}
	if v.Raw != `{"id":"rich-vl","input_modalities":["text","image"],"labels":["vision"]}` {
		t.Errorf("raw = %q, want the engine's bytes verbatim", v.Raw)
	}
	// The row itself advertises the stored entry (the drawer's gate).
	lr := e.do(t, "GET", "/api/admin/models", "", admin)
	var list struct {
		Models []store.Model `json:"models"`
	}
	json.NewDecoder(lr.Body).Decode(&list)
	lr.Body.Close()
	for _, m := range list.Models {
		switch m.ID {
		case rich.ID:
			if !m.HasRawEntry {
				t.Error("the probed row must report has_raw_entry")
			}
		case gone.ID:
			if !m.HasRawEntry {
				t.Error("a row the probe did not see keeps its earlier entry")
			}
		}
	}
	if v := r132Raw(t, e, admin, gone.ID); v.Raw != `{"id":"retired","stale":true}` {
		t.Errorf("an unlisted row's entry changed: %q", v.Raw)
	}
}

// An oversized entry is stored as a marked prefix and must not disturb the
// probe that found it: the verdict, the model list and the other rows'
// entries all stand.
func TestOversizedRawEntryTruncatesWithoutBreakingProbe(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	huge := `{"id":"chatty","card":"` + strings.Repeat("x", store.MaxRawEntryBytes*2) + `"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"1.0"}`))
		case "/v1/models":
			fmt.Fprintf(w, `{"data":[{"id":"plain"},%s]}`, huge)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	chatty, err := store.CreateModel(e.db, b.ID, "chatty", "chatty")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := store.CreateModel(e.db, b.ID, "plain", "plain")
	if err != nil {
		t.Fatal(err)
	}

	resp := e.do(t, "POST", pathf("/api/admin/backends/%d/probe", b.ID), "", admin)
	if resp.StatusCode != 200 {
		t.Fatalf("an oversized entry broke the probe: %d", resp.StatusCode)
	}
	var probe struct {
		OK     bool `json:"ok"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	json.NewDecoder(resp.Body).Decode(&probe)
	resp.Body.Close()
	if !probe.OK || len(probe.Models) != 2 {
		t.Fatalf("probe = %+v, want OK with both models", probe)
	}

	v := r132Raw(t, e, admin, chatty.ID)
	if !v.Stored || !v.Truncated {
		t.Errorf("view = %+v, want stored + truncated", v)
	}
	if len(v.Raw) > store.MaxRawEntryBytes {
		t.Errorf("stored %d bytes, want at most the cap (%d)", len(v.Raw), store.MaxRawEntryBytes)
	}
	if !strings.HasSuffix(v.Raw, store.RawEntryTruncatedMarker) {
		t.Error("the stored copy must carry the truncation marker")
	}
	if pv := r132Raw(t, e, admin, plain.ID); !pv.Stored || pv.Truncated {
		t.Errorf("the other row's entry = %+v, want stored and whole", pv)
	}
}

// Re-detect writes the pair and the entry it was read from together (#132):
// the modal can never show a pair from one probe and the JSON from another.
func TestRedetectStoresRawEntry(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	up := r132Engine(t)
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "rich-vl", "rich-vl")
	if err != nil {
		t.Fatal(err)
	}
	if v := r132Raw(t, e, admin, m.ID); v.Stored {
		t.Fatalf("a fresh row already has an entry: %+v", v)
	}
	resp := e.do(t, "POST", pathf("/api/admin/models/%d/redetect", m.ID), "", admin)
	if resp.StatusCode != 200 {
		t.Fatalf("redetect = %d: %s", resp.StatusCode, errMessage(t, resp))
	}
	resp.Body.Close()

	v := r132Raw(t, e, admin, m.ID)
	if !v.Stored || v.Raw != `{"id":"rich-vl","input_modalities":["text","image"],"labels":["vision"]}` {
		t.Errorf("view = %+v, want the entry re-detect read", v)
	}
	cur, err := store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cur.InputModalities, ",") != "image,text" || cur.ModalitiesSource != "auto" {
		t.Errorf("pair = %v/%q, want the detected values with source auto", cur.InputModalities, cur.ModalitiesSource)
	}
}

// A manual PATCH edits catalog values; it is not allowed to erase the
// evidence of what the engine said (#132).
func TestPatchDoesNotClearRawEntry(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	up := r132Engine(t)
	defer up.Close()
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "rich-vl", "rich-vl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetModelRawEntries(e.db, map[int64][]byte{
		m.ID: []byte(`{"id":"rich-vl","labels":["vision"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	before := r132Raw(t, e, admin, m.ID)

	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"input_modalities":["text"],"output_modalities":["text"],"price_in":7}`, admin)
	if resp.StatusCode != 200 {
		t.Fatalf("patch = %d: %s", resp.StatusCode, errMessage(t, resp))
	}
	resp.Body.Close()

	if after := r132Raw(t, e, admin, m.ID); after.Raw != before.Raw || !after.Stored {
		t.Errorf("a manual PATCH changed the stored entry: %+v", after)
	}
}

// The door: admin-only, 404 for an unknown row, and an honest stored=false
// for a row that has nothing (a federated row — the spoke never sees the
// origin engine's entry).
func TestRawEntryDoorAndAbsent(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	user, _ := ubUser(t, e, "r132-user")
	fed := newFederatedModel(t, e, "peer-be", "peer://7", "fed-raw")

	if resp := e.do(t, "GET", pathf("/api/admin/models/%d/raw-entry", fed.ID), "", ""); resp.StatusCode != 401 {
		resp.Body.Close()
		t.Errorf("unauthenticated = %d, want 401", resp.StatusCode)
	}
	if resp := e.do(t, "GET", pathf("/api/admin/models/%d/raw-entry", fed.ID), "", user); resp.StatusCode != 403 {
		resp.Body.Close()
		t.Errorf("non-admin = %d, want 403", resp.StatusCode)
	}
	if resp := e.do(t, "GET", "/api/admin/models/424242/raw-entry", "", admin); resp.StatusCode != 404 {
		resp.Body.Close()
		t.Errorf("unknown model = %d, want 404", resp.StatusCode)
	}
	v := r132Raw(t, e, admin, fed.ID)
	if v.Stored || v.Raw != "" || v.Truncated {
		t.Errorf("federated row = %+v, want stored=false with no body", v)
	}
	if fed.HasRawEntry {
		t.Error("a federated row must not advertise a stored entry")
	}
}

// #132 drift guard: the issues link the drawer follows is the SAME constant
// the update checker's addresses derive from — literal-pinned, like the
// releases pin above and the web source pin in updatecheck.test.ts, so a repo
// move turns all three red in one change. Served even with the checker
// unwired: the tracker is the project's, not a fetch result.
func TestVersionIssuesURLSingleSource(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := loginAs(t, e, "admin", "adminpass1")
	resp := e.do(t, "GET", "/api/version", "", tok)
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	const want = "https://github.com/Gizmozator/llm-relay/issues"
	if raw["issues_url"] != want {
		t.Errorf("issues_url = %v, want %q — updatecheck.repoPath moved; update this pin and the web pin in the same change", raw["issues_url"], want)
	}
	if raw["releases_url"] != nil {
		t.Errorf("releases_url = %v, want JSON null here (checker unwired) while issues_url still stands", raw["releases_url"])
	}
	// The two addresses name one repo: both are repoPath with a suffix.
	if !strings.HasPrefix(updatecheck.IssuesPage, "https://github.com/") ||
		!strings.HasSuffix(updatecheck.IssuesPage, "/issues") {
		t.Errorf("IssuesPage = %q, want the issues page of the same repo the checker polls", updatecheck.IssuesPage)
	}
}
