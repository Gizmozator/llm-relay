// Output-token limits (#37) through the admin/user APIs: the PATCH matrix
// (set/clear/negative/audit), the probe's propose-don't-write contract, and
// the catalog exposure on /api/models and /api/admin/models.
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

// olEngine is a fake engine advertising halogen-style meta on its
// /v1/models entries. The cap is read through a closure so a test can
// re-probe with a DIFFERENT advertised value and prove the catalog keeps
// its own.
func olEngine(capFor func() int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"version":"1.0"}`))
		case "/v1/models":
			fmt.Fprintf(w, `{"data":[`+
				`{"id":"rich","context_length":262144,"max_tokens_cap":%d,"max_tokens_default":1024},`+
				`{"id":"plain"},`+
				`{"id":"junk","max_tokens_cap":"nope","max_tokens_default":-3}`+
				`]}`, capFor())
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestAdminPatchOutLimits(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	if _, err := store.CreateBackend(e.db, "eng", "http://127.0.0.1:1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(e.db, 1, "up-m", "m1"); err != nil {
		t.Fatal(err)
	}

	// Set both fields: 200 + round-trip on the response object.
	resp := e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_cap":8192,"max_tokens_default":1024}`, admin)
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("set out limits = %d: %s", resp.StatusCode, b)
	}
	var m store.Model
	json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	if m.MaxTokensCap != 8192 || m.MaxTokensDefault != 1024 {
		t.Errorf("stored = %d/%d, want 8192/1024", m.MaxTokensCap, m.MaxTokensDefault)
	}

	// Negative → 400 on either field, and the stored values stand.
	for _, body := range []string{`{"max_tokens_cap":-1}`, `{"max_tokens_default":-5}`} {
		if resp := e.do(t, "PATCH", "/api/admin/models/1", body, admin); resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("PATCH %s = %d, want 400", body, resp.StatusCode)
		}
	}
	cur, err := store.ModelByID(e.db, 1)
	if err != nil {
		t.Fatal(err)
	}
	if cur.MaxTokensCap != 8192 || cur.MaxTokensDefault != 1024 {
		t.Errorf("refused PATCH moved the values: %d/%d", cur.MaxTokensCap, cur.MaxTokensDefault)
	}

	// Clear with 0 (0 = unset).
	resp = e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_cap":0}`, admin)
	json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	if m.MaxTokensCap != 0 || m.MaxTokensDefault != 1024 {
		t.Errorf("after clear = %d/%d, want 0/1024 (only the mentioned field moves)",
			m.MaxTokensCap, m.MaxTokensDefault)
	}

	// Pair rule (#37 review): a stated default may not exceed a stated cap,
	// checked on the EFFECTIVE post-PATCH values (mirrors the fast-pass
	// gate invariants). State now: cap 0 (unset), default 1024.
	if resp := e.do(t, "PATCH", "/api/admin/models/1",
		`{"max_tokens_cap":4096,"max_tokens_default":8192}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("default>cap in one body = %d, want 400", resp.StatusCode)
	}
	if resp := e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_cap":4096}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Errorf("cap 4096 over stored default 1024 = %d, want 200", resp.StatusCode)
	}
	if resp := e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_default":8192}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("raising default above the stored cap = %d, want 400 (effective check)", resp.StatusCode)
	}
	if resp := e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_cap":16384}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Errorf("raising cap above the default = %d, want 200", resp.StatusCode)
	}
	// Clearing the cap keeps a stated default (0 = no ceiling to
	// contradict) — the documented coherent rule.
	resp = e.do(t, "PATCH", "/api/admin/models/1", `{"max_tokens_cap":0}`, admin)
	json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	if m.MaxTokensCap != 0 || m.MaxTokensDefault != 1024 {
		t.Errorf("cap cleared = %d/%d, want 0/1024 (clearing the cap keeps the default)",
			m.MaxTokensCap, m.MaxTokensDefault)
	}

	// Audited: both edits left lines naming the values.
	resp = e.do(t, "GET", "/api/admin/audit?page_size=50", "", admin)
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Detail string `json:"detail"`
		} `json:"entries"`
	}
	ubDecode(t, resp, &audit)
	resp.Body.Close()
	joined := ""
	for _, en := range audit.Entries {
		if en.Action == "model.update" {
			joined += en.Detail + "\n"
		}
	}
	for _, want := range []string{"max_tokens_cap=8192", "max_tokens_default=1024", "max_tokens_cap=0"} {
		if !strings.Contains(joined, want) {
			t.Errorf("audit missing %q, got:\n%s", want, joined)
		}
	}
}

func TestCatalogExposesOutLimits(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	if _, err := store.CreateBackend(e.db, "eng", "http://127.0.0.1:1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(e.db, 1, "up-m", "m1"); err != nil {
		t.Fatal(err)
	}
	if resp := e.do(t, "PATCH", "/api/admin/models/1",
		`{"context_length":262144,"max_tokens_cap":8192,"max_tokens_default":1024}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatal("meta PATCH failed")
	}

	// Admin listing: full rows carry the fields beside context_length.
	resp := e.do(t, "GET", "/api/admin/models", "", admin)
	var adm struct {
		Models []map[string]any `json:"models"`
	}
	ubDecode(t, resp, &adm)
	resp.Body.Close()
	if len(adm.Models) != 1 {
		t.Fatalf("admin models = %d", len(adm.Models))
	}
	if adm.Models[0]["max_tokens_cap"] != float64(8192) ||
		adm.Models[0]["max_tokens_default"] != float64(1024) {
		t.Errorf("admin row meta = %v/%v", adm.Models[0]["max_tokens_cap"], adm.Models[0]["max_tokens_default"])
	}

	// Public listing carries them too (same numbers, no internal wiring).
	resp = e.do(t, "GET", "/api/models", "", admin)
	var pub struct {
		Models []map[string]any `json:"models"`
	}
	ubDecode(t, resp, &pub)
	resp.Body.Close()
	if len(pub.Models) != 1 {
		t.Fatalf("public models = %d", len(pub.Models))
	}
	if pub.Models[0]["max_tokens_cap"] != float64(8192) ||
		pub.Models[0]["max_tokens_default"] != float64(1024) {
		t.Errorf("public row meta = %v/%v", pub.Models[0]["max_tokens_cap"], pub.Models[0]["max_tokens_default"])
	}

	// Group pool rows follow the existing numeric-field rule: a group row
	// carries zeroed flat numbers (its spans live in `ranges`, which folds
	// only the price/speed columns) — the new fields are no exception.
	g, err := store.CreateGroup(e.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: 1}}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(e.db, g.ID, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, "GET", "/api/models", "", admin)
	ubDecode(t, resp, &pub)
	resp.Body.Close()
	var groupRow map[string]any
	for _, row := range pub.Models {
		if row["kind"] == "group" {
			groupRow = row
		}
	}
	if groupRow == nil {
		t.Fatal("no group row in /api/models")
	}
	if groupRow["max_tokens_cap"] != float64(0) || groupRow["max_tokens_default"] != float64(0) {
		t.Errorf("group row flat meta = %v/%v, want 0/0 (ranges rule)",
			groupRow["max_tokens_cap"], groupRow["max_tokens_default"])
	}
}

// The probe PROPOSES the engine's meta with each discovered model and never
// writes: an admin-set value must survive a later probe advertising a
// different one.
func TestProbeProposesAndAdminValuesWin(t *testing.T) {
	advertised := 8192
	up := olEngine(func() int { return advertised })
	t.Cleanup(up.Close)
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	b, err := store.CreateBackend(e.db, "eng", up.URL, "")
	if err != nil {
		t.Fatal(err)
	}

	resp := e.do(t, "POST", fmt.Sprintf("/api/admin/backends/%d/probe", b.ID), "", admin)
	if resp.StatusCode != 200 {
		bb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("probe = %d: %s", resp.StatusCode, bb)
	}
	var probed struct {
		OK     bool             `json:"ok"`
		Models []map[string]any `json:"models"`
	}
	ubDecode(t, resp, &probed)
	resp.Body.Close()
	if !probed.OK || len(probed.Models) != 3 {
		t.Fatalf("probe = %+v", probed)
	}
	byID := map[string]map[string]any{}
	for _, m := range probed.Models {
		byID[m["id"].(string)] = m
	}
	rich := byID["rich"]
	if rich["context_length"] != float64(262144) || rich["max_tokens_cap"] != float64(8192) ||
		rich["max_tokens_default"] != float64(1024) {
		t.Errorf("proposal for rich = %v, want the engine's meta", rich)
	}
	// A model without meta, and one with garbage meta, carry NO proposal
	// fields at all (omitted, not zero-filled) — and the probe still lists
	// every model.
	for _, id := range []string{"plain", "junk"} {
		if _, ok := byID[id]["max_tokens_cap"]; ok {
			t.Errorf("%s carries a max_tokens_cap proposal: %v", id, byID[id])
		}
	}

	// Add the rich model: it lands UNSET (the probe only proposes).
	resp = e.do(t, "POST", fmt.Sprintf("/api/admin/backends/%d/models", b.ID),
		`{"model_ids":["rich"]}`, admin)
	if resp.StatusCode != 201 {
		bb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("add = %d: %s", resp.StatusCode, bb)
	}
	var added struct {
		Created []store.Model `json:"created"`
	}
	ubDecode(t, resp, &added)
	resp.Body.Close()
	if len(added.Created) != 1 || added.Created[0].MaxTokensCap != 0 {
		t.Fatalf("created = %+v, want one unset row", added.Created)
	}
	mID := added.Created[0].ID

	// Admin sets a value of its OWN choosing (different from the engine's).
	if resp := e.do(t, "PATCH", fmt.Sprintf("/api/admin/models/%d", mID),
		`{"max_tokens_cap":4096}`, admin); resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatal("admin PATCH failed")
	}

	// Re-probe against an engine now advertising a DIFFERENT cap: the
	// response proposes the engine's number, but the catalog keeps the
	// admin's — a probe never overwrites.
	advertised = 16384
	resp = e.do(t, "POST", fmt.Sprintf("/api/admin/backends/%d/probe", b.ID), "", admin)
	ubDecode(t, resp, &probed)
	resp.Body.Close()
	for _, m := range probed.Models {
		if m["id"] == "rich" && m["max_tokens_cap"] != float64(16384) {
			t.Errorf("re-probe proposal = %v, want the engine's fresh 16384", m["max_tokens_cap"])
		}
	}
	cur, err := store.ModelByID(e.db, mID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.MaxTokensCap != 4096 {
		t.Errorf("stored cap = %d after re-probe, want the admin's 4096 (proposals never overwrite)",
			cur.MaxTokensCap)
	}
}

// Owners edit the output limits on their own models exactly like
// context_length (#36 field set): set, clear, negative → 400, audited.
func TestUserPatchOutLimits(t *testing.T) {
	e := newTestEnv(t, ubUpstream())
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")

	m := umModel(t, e, alice, "gpu1")
	idPath := pathf("/api/models/%d", m.ID)

	resp := e.do(t, "PATCH", idPath, `{"max_tokens_cap":8192,"max_tokens_default":512}`, alice)
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("owner set = %d: %s", resp.StatusCode, b)
	}
	var got store.Model
	ubDecode(t, resp, &got)
	resp.Body.Close()
	if got.MaxTokensCap != 8192 || got.MaxTokensDefault != 512 {
		t.Errorf("stored = %d/%d, want 8192/512", got.MaxTokensCap, got.MaxTokensDefault)
	}
	// Pair rule (#37 review): effective default may not exceed effective
	// cap — same rule and message as the admin route.
	if resp := e.do(t, "PATCH", idPath, `{"max_tokens_default":9999}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("default above cap = %d, want 400", resp.StatusCode)
	}
	if resp := e.do(t, "PATCH", idPath, `{"max_tokens_cap":256,"max_tokens_default":512}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("shrinking cap below the default = %d, want 400", resp.StatusCode)
	}
	for _, body := range []string{`{"max_tokens_cap":-1}`, `{"max_tokens_default":-1}`} {
		if resp := e.do(t, "PATCH", idPath, body, alice); resp.StatusCode != 400 {
			resp.Body.Close()
			t.Errorf("PATCH %s = %d, want 400", body, resp.StatusCode)
		}
	}
	resp = e.do(t, "PATCH", idPath, `{"max_tokens_cap":0,"max_tokens_default":0}`, alice)
	ubDecode(t, resp, &got)
	resp.Body.Close()
	if got.MaxTokensCap != 0 || got.MaxTokensDefault != 0 {
		t.Errorf("after clear = %d/%d, want 0/0", got.MaxTokensCap, got.MaxTokensDefault)
	}
}
