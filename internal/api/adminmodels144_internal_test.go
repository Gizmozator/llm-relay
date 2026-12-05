// Ticket #144: GET /api/admin/models rows carry the health stamp — the
// online/draining badge data the admin Model catalog renders — from the
// SAME cached read and #113 fold as the public listing (#112), via the
// shared modelHealthFolds helper. The admin-specific pins: disabled rows
// are stamped too (the catalog shows them; the live view's skip-disabled
// rule is a routing concern), and the wrapper keeps the full store.Model
// fields beside the stamp.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestAdminListModelsHealthStatus(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/am.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	bUp, err := store.CreateBackend(d, "up", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	bDown, err := store.CreateBackend(d, "down", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	bDrain, err := store.CreateBackend(d, "drain", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	draining := true
	if _, err := store.UpdateBackend(d, bDrain.ID, nil, nil, nil, nil, &draining); err != nil {
		t.Fatal(err)
	}
	bFed, err := store.CreateBackend(d, "fed", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}

	mustModel := func(b *store.Backend, name string) *store.Model {
		t.Helper()
		m, err := store.CreateModel(d, b.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	mustModel(bUp, "m-up")
	mustModel(bDown, "m-down")
	mustModel(bDrain, "m-drain")
	mBorrowOff := mustModel(bFed, "m-borrow-off")
	// No public setter is part of the surface (materialization stamps it):
	// write the column directly, exactly as the materializer would.
	if _, err := d.Exec(`UPDATE models SET fed_provider_online=0 WHERE id=?`, mBorrowOff.ID); err != nil {
		t.Fatal(err)
	}
	// A disabled row on a healthy backend: the catalog lists it, so it
	// must carry its stamp too.
	mDisabled := mustModel(bUp, "m-disabled")
	off := false
	if _, err := store.UpdateModel(d, mDisabled.ID, nil, &off, [4]*int64{}); err != nil {
		t.Fatal(err)
	}

	s := &Server{DB: d}
	ctx := context.Background()
	backends, err := store.ListBackends(d)
	if err != nil {
		t.Fatal(err)
	}
	// Warm the shared cache with real verdicts (the dashboard's polling is
	// what does this in production): up online, down offline, drain online.
	if st := s.healthStatus().Status(ctx, backends); !st[bUp.ID].Online || st[bDown.ID].Online {
		t.Fatalf("cache warm-up wrong: %+v", st)
	}

	rec := httptest.NewRecorder()
	s.AdminListModels(rec, httptest.NewRequest("GET", "/api/admin/models", nil), &auth.Claims{Role: "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("AdminListModels = %d: %s", rec.Code, rec.Body.String())
	}
	var listing struct {
		Models []struct {
			ID       int64 `json:"id"`
			Name     string
			Enabled  bool
			Online   *bool `json:"online"`
			Draining *bool `json:"draining"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	rows := map[string]struct {
		ID       int64
		Enabled  bool
		Online   *bool
		Draining *bool
	}{}
	for _, m := range listing.Models {
		rows[m.Name] = struct {
			ID       int64
			Enabled  bool
			Online   *bool
			Draining *bool
		}{m.ID, m.Enabled, m.Online, m.Draining}
	}

	want := []struct {
		name     string
		online   bool
		draining bool
		enabled  bool
	}{
		{"m-up", true, false, true},
		{"m-down", false, false, true},
		{"m-drain", true, true, true},        // draining rides online, like the dashboard
		{"m-borrow-off", false, false, true}, // #113 fold: provider says down ⇒ offline
		{"m-disabled", true, false, false},   // stamped even while disabled
	}
	for _, w := range want {
		r, ok := rows[w.name]
		if !ok {
			t.Fatalf("%s missing from /api/admin/models: %+v", w.name, listing.Models)
		}
		if r.ID == 0 {
			t.Errorf("%s lost its id — the wrapper did not flatten store.Model", w.name)
		}
		if r.Enabled != w.enabled {
			t.Errorf("%s enabled = %v, want %v", w.name, r.Enabled, w.enabled)
		}
		if r.Online == nil || *r.Online != w.online {
			t.Errorf("%s online = %v, want %v", w.name, r.Online, w.online)
		}
		if r.Draining == nil || *r.Draining != w.draining {
			t.Errorf("%s draining = %v, want %v", w.name, r.Draining, w.draining)
		}
	}
}
