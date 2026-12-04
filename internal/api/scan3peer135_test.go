// Scan-3 peering fixes (#135): the share-list patch resolves its omitted
// halves inside the store transaction, and the delete purge slug mirrors
// the materializer's name fallback.
package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

// The share editor's patch semantics must survive the move into the store:
// an omitted half keeps the stored half (the old handler-side merge did too
// — this pins the endpoint contract over the new setter), and an unknown
// link answers 404 from the setter's own door.
func TestPeerLinkSharePatchHalves(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	link, _, err := store.CreatePeerLink(e.db, "to-b", "https://127.0.0.1:1", "t", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(e.db, "share-eng", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, b.ID, "up", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(e.db, "pool-a")
	if err != nil {
		t.Fatal(err)
	}
	sharePath := "/api/admin/peering/links/" + itoa64(link.ID) + "/share"
	// Seed both halves wholesale.
	resp := e.do(t, "PUT", sharePath,
		`{"model_ids":[`+itoa64(m.ID)+`],"group_ids":[`+itoa64(g.ID)+`]}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("seed share = %d", resp.StatusCode)
	}
	// Patch the model half only: the group half must survive.
	resp = e.do(t, "PUT", sharePath, `{"model_ids":[]}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch share = %d", resp.StatusCode)
	}
	resp = e.do(t, "GET", sharePath, "", login(t, e))
	var share struct {
		ModelIDs []int64 `json:"model_ids"`
		GroupIDs []int64 `json:"group_ids"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(share.ModelIDs) != 0 || len(share.GroupIDs) != 1 || share.GroupIDs[0] != g.ID {
		t.Fatalf("after half-patch = %v/%v, want []/[%d]", share.ModelIDs, share.GroupIDs, g.ID)
	}
	// Unknown link: 404 from the setter (the old pre-read branch never
	// fired — PeerLinkShare answers empty slices, not ErrNotFound).
	resp = e.do(t, "PUT", "/api/admin/peering/links/99/share", `{"model_ids":[]}`, login(t, e))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("share put unknown link = %d, want 404", resp.StatusCode)
	}
}
