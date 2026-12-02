// Output-token limits (#37) on the agent-facing surfaces: the /v1/models
// extensions (omit-when-unset with byte-identity for unset rows) and the
// utilization rows (physical cap, pool min-fold).
package proxy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// The exact /v1/models payload for a model that carries no sizing values.
// #37 pinned this byte-identical to the pre-#37 shape; #119 deliberately
// widened it: input_modalities/output_modalities are ALWAYS emitted (the
// text/text default is a statement, not an absence — unlike the omitempty
// sizing trio). Everything before the two arrays keeps its exact #37
// bytes and field order.
const v1ModelsUnsetBytes = `{"data":[{"id":"pub-model","object":"model","owned_by":"llm-relay",` +
	`"input_modalities":["text"],"output_modalities":["text"]}],"object":"list"}` + "\n"

func TestV1ModelsExactShapeWhenUnset(t *testing.T) {
	h := newHarness(t, agentUpstream())
	resp := agentGet(t, h.server.URL+"/v1/models", h.key)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != v1ModelsUnsetBytes {
		t.Errorf("unset /v1/models = %q, want exact %q", body, v1ModelsUnsetBytes)
	}
}

func TestV1ModelsCarriesSizingFields(t *testing.T) {
	h := newHarness(t, agentUpstream())
	// Only cap + default set: context_length must stay omitted (per-field
	// omit, not all-or-nothing).
	if err := store.UpdateModelMeta(h.db, 1, nil, nil, nil, nil, nil,
		ptr(8192), ptr(1024)); err != nil {
		t.Fatal(err)
	}
	resp := agentGet(t, h.server.URL+"/v1/models", h.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	want := `{"data":[{"id":"pub-model","object":"model","owned_by":"llm-relay",` +
		`"max_tokens_cap":8192,"max_tokens_default":1024,` +
		`"input_modalities":["text"],"output_modalities":["text"]}],"object":"list"}` + "\n"
	if string(body) != want {
		t.Errorf("set /v1/models = %q, want %q", body, want)
	}

	// Context too: the trio keeps its place, extensions follow in the
	// engine's own names.
	if err := store.UpdateModelMeta(h.db, 1, ptr(262144), nil, nil, nil, nil,
		ptr(8192), ptr(1024)); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, h.server.URL+"/v1/models", h.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{`"id":"pub-model"`, `"object":"model"`, `"owned_by":"llm-relay"`,
		`"context_length":262144`, `"max_tokens_cap":8192`, `"max_tokens_default":1024`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body %q missing %s", body, want)
		}
	}
}

// Utilization rows carry the cap: physical rows their own, pool rows the
// min over accepting members with 0 = unset never winning (the merged
// number is one every accepting member honors).
func TestUtilizationCarriesOutCap(t *testing.T) {
	h := newHarness(t, agentUpstream())
	if err := store.UpdateModelMeta(h.db, 1, nil, nil, nil, nil, nil,
		ptr(8192), nil); err != nil {
		t.Fatal(err)
	}

	var r struct {
		Models []struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			MaxTokensCap int64  `json:"max_tokens_cap"`
		} `json:"models"`
	}
	resp := agentGet(t, h.server.URL+"/v1/utilization", h.key)
	json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	if len(r.Models) != 1 || r.Models[0].MaxTokensCap != 8192 {
		t.Fatalf("physical row = %+v, want max_tokens_cap 8192", r.Models)
	}

	// A second member WITHOUT a cap joins a group: the pool row must
	// report 8192 (the stated value), not 0.
	m2, err := store.CreateModel(h.db, 1, "up-id-2", "member-b")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: 1}, {ModelID: m2.ID}}); err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &on, nil); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, h.server.URL+"/v1/utilization", h.key)
	json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	var pool *struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		MaxTokensCap int64  `json:"max_tokens_cap"`
	}
	for i := range r.Models {
		if r.Models[i].Name == "pool" {
			pool = &r.Models[i]
		}
	}
	if pool == nil || pool.ID >= 0 || pool.MaxTokensCap != 8192 {
		t.Fatalf("pool row = %+v, want synthetic id and max_tokens_cap 8192 (0 never wins)", pool)
	}

	// member-b states a SMALLER cap: the min takes over.
	if err := store.UpdateModelMeta(h.db, m2.ID, nil, nil, nil, nil, nil,
		ptr(2048), nil); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, h.server.URL+"/v1/utilization", h.key)
	json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	for _, m := range r.Models {
		if m.Name == "pool" && m.MaxTokensCap != 2048 {
			t.Errorf("pool cap = %d, want 2048 (min over accepting members)", m.MaxTokensCap)
		}
	}
}

// The public agent guide must document the sizing fields (acceptance: the
// guide mentions the cap so agents size max_tokens correctly).
func TestAgentGuideDocumentsOutLimits(t *testing.T) {
	h := newHarness(t, agentUpstream())
	resp, err := http.Get(h.server.URL + "/v1/agent-guide")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"max_tokens_cap", "max_tokens_default", "context_length"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("agent guide missing %q", want)
		}
	}
}
