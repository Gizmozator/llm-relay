// Ticket #112: the /api/models rows carry the dashboard's health badge —
// online/draining per model row from the SAME shared health cache the live
// view reads (cached read, same effectiveOnline fold), and NOTHING on group
// rows (a pool has no per-row status; the client dashes). The borrowed-row
// case pins the #113 fold: provider stamp false ⇒ offline even while the
// federation channel is up.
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

func TestPublicModelsHealthStatus(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/ms.db")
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
	// Synthetic federation backend: no HTTP endpoint, its health is the
	// live channel. No registry is wired on this bare Server, so the
	// channel reads online — the borrowed-off row must STILL read offline,
	// because the provider's stamp is false (the #113 fold).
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
	mustModel(bFed, "m-borrow-on")
	mBorrowOff := mustModel(bFed, "m-borrow-off")
	// No public setter is part of the surface (materialization stamps it):
	// write the column directly, exactly as the materializer would.
	if _, err := d.Exec(`UPDATE models SET fed_provider_online=0 WHERE id=?`, mBorrowOff.ID); err != nil {
		t.Fatal(err)
	}

	// A group row: enabled group with one servable member. The member is a
	// dedicated row — a hidden-membership group forces its members
	// internal (store rule), which would pull any asserted row out of the
	// public catalog.
	g, err := store.CreateGroup(d, "g-pool")
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	if _, err := store.UpdateGroup(d, g.ID, nil, &enabled, []store.GroupMemberInput{
		{ModelID: mustModel(bUp, "m-member").ID, Weight: 1, Position: 0},
	}); err != nil {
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
	s.PublicModels(rec, httptest.NewRequest("GET", "/api/models", nil), &auth.Claims{Role: "user"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PublicModels = %d: %s", rec.Code, rec.Body.String())
	}
	var listing struct {
		Models []struct {
			Kind     string `json:"kind"`
			Name     string `json:"name"`
			Online   *bool  `json:"online"`
			Draining *bool  `json:"draining"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	rows := map[string]struct {
		Kind     string
		Online   *bool
		Draining *bool
	}{}
	for _, m := range listing.Models {
		rows[m.Name] = struct {
			Kind     string
			Online   *bool
			Draining *bool
		}{m.Kind, m.Online, m.Draining}
	}

	want := []struct {
		name     string
		online   bool
		draining bool
	}{
		{"m-up", true, false},
		{"m-down", false, false},
		{"m-drain", true, true},        // draining rides online, like the dashboard
		{"m-borrow-on", true, false},   // channel up + provider stamp true
		{"m-borrow-off", false, false}, // #113 fold: provider says down ⇒ offline
	}
	for _, w := range want {
		r, ok := rows[w.name]
		if !ok {
			t.Fatalf("%s missing from /api/models: %+v", w.name, listing.Models)
		}
		if r.Kind != "model" {
			t.Errorf("%s kind = %q, want model", w.name, r.Kind)
		}
		if r.Online == nil || *r.Online != w.online {
			t.Errorf("%s online = %v, want %v", w.name, r.Online, w.online)
		}
		if r.Draining == nil || *r.Draining != w.draining {
			t.Errorf("%s draining = %v, want %v", w.name, r.Draining, w.draining)
		}
	}

	// Group row: honest absence — no per-row status invented (the dashboard
	// dashes pool rows and counts them separately; this page mirrors).
	gRow, ok := rows["g-pool"]
	if !ok {
		t.Fatalf("g-pool missing from /api/models: %+v", listing.Models)
	}
	if gRow.Kind != "group" {
		t.Errorf("g-pool kind = %q, want group", gRow.Kind)
	}
	if gRow.Online != nil || gRow.Draining != nil {
		t.Errorf("group row carries a per-row status (online=%v draining=%v); want neither",
			*gRow.Online, *gRow.Draining)
	}
}
