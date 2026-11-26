// Spoke-side group API (ticket #30): group CRUD is role-agnostic — a spoke
// admin pools models exactly like a hub admin — and the federation settings
// payload carries the spoke's publish view (names shared, validation
// problems) so the Federation page shows what the hubs will actually see.
package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func fedSpokeView(t *testing.T, e *testEnv, tok string) map[string]any {
	t.Helper()
	resp := e.do(t, "GET", "/api/admin/federation", "", tok)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("GET federation = %d", resp.StatusCode)
	}
	var v map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	spoke, _ := v["spoke"].(map[string]any)
	if spoke == nil {
		t.Fatalf("spoke role must carry the spoke object: %v", v)
	}
	return spoke
}

func strList(v any) []string {
	out := []string{}
	if l, ok := v.([]any); ok {
		for _, s := range l {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func TestSpokeGroupCRUDAndPublishView(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if err := store.PutFederationSettings(e.db, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: "https://relay.example.fi", HubToken: "fed-test",
	}); err != nil {
		t.Fatal(err)
	}

	m1 := newCatalogModel(t, e, "node-a", "coder-a")
	m2 := newCatalogModel(t, e, "node-b", "coder-b")
	for _, m := range []*store.Model{m1, m2} {
		if err := store.SetModelFedVisibility(e.db, m.ID, store.FedVisAll, nil); err != nil {
			t.Fatal(err)
		}
	}

	// Group CRUD under the spoke role: create → members → enable, all 2xx
	// (the endpoints were never spoke-gated; this pins that down).
	resp := e.do(t, "POST", "/api/admin/groups", `{"name":"coder"}`, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create group under spoke role = %d, want 201", resp.StatusCode)
	}
	var g groupResp
	json.NewDecoder(resp.Body).Decode(&g)
	resp.Body.Close()
	if _, err := store.UpdateGroup(e.db, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, "PATCH", pathf("/api/admin/groups/%d", g.ID), `{"enabled":true}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable group under spoke role = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	// The publish view: the group name is shared, its members are not
	// named, and nothing is held back.
	spoke := fedSpokeView(t, e, tok)
	names := strings.Join(strList(spoke["publish_names"]), ",")
	if names != "coder" {
		t.Fatalf("publish_names = %q, want coder (members hidden behind the group)", names)
	}
	if problems := strList(spoke["publish_problems"]); len(problems) != 0 {
		t.Fatalf("publish_problems = %v, want none", problems)
	}

	// Mixed prices: the group drops out of the names and the problem line
	// arrives — recomputed on every read, no push needed.
	five := int64(5)
	if _, err := store.UpdateModel(e.db, m2.ID, nil, nil,
		[4]*int64{&five, nil, nil, nil}); err != nil {
		t.Fatal(err)
	}
	spoke = fedSpokeView(t, e, tok)
	if names := strList(spoke["publish_names"]); len(names) != 0 {
		t.Fatalf("publish_names = %v, want empty (mixed-price group held back)", names)
	}
	if problems := strList(spoke["publish_problems"]); len(problems) != 1 ||
		!strings.Contains(problems[0], "Group coder members have different prices") {
		t.Fatalf("publish_problems = %v, want the align-prices line", problems)
	}

	// Group DELETE works under the spoke role too, and the members come
	// back individually.
	resp = e.do(t, "DELETE", pathf("/api/admin/groups/%d", g.ID), "", tok)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete group under spoke role = %d, want 204", resp.StatusCode)
	}
	spoke = fedSpokeView(t, e, tok)
	if names := strings.Join(strList(spoke["publish_names"]), ","); names != "coder-a,coder-b" {
		t.Fatalf("after delete publish_names = %q, want coder-a,coder-b", names)
	}

	// Unknown ≠ empty: when the publish-set query itself fails, BOTH fields
	// are omitted from the payload — the client must render "unavailable",
	// never a clean empty set. Break the query by dropping a table it reads.
	if _, err := e.db.Exec(`DROP TABLE model_group_members`); err != nil {
		t.Fatal(err)
	}
	spoke = fedSpokeView(t, e, tok)
	if _, ok := spoke["publish_names"]; ok {
		t.Fatalf("publish_names present on a failed publish-set query, want omitted: %v", spoke)
	}
	if _, ok := spoke["publish_problems"]; ok {
		t.Fatalf("publish_problems present on a failed publish-set query, want omitted: %v", spoke)
	}
	// The rest of the settings payload still answers (no 500): the spoke
	// object is there, just without the publish view.
	if _, ok := spoke["connected"]; !ok {
		t.Fatalf("spoke object lost its channel state: %v", spoke)
	}
}
