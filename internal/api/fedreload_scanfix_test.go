// Whole-repo scan fix round: a committed federation write must never sit
// unaudited behind a reload-failure 500 — the degraded reconcile rides
// the response as a warning (the connection-create idiom).
package api_test

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

func TestFederationPutAuditsOnReloadFailure(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedput.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	hash, _ := auth.HashPassword("adminpass1")
	admin, err := store.CreateUser(d, "admin", "", hash, "admin")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := auth.SignToken("test-secret-0123456789abcdefghij", admin.ID, "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// A Manager wired on a CLOSED database: every Reload (live reconcile)
	// fails while the settings write itself succeeds — the exact window
	// where the committed change used to return 500 unaudited.
	bad, err := db.Open(t.TempDir() + "/broken.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(bad); err != nil {
		t.Fatal(err)
	}
	if err := bad.Close(); err != nil {
		t.Fatal(err)
	}
	mgr := fed.NewManager(bad, &fed.Options{Log: log.New(io.Discard, "", 0)})
	t.Cleanup(mgr.Close)

	s := &api.Server{DB: d, JWTSecret: "test-secret-0123456789abcdefghij",
		JWTTTL: time.Hour, Version: "v9.9.9", Fed: mgr}
	mux := http.NewServeMux()
	mux.Handle("PUT /api/admin/federation", s.Admin(s.AdminPutFederation))
	mux.Handle("GET /api/admin/audit", s.Admin(s.AdminGetAudit))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	req, _ := http.NewRequest("PUT", ts.URL+"/api/admin/federation",
		strings.NewReader(`{"role":"standalone"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("committed write answered %d (%s), want 200 + warning", resp.StatusCode, body)
	}
	var view map[string]any
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if warn, _ := view["warning"].(string); !strings.Contains(warn, "reload") {
		t.Errorf("response carries no degraded-reload warning: %s", body)
	}

	// The committed change is in the trail despite the failed reconcile.
	req, _ = http.NewRequest("GET", ts.URL+"/api/admin/audit", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	trail, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(trail), "federation.update") {
		t.Errorf("committed federation change sat unaudited: %s", trail)
	}
}
