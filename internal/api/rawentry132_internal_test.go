// The probe's raw-entry write is diagnostic, not load-bearing (#132): when it
// fails, the probe must still answer 200 with the verdict and the full model
// list exactly as they were, and the failure must leave a log line. The write
// goes through the setModelRawEntries seam so this path is reachable without
// pulling the DB out from under the handler.
package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestProbeVerdictSurvivesRawEntryWriteFailure(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/rawfail.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"1.2.3"}`))
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"rich-vl","input_modalities":["text","image"]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	b, err := store.CreateBackend(d, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "rich-vl", "rich-vl")
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{DB: d}

	// The seam fails, always — as a locked table or a full disk would.
	orig := setModelRawEntries
	setModelRawEntries = func(*sql.DB, map[int64][]byte) (int, error) {
		return 0, errors.New("simulated raw-entry write failure")
	}
	// Capture the log so the "and it says so" half is proven, not assumed.
	logWriter, logFlags := log.Writer(), log.Flags()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() {
		setModelRawEntries = orig
		log.SetOutput(logWriter)
		log.SetFlags(logFlags)
	})

	// Through a real mux so pathID sees its path value, exactly as production.
	mux := http.NewServeMux()
	mux.Handle("POST /api/admin/backends/{id}/probe", http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			s.AdminProbeBackend(w, r, &auth.Claims{Role: "admin"})
		}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", fmt.Sprintf("/api/admin/backends/%d/probe", b.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("a failed evidence write changed the probe outcome: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK      bool   `json:"ok"`
		Version string `json:"server_version"`
		Error   string `json:"error"`
		Models  []struct {
			ID              string   `json:"id"`
			InCatalog       bool     `json:"in_catalog"`
			ModelID         *int64   `json:"model_id"`
			InputModalities []string `json:"input_modalities"`
			Detected        bool     `json:"detected"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Error != "" {
		t.Errorf("verdict = ok:%v error:%q, want the clean probe the engine earned", out.OK, out.Error)
	}
	if out.Version != "1.2.3" {
		t.Errorf("server_version = %q, want the health leg's answer intact too", out.Version)
	}
	if len(out.Models) != 1 {
		t.Fatalf("models = %d, want the full list intact", len(out.Models))
	}
	got := out.Models[0]
	if got.ID != "rich-vl" || !got.InCatalog || got.ModelID == nil || *got.ModelID != m.ID || !got.Detected {
		t.Errorf("model row = %+v, want the catalog-matched detected entry unchanged", got)
	}

	// The probe verdict itself was still booked, and nothing was stored.
	be, err := store.BackendByID(d, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if be.LastProbeError != nil {
		t.Errorf("last_probe_error = %q, want the good verdict recorded despite the write failure", *be.LastProbeError)
	}
	v, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Stored {
		t.Errorf("the failed write stored something anyway: %+v", v)
	}
	if !bytes.Contains(logged.Bytes(), []byte("could not store raw")) {
		t.Errorf("the failure was swallowed; want a log line naming it, got %q", logged.String())
	}
}
