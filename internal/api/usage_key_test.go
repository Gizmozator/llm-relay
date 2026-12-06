// API-level tests for the per-key usage filter (ticket #44): key_id narrows
// summary/detail/requests/export to one key; on the personal routes a
// foreign or unknown key id is a 400 (the filter must not double as a probe
// for other users' key ids), while the admin routes may name any key.
// GET /api/admin/keys?user_id= feeds the cascading Key dropdown.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// keyFixture: alice owns two real keys (laptop, phone) with rows on both
// plus one no-local-key row (synthetic federation key, api_key_id 0); bob
// owns one key (work) with one row. Real api_keys rows matter here — the
// ownership check reads that table, unlike the #27 fixtures that seed bare
// key ids.
type keyFixture struct {
	aliceID, bobID          int64
	aliceLaptop, alicePhone int64
	bobWork                 int64
	alice                   string // session token
}

func seedKeyUsers(t *testing.T, e *testEnv, admin string) keyFixture {
	t.Helper()
	var f keyFixture
	f.aliceID = seedHistoryUser(t, e, admin, "alice")
	f.bobID = seedHistoryUser(t, e, admin, "bob")
	mk := func(user int64, name string) int64 {
		k, err := store.CreateKey(e.db, user, name, "hash-"+name, "sk-"+name)
		if err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	f.aliceLaptop = mk(f.aliceID, "laptop")
	f.alicePhone = mk(f.aliceID, "phone")
	f.bobWork = mk(f.bobID, "work")
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-20T10:00:00Z", UserID: f.aliceID, KeyID: f.aliceLaptop,
		KeyName: "laptop", Endpoint: "chat", ModelRequ: "m1", Prompt: 10, CostTotal: 5, Status: 200})
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-21T10:00:00Z", UserID: f.aliceID, KeyID: f.aliceLaptop,
		KeyName: "laptop", Endpoint: "chat", ModelRequ: "m1", Prompt: 7, CostTotal: 3, Status: 200})
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-22T10:00:00Z", UserID: f.aliceID, KeyID: f.alicePhone,
		KeyName: "phone", Endpoint: "chat", ModelRequ: "m2", Prompt: 1, CostTotal: 1, Status: 200})
	// No local key (federation row): visible with no key filter, excluded the
	// moment a specific key is picked. It carries the name production puts on the
	// synthetic key ("federation") so the readers are pinned against the real
	// shape: a synthetic row must still report no key name and bucket under the
	// federation marker (proxy.record never snapshots a name for k.ID == 0).
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-22T11:00:00Z", UserID: f.aliceID, KeyID: 0,
		KeyName: "federation", FedDirection: "consumed", Endpoint: "chat", ModelRequ: "m1",
		Prompt: 2, CostTotal: 2, Status: 200})
	insertReq(t, e, &store.UsageEvent{TS: "2026-11-22T12:00:00Z", UserID: f.bobID, KeyID: f.bobWork,
		KeyName: "work", Endpoint: "chat", ModelRequ: "m1", Prompt: 4, CostTotal: 4, Status: 200})
	f.alice = loginAs(t, e, "alice", "pass123456")
	return f
}

type keySummary struct {
	Totals struct {
		Requests int64 `json:"requests"`
	} `json:"totals"`
}

func decodeSummary(t *testing.T, resp *http.Response) keySummary {
	t.Helper()
	defer resp.Body.Close()
	var d keySummary
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	return d
}

// The personal routes all honor key_id, and the no-local-key row follows the
// ticket semantics: visible unfiltered, gone when a key is picked.
func TestUsageKeyFilterPersonal(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyUsers(t, e, admin)

	q := fmt.Sprintf("%s&key_id=%d", histRange, f.aliceLaptop)
	// summary: two laptop rows (17 prompt), the fed + phone rows excluded.
	if resp := e.do(t, "GET", "/api/usage/summary?"+q+"&group_by=day", "", f.alice); decodeSummary(t, resp).Totals.Requests != 2 {
		t.Errorf("summary key=laptop total != 2")
	}
	if resp := e.do(t, "GET", "/api/usage/summary?"+histRange, "", f.alice); decodeSummary(t, resp).Totals.Requests != 4 {
		t.Errorf("summary unfiltered = want 4 (incl. the no-local-key row)")
	}
	// requests + detail: same narrowing, rows all carry the picked key.
	if d := decodeReqPage(t, e.do(t, "GET", "/api/usage/requests?"+q, "", f.alice)); d.Total != 2 || len(d.Rows) != 2 {
		t.Errorf("requests key=laptop = %d/%d, want 2/2", d.Total, len(d.Rows))
	} else {
		for _, r := range d.Rows {
			if r.KeyName != "laptop" {
				t.Errorf("row leaked other key %q", r.KeyName)
			}
		}
	}
	if d := decodeReqPage(t, e.do(t, "GET", "/api/usage/detail?"+q, "", f.alice)); d.Total != 2 {
		t.Errorf("detail key=laptop = %d, want 2", d.Total)
	}
	// The CSV export shares the filter: X-Total-Count says 2.
	resp := e.do(t, "GET", "/api/usage/requests/export?"+q, "", f.alice)
	resp.Body.Close()
	if got := resp.Header.Get("X-Total-Count"); got != "2" {
		t.Errorf("export X-Total-Count = %q, want 2", got)
	}
	_ = admin
}

// A foreign or unknown key id on a personal route is a 400 on every usage
// surface (requests, summary, detail, export) — never a silent empty result
// that would let the filter probe other users' key ids. The admin routes
// may name any key; the admin's PERSONAL route is scoped like any user's.
func TestUsageKeyFilterOwnership(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyUsers(t, e, admin)

	foreign := fmt.Sprintf("%s&key_id=%d", histRange, f.bobWork)
	unknown := fmt.Sprintf("%s&key_id=%d", histRange, 999_999)
	bad := fmt.Sprintf("%s&key_id=abc", histRange)
	for _, route := range []string{
		"/api/usage/requests?", "/api/usage/summary?", "/api/usage/detail?", "/api/usage/requests/export?",
	} {
		for _, qs := range []string{foreign, unknown} {
			resp := e.do(t, "GET", route+qs, "", f.alice)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s%s = %d, want 400", route, qs, resp.StatusCode)
			}
		}
		if resp := e.do(t, "GET", route+bad, "", f.alice); resp.StatusCode != http.StatusBadRequest {
			resp.Body.Close()
			t.Errorf("%s unparseable key_id = %d, want 400", route, resp.StatusCode)
		}
	}

	// key_id=0 is the store's no-filter sentinel: an explicit 0 must not
	// silently widen the query (ocr #44 round) — rejected on the personal
	// AND the admin routes, where widening would expose every user's rows.
	for _, tc := range []struct{ route, tok string }{
		{"/api/usage/requests?", f.alice},
		{"/api/admin/usage/requests?", admin},
		{"/api/admin/usage/summary?", admin},
	} {
		resp := e.do(t, "GET", tc.route+histRange+"&key_id=0", "", tc.tok)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s key_id=0 = %d, want 400", tc.route, resp.StatusCode)
		}
	}

	// Admin route: any key of any user is filterable, alone or combined
	// with the user filter.
	if d := decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+foreign, "", admin)); d.Total != 1 {
		t.Errorf("admin key=bob's = %d, want 1", d.Total)
	}
	q := fmt.Sprintf("%s&user_id=%d&key_id=%d", histRange, f.aliceID, f.alicePhone)
	if d := decodeReqPage(t, e.do(t, "GET", "/api/admin/usage/requests?"+q, "", admin)); d.Total != 1 {
		t.Errorf("admin user=alice key=phone = %d, want 1", d.Total)
	}
	// The admin's own personal route is scoped to the admin: alice's key is
	// foreign there too.
	if resp := e.do(t, "GET", "/api/usage/requests?"+fmt.Sprintf("%s&key_id=%d", histRange, f.aliceLaptop), "", admin); resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Errorf("admin personal foreign key = %d, want 400", resp.StatusCode)
	}
}

// GET /api/admin/keys?user_id= — the cascading dropdown's option source:
// the user's own key rows (id + name + revoked_at), admin-only, honest on
// bad input. The wire shape is pinned field-by-field: prefix is a literal
// substring of the SECRET key, so no cross-user surface may ever carry it
// (or any other key material / timestamp) — review round #44.
func TestAdminKeysByUser(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyUsers(t, e, admin)

	resp := e.do(t, "GET", fmt.Sprintf("/api/admin/keys?user_id=%d", f.aliceID), "", admin)
	var d struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin keys status %d", resp.StatusCode)
	}
	if len(d.Keys) != 2 {
		t.Fatalf("alice keys = %d, want 2: %+v", len(d.Keys), d.Keys)
	}
	// The whole pin: exactly these three fields, nothing else. A row that
	// grows prefix/key_hash/key_prefix/created_at/last_used_at/user_id — or
	// any other field — fails here before it can ship key material.
	allowed := map[string]bool{"id": true, "name": true, "revoked_at": true}
	names := map[int64]string{}
	for _, k := range d.Keys {
		for field := range k {
			if !allowed[field] {
				t.Errorf("admin keys row leaks field %q: %v", field, k)
			}
		}
		id, _ := k["id"].(float64)
		name, _ := k["name"].(string)
		names[int64(id)] = name
	}
	if names[f.aliceLaptop] != "laptop" || names[f.alicePhone] != "phone" {
		t.Errorf("alice keys = %v, want laptop+phone", names)
	}

	// Bob's list is exactly his own — the cascade never mixes users.
	resp = e.do(t, "GET", fmt.Sprintf("/api/admin/keys?user_id=%d", f.bobID), "", admin)
	d.Keys = nil
	json.NewDecoder(resp.Body).Decode(&d)
	resp.Body.Close()
	if len(d.Keys) != 1 || d.Keys[0]["name"] != "work" {
		t.Errorf("bob keys = %+v, want only work", d.Keys)
	}

	for _, bad := range []string{"", "?user_id=abc", "?user_id=0", "?user_id=-3"} {
		resp := e.do(t, "GET", "/api/admin/keys"+bad, "", admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("admin keys %q = %d, want 400", bad, resp.StatusCode)
		}
	}
	if resp := e.do(t, "GET", "/api/admin/keys?user_id=999999", "", admin); resp.StatusCode != http.StatusNotFound {
		resp.Body.Close()
		t.Errorf("admin keys unknown user = %d, want 404", resp.StatusCode)
	}
	if resp := e.do(t, "GET", fmt.Sprintf("/api/admin/keys?user_id=%d", f.bobID), "", f.alice); resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Errorf("user on admin keys = %d, want 403", resp.StatusCode)
	}
}

// The two failure classes behind the key_id check must not share a wire
// shape (ocr #44 round): a foreign/unknown id is the honest 400 with its
// message; a store failure behind the check is a generic 500 — the driver
// text never reaches the client, and the status does not blame the caller's
// filter for a server-side fault.
func TestUsageKeyScopeErrorClasses(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)
	f := seedKeyUsers(t, e, admin)

	var er struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	// 400 class: foreign key, honest message.
	resp := e.do(t, "GET", "/api/usage/summary?"+histRange+fmt.Sprintf("&key_id=%d", f.bobWork), "", f.alice)
	json.NewDecoder(resp.Body).Decode(&er)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("foreign key = %d, want 400", resp.StatusCode)
	}
	if er.Error.Message != "unknown or foreign key_id" {
		t.Errorf("400 message = %q, want the honest filter message", er.Error.Message)
	}

	// 500 class: break the table the ownership check reads — the stand-in
	// for busy/closed-pool/schema failures. The request must answer 500
	// with the generic message on every usage surface, not a 400 carrying
	// the driver text.
	if _, err := e.db.Exec(`ALTER TABLE api_keys RENAME TO api_keys_off`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := e.db.Exec(`ALTER TABLE api_keys_off RENAME TO api_keys`); err != nil {
			t.Errorf("restore api_keys: %v", err)
		}
	})
	for _, route := range []string{"/api/usage/summary?", "/api/usage/detail?", "/api/usage/requests?", "/api/usage/requests/export?"} {
		resp := e.do(t, "GET", route+histRange+fmt.Sprintf("&key_id=%d", f.aliceLaptop), "", f.alice)
		er.Error.Message = ""
		json.NewDecoder(resp.Body).Decode(&er)
		resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s store-failure key check = %d, want 500", route, resp.StatusCode)
		}
		if er.Error.Message != "internal error" {
			t.Errorf("%s leaked %q, want the generic message", route, er.Error.Message)
		}
	}
}
