// GET /v1/models/{id} (#122): the single-model fetch over the SAME public
// catalog as the list — byte-identical entries (no drift possible between
// what is listed and what is fetchable), groups resolve like the list, and
// every miss (unknown / disabled / internal-hidden) answers the SAME
// OpenAI 404 so the endpoint cannot probe hidden rows.
package proxy_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// get issues an authenticated GET against the harness mux.
func (h *harness) get(t *testing.T, path string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.server.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// listEntry returns the raw JSON of one entry from the /v1/models list (nil
// when the name is not listed).
func listEntry(t *testing.T, h *harness, name string) json.RawMessage {
	t.Helper()
	resp := h.get(t, "/v1/models")
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("list status = %d", resp.StatusCode)
	}
	var list struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list.Object != "list" {
		t.Fatalf("list shape broken: %s", raw)
	}
	for _, e := range list.Data {
		var probe struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(e, &probe) == nil && probe.ID == name {
			return e
		}
	}
	return nil
}

// Hit: the fetched entry is BYTE-EQUAL to the same entry from /v1/models
// (the pin compares the two responses — one builder, no drift possible).
func TestModelInfoEntryByteEqualToList(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	want := listEntry(t, h, "pub-model")
	if want == nil {
		t.Fatal("pub-model missing from the list")
	}
	resp := h.get(t, "/v1/models/pub-model")
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	// The reply is the single entry OBJECT (OpenAI shape — not wrapped in
	// data[]), and its bytes equal the list's entry for the same name.
	var obj map[string]any
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("reply is not a JSON object: %s", got)
	}
	if _, wrapped := obj["data"]; wrapped {
		t.Fatalf("reply must be the bare entry object, got a wrapped list: %s", got)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, want); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(got), compact.Bytes()) {
		t.Errorf("fetched entry differs from the list entry:\n got %s\nwant %s", bytes.TrimSpace(got), compact.Bytes())
	}
}

// The exact OpenAI 404 shape — and the SAME bytes for every miss class, so
// the fetch cannot distinguish "unknown" from "hidden".
func assertModel404(t *testing.T, resp *http.Response, body []byte, name string) {
	t.Helper()
	want := `{"error":{"message":"The model '` + name + `' does not exist","type":"invalid_request_error"}}`
	if resp.StatusCode != 404 {
		t.Fatalf("status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	var got, wantObj any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("404 body is not JSON: %s", body)
	}
	if err := json.Unmarshal([]byte(want), &wantObj); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(got, wantObj) {
		t.Errorf("404 shape = %s, want %s", body, want)
	}
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(ab, bb)
}

// Unknown name → the OpenAI 404.
func TestModelInfoMiss(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	resp := h.get(t, "/v1/models/nope")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assertModel404(t, resp, body, "nope")
}

// A disabled row is not in the catalog → the SAME 404 as unknown (no
// existence leak through status or message).
func TestModelInfoDisabled(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	off := false
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	resp := h.get(t, "/v1/models/pub-model")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assertModel404(t, resp, body, "pub-model")
	if listEntry(t, h, "pub-model") != nil {
		t.Error("disabled row still listed")
	}
}

// An internal-hidden row is not in the catalog → the SAME 404. The fetch
// must not become a probe for rows the catalog deliberately hides.
func TestModelInfoInternalHidden(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	internal := "internal"
	if _, err := store.UpdateModelPatch(h.db, 1, store.ModelPatch{Visibility: &internal}); err != nil {
		t.Fatal(err)
	}
	resp := h.get(t, "/v1/models/pub-model")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assertModel404(t, resp, body, "pub-model")
	if listEntry(t, h, "pub-model") != nil {
		t.Error("internal row still listed")
	}
}

// A group name resolves exactly like the list advertises it, and the entry
// is byte-equal to the list's group entry (modality union included).
func TestModelInfoGroupName(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	grp, err := store.CreateGroup(h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, grp.ID, nil, ptrTrue(),
		[]store.GroupMemberInput{{ModelID: 1, Position: 0}}); err != nil {
		t.Fatal(err)
	}
	want := listEntry(t, h, "pool")
	if want == nil {
		t.Fatal("group missing from the list")
	}
	resp := h.get(t, "/v1/models/pool")
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (group names resolve like the list)", resp.StatusCode)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, want); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(got), compact.Bytes()) {
		t.Errorf("group entry differs from the list entry:\n got %s\nwant %s", bytes.TrimSpace(got), compact.Bytes())
	}
}

// Same auth as the list: a missing/bad key answers the same 401 envelope.
func TestModelInfoAuth(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	req, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models/pub-model", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("status = %d body %s, want 401 (same authKey as the list)", resp.StatusCode, body)
	}
}

// A catalog name containing "/" (names are free-form — "vendor/model"
// upstreams are common and store.CreateModel applies no character rules)
// must be FETCHABLE at exactly the path the list shows. A single-segment
// {id} pattern LISTED such a name but 404'd on the fetch, breaking the
// ticket's own invariant (#122 ocr — the catch-all {rest...} fix).
func TestModelInfoSlashName(t *testing.T) {
	h := newHarness(t, jsonAudioUpstream())
	pub, _, err := store.ModelByName(h.db, "pub-model")
	if err != nil || pub == nil {
		t.Fatalf("pub-model seed missing: %v", err)
	}
	if _, err := store.CreateModel(h.db, pub.BackendID, "up-vendor", "vendor/model"); err != nil {
		t.Fatal(err)
	}
	entry := listEntry(t, h, "vendor/model")
	if entry == nil {
		t.Fatal("slash-name model is not listed")
	}
	resp := h.get(t, "/v1/models/vendor/model")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("slash-name fetch status = %d, want 200: %s", resp.StatusCode, body)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, entry); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(body), compact.Bytes()) {
		t.Errorf("fetched entry not byte-equal to the list entry:\n got %s\nwant %s", bytes.TrimSpace(body), compact.Bytes())
	}
}
