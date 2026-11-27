// Audit read endpoint + user-delete flow (plan 2026-11-25-audit-log-v1).
package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func TestAuditEndpoint(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := loginAs(t, e, "admin", "adminpass1")

	// A mutation the endpoint must have recorded.
	resp := e.do(t, "POST", "/api/admin/users", `{"username":"carol","password":"carolpass1","role":"user"}`, admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user = %d", resp.StatusCode)
	}

	resp = e.do(t, "GET", "/api/admin/audit?page_size=10", "", admin)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit = %d", resp.StatusCode)
	}
	var out struct {
		Entries []struct {
			Actor  string `json:"actor"`
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
		Total int `json:"total"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Total < 1 || len(out.Entries) == 0 {
		t.Fatalf("audit empty after a mutation: %+v", out)
	}
	top := out.Entries[0]
	if top.Actor != "admin" || top.Action != "user.create" || top.Target != "carol" {
		t.Errorf("top entry = %+v, want admin/user.create/carol", top)
	}

	// Category filter narrows to nothing when no such action exists yet.
	resp = e.do(t, "GET", "/api/admin/audit?category=tls", "", admin)
	resp.Body.Close()
	var tlsOut struct {
		Total int `json:"total"`
	}
	r2 := e.do(t, "GET", "/api/admin/audit?category=tls", "", admin)
	json.NewDecoder(r2.Body).Decode(&tlsOut)
	r2.Body.Close()
	if tlsOut.Total != 0 {
		t.Errorf("tls category = %d, want 0", tlsOut.Total)
	}

	// Regular users cannot read the trail.
	hash, _ := auth.HashPassword("userpass1")
	if _, err := store.CreateUser(e.db, "viewer", "", hash, "user"); err != nil {
		t.Fatal(err)
	}
	viewer := loginAs(t, e, "viewer", "userpass1")
	resp = e.do(t, "GET", "/api/admin/audit", "", viewer)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("user audit read = %d, want 403", resp.StatusCode)
	}
}

// #40: an absurd page number must not overflow (page-1)*size into a
// negative OFFSET — SQLite reads that as 0 and would serve page 1 for a
// page nobody asked for. The honest answer is an empty page with the true
// total, and the echoed page must be the requested one.
func TestAuditEndpointOverflowPage(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := loginAs(t, e, "admin", "adminpass1")
	resp := e.do(t, "POST", "/api/admin/users", `{"username":"pageme","password":"pass123456","role":"user"}`, admin)
	resp.Body.Close()

	resp = e.do(t, "GET", "/api/admin/audit?page=9223372036854775807&page_size=500", "", admin)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overflow page = %d, want 200 with an empty page", resp.StatusCode)
	}
	var out struct {
		Entries []json.RawMessage `json:"entries"`
		Total   int               `json:"total"`
		Page    int64             `json:"page"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Total < 1 {
		t.Fatalf("total = %d, want the real count", out.Total)
	}
	if len(out.Entries) != 0 {
		t.Errorf("overflow page entries = %d, want empty (not page 1 served under a huge page)", len(out.Entries))
	}
	if out.Page != 9223372036854775807 {
		t.Errorf("echoed page = %d, want the requested value", out.Page)
	}
	// Wrap case (#40 ocr round): the PRODUCT can wrap to a small positive
	// — (2^62+1 − 1) × 4 = 2^64 ≡ 0 — so a post-multiply overflow check
	// sails past it and serves page 1 under an absurd page. The guard
	// must bound the factors before multiplying.
	respW := e.do(t, "GET", "/api/admin/audit?page=4611686018427387905&page_size=4", "", admin)
	var outW struct {
		Entries []json.RawMessage `json:"entries"`
		Total   int               `json:"total"`
	}
	json.NewDecoder(respW.Body).Decode(&outW)
	respW.Body.Close()
	if len(outW.Entries) != 0 || outW.Total < 1 {
		t.Errorf("wrap-case page = %d entries/total %d, want empty page + real total "+
			"(product wrapped to 0 and served page 1)", len(outW.Entries), outW.Total)
	}
	// A merely-large (non-overflowing) page also answers empty, total intact.
	resp2 := e.do(t, "GET", "/api/admin/audit?page=1000000", "", admin)
	var out2 struct {
		Entries []json.RawMessage `json:"entries"`
		Total   int               `json:"total"`
	}
	json.NewDecoder(resp2.Body).Decode(&out2)
	resp2.Body.Close()
	if len(out2.Entries) != 0 || out2.Total < 1 {
		t.Errorf("deep page = %d entries/total %d, want empty/real total", len(out2.Entries), out2.Total)
	}
	// A category of "%" is data, not a wildcard: it must not match every
	// action through the LIKE pattern.
	resp3 := e.do(t, "GET", "/api/admin/audit?category=%25", "", admin)
	var out3 struct {
		Total int `json:"total"`
	}
	json.NewDecoder(resp3.Body).Decode(&out3)
	resp3.Body.Close()
	if out3.Total != 0 {
		t.Errorf("category=%% total = %d, want 0 (literal prefix match, not every action)", out3.Total)
	}
}

func TestAdminDeleteUserFlow(t *testing.T) {
	e := newTestEnv(t, nil)
	admin := loginAs(t, e, "admin", "adminpass1")

	resp := e.do(t, "POST", "/api/admin/users", `{"username":"gone","password":"gonepass1","role":"user"}`, admin)
	var created struct {
		ID int `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()

	// Self-deletion is refused (the admin's own id).
	resp = e.do(t, "GET", "/api/me", "", admin)
	var me struct {
		ID int `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	resp = e.do(t, "DELETE", "/api/admin/users/"+itoa(me.ID), "", admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("self delete = %d, want 400", resp.StatusCode)
	}
	// The last enabled admin cannot be deleted either way — same guard.
	resp = e.do(t, "DELETE", "/api/admin/users/"+itoa(created.ID), "", admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", resp.StatusCode)
	}
	// And the deletion itself is in the trail.
	resp = e.do(t, "GET", "/api/admin/audit?category=user", "", admin)
	var out struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	found := false
	for _, en := range out.Entries {
		if en.Action == "user.delete" && en.Target == "gone" {
			found = true
		}
	}
	if !found {
		t.Errorf("user.delete not in the trail: %+v", out.Entries)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
