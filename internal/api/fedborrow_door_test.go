// The hub admin's door on borrowed rows (ticket #116): on a HUB, a
// materialized row (backend peer://<n>) accepts exactly fed_visibility
// (off/all/allowlist + peer allowlist), visibility, enabled and the alias —
// everything else stays peer-owned. On a spoke or standalone box the freeze
// is total (the stored flags there are inert: a spoke never re-advertises),
// and spoke-side row forms (hub://…, peer://c…) stay frozen everywhere.
package api_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// becomeHub configures the box as a hub — the door reads the role from the
// settings row (the same source the store gates read), so setting the key is
// all the API needs; no live federation manager is involved.
func becomeHub(t *testing.T, e *testEnv) {
	t.Helper()
	if err := store.SetSetting(e.db, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
}

// newPeer seeds a peer registration (the allowlist names these).
func newPeer(t *testing.T, e *testEnv, name string) int64 {
	t.Helper()
	u, err := store.CreateUser(e.db, name, "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(e.db, name, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestHubBorrowedDoor(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	becomeHub(t, e)
	dest := newPeer(t, e, "spoke-b")
	origin := newPeer(t, e, "spoke-a")
	m := newFederatedModel(t, e, "peerA", store.PeerBackendURL(origin), "borrowed")

	// The door's fields all land, one at a time.
	ok := []struct {
		body  string
		check func(t *testing.T, got *store.Model)
	}{
		{`{"enabled":false}`, func(t *testing.T, g *store.Model) {
			if g.Enabled {
				t.Error("enabled=false not applied")
			}
		}},
		{`{"enabled":true}`, func(t *testing.T, g *store.Model) {
			if !g.Enabled {
				t.Error("enabled=true not applied")
			}
		}},
		{`{"visibility":"internal"}`, func(t *testing.T, g *store.Model) {
			if g.Visibility != "internal" {
				t.Error("visibility not applied")
			}
		}},
		{`{"visibility":"public"}`, func(t *testing.T, g *store.Model) {
			if g.Visibility != "public" {
				t.Error("visibility not applied")
			}
		}},
		{`{"fed_visibility":"all"}`, func(t *testing.T, g *store.Model) {
			if g.FedVisibility != "all" {
				t.Error("fed_visibility not applied")
			}
		}},
		{`{"fed_visibility":"off"}`, func(t *testing.T, g *store.Model) {
			if g.FedVisibility != "off" {
				t.Error("fed_visibility not applied")
			}
		}},
		{`{"alias":"friendly"}`, func(t *testing.T, g *store.Model) {
			if g.Alias != "friendly" {
				t.Error("alias not applied (#52 path unchanged)")
			}
		}},
	}
	for _, tc := range ok {
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), tc.body, tok)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("PATCH %s = %d, want 200 (%s)", tc.body, resp.StatusCode, errMessage(t, resp))
			continue
		}
		resp.Body.Close()
		got, err := store.ModelByID(e.db, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		tc.check(t, got)
	}

	// The paired allowlist write: mode + peers in one PATCH.
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID),
		`{"fed_visibility":"allowlist","fed_peer_ids":[`+itoa64(dest)+`]}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("allowlist PATCH = %d (%s)", resp.StatusCode, errMessage(t, resp))
	}
	resp.Body.Close()
	got, err := store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "allowlist" || len(got.FedPeerIDs) != 1 || got.FedPeerIDs[0] != dest {
		t.Errorf("allowlist not persisted: %s %v", got.FedVisibility, got.FedPeerIDs)
	}
	// fed_peer_ids rides the projection (#116): the GET shows the list.

	// Refusals — each with the door's own message where the ticket defines
	// one, the existing frozen-field message everywhere else.
	refused := []struct {
		body string
		want string // substring; "" = any message
	}{
		// 'owner' is user-derived: never on a borrowed row.
		{`{"fed_visibility":"owner"}`, "must be off, all or allowlist"},
		// peers without the mode are meaningless.
		{`{"fed_peer_ids":[` + itoa64(dest) + `]}`, "fed_peer_ids requires fed_visibility=allowlist"},
		{`{"fed_visibility":"all","fed_peer_ids":[` + itoa64(dest) + `]}`, "fed_peer_ids requires fed_visibility=allowlist"},
		// unknown peer id.
		{`{"fed_visibility":"allowlist","fed_peer_ids":[424242]}`, "unknown peer"},
		// the user allowlist is NOT part of the borrowed door.
		{`{"fed_visibility":"allowlist","fed_user_ids":[1]}`, "only the alias can be edited"},
		// everything else keeps the existing peer-owned refusals: a patch
		// that touches NO door field gets the "cannot edit" phrasing, one
		// that mixes a door field with a peer-owned one gets the reflection
		// sweep's phrasing.
		{`{"name":"renamed"}`, "cannot edit a federated model's settings"},
		{`{"price_in":1}`, "cannot edit a federated model's settings"},
		{`{"enabled":false,"name":"renamed"}`, "only the alias can be edited"},
		{`{}`, "cannot edit a federated model's settings"},
	}
	for _, tc := range refused {
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), tc.body, tok)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d, want 400 (%s)", tc.body, resp.StatusCode, errMessage(t, resp))
			continue
		}
		if msg := errMessage(t, resp); tc.want != "" && !contains(msg, tc.want) {
			t.Errorf("PATCH %s: message %q lacks %q", tc.body, msg, tc.want)
		} else if msg := errMessage(t, resp); msg == "" {
			t.Errorf("PATCH %s: empty error message", tc.body)
		}
	}
	// The refused allowlist PATCH above committed nothing: the row still
	// carries the accepted list from the successful write.
	got, err = store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "allowlist" || len(got.FedPeerIDs) != 1 || got.FedPeerIDs[0] != dest {
		t.Errorf("refused patches mutated the row: %s %v", got.FedVisibility, got.FedPeerIDs)
	}
	// #116 ocr: 'allowlist' with NO list is legal — "nobody yet" is the
	// state the UI needs while ticking the first peer (a bare mode PATCH
	// must not 400), and it is fail-closed: no peer may see or use the row.
	for _, body := range []string{`{"fed_visibility":"all"}`, `{"fed_visibility":"allowlist"}`, `{"fed_visibility":"allowlist","fed_peer_ids":[]}`} {
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("PATCH %s = %d, want 200 (%s)", body, resp.StatusCode, errMessage(t, resp))
			continue
		}
		resp.Body.Close()
	}
	if vis, err := store.FedBorrowVisible(e.db, m.ID, dest); err != nil || vis {
		t.Errorf("empty allowlist visible to peer = %v (err %v), want false", vis, err)
	}
}

// The door is HUB-only: the same peer:// row on a spoke (or a standalone box,
// covered by fedmodel_guard_test.go) stays fully frozen — the stored flags
// there are inert (a spoke never re-advertises), and editing them would lie.
func TestBorrowedDoorClosedOffHub(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if err := store.SetSetting(e.db, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	m := newFederatedModel(t, e, "peerS", store.PeerBackendURL(12), "spoke-view")
	for _, body := range []string{
		`{"fed_visibility":"all"}`,
		`{"enabled":false}`,
		`{"visibility":"internal"}`,
		`{"fed_visibility":"allowlist","fed_peer_ids":[1]}`,
	} {
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("spoke PATCH %s = %d, want 400 (%s)",
				body, resp.StatusCode, errMessage(t, resp))
		} else {
			resp.Body.Close()
		}
	}
}

// On a HUB, the spoke-side row forms stay frozen: hub://… (this box's own
// spoke view of its hub) and peer://c… (a borrowed row reached through a
// connection) are not hub-borrowed rows — the door's backend test is
// peer:// with no connection segment.
func TestHubSpokeSideFormsStayFrozen(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	becomeHub(t, e)
	hubRow := newFederatedModel(t, e, "hub-fed", "hub://federation", "hub-row")
	connRow := newFederatedModel(t, e, "peerVia", store.PeerBackendURLVia(3, 4), "conn-row")
	for _, m := range []*store.Model{hubRow, connRow} {
		for _, body := range []string{`{"enabled":false}`, `{"fed_visibility":"all"}`} {
			resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s PATCH %s = %d, want 400 (%s)",
					m.Name, body, resp.StatusCode, errMessage(t, resp))
			} else {
				resp.Body.Close()
			}
		}
	}
}

// fed_peer_ids on a LOCAL row is refused even on a hub: the borrowed-row
// allowlist has no meaning for a row this box provides.
func TestFedPeerIDsOnLocalRow(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	becomeHub(t, e)
	local := newCatalogModel(t, e, "node-a", "local-row")
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", local.ID),
		`{"fed_visibility":"allowlist","fed_peer_ids":[1]}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("local fed_peer_ids PATCH = %d, want 400 (%s)",
			resp.StatusCode, errMessage(t, resp))
	} else if msg := errMessage(t, resp); !contains(msg, "only editable on a borrowed model") {
		t.Errorf("message %q lacks the borrowed-row phrasing", msg)
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
