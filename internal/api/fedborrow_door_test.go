// The hub admin's door on borrowed rows (ticket #116): on a HUB, a
// materialized row (backend peer://<n>) accepts exactly fed_visibility
// (off/all/allowlist + peer allowlist), visibility, enabled and the alias —
// everything else stays peer-owned. On a spoke or standalone box the freeze
// is total (the stored flags there are inert: a spoke never re-advertises),
// and spoke-side row forms (hub://…, peer://c…) stay frozen everywhere.
//
// `server_owned` sits outside that sweep — it is on the federation wire but is
// not a field of the PATCH request struct, so alone it trips the pre-sweep rule
// and riding along it is dropped without a word (#159).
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

// The door's two refusals name the check that fired, so a test can tell them
// apart (#159): the pre-sweep rule ("the body mentioned none of the admin-owned
// fields") speaks the first phrase, the reflection sweep the second.
const (
	preSweepRefusal = "cannot edit a federated model's settings - managed by the peer"
	sweepRefusal    = "only the alias can be edited on a federated model - every other field is managed by the peer"
)

// serverOwnedCol reads models.server_owned straight from the column: the API
// projection does not carry the flag (it is the provider's word, never
// editable here), so the column is the only way to see whether a PATCH touched
// it.
func serverOwnedCol(t *testing.T, e *testEnv, id int64) bool {
	t.Helper()
	var n int
	if err := e.db.QueryRow(`SELECT server_owned FROM models WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n != 0
}

// seedServerOwned sets the flag the way a catalog push does — the materializer
// is the only production writer of this column.
func seedServerOwned(t *testing.T, e *testEnv, id int64, v bool) {
	t.Helper()
	n := 0
	if v {
		n = 1
	}
	if _, err := e.db.Exec(`UPDATE models SET server_owned=? WHERE id=?`, n, id); err != nil {
		t.Fatal(err)
	}
}

// flagBody builds `{"<field>":<value>,"server_owned":<flag>}` — the riding
// cases. aloneBody is the flag with nothing riding on it. In both the flag is
// sent as the opposite of the seeded column value, so a write would be visible.
func flagBody(field, value string, flag bool) string {
	return `{"` + field + `":` + value + `,"server_owned":` + strconv.FormatBool(flag) + `}`
}

func aloneBody(flag bool) string { return `{"server_owned":` + strconv.FormatBool(flag) + `}` }

// #159: `server_owned` is provider-declared on the federation wire but is NOT a
// field of this endpoint's request struct, so the door reacts to whatever the
// REST of the body says — the split docs/api-contract.md states and this pins.
// Each row is checked in both flag directions, so "column untouched" cannot be
// an accident of the column already holding the requested value.
//
//	body on a hub-borrowed row                    actual
//	{"server_owned":true}                         400 pre-sweep refusal, column untouched
//	{"alias":"nick","server_owned":true}          200, alias lands, flag dropped
//	{"server_owned":true} on a LOCAL row          200 no-op
//
// This test pins the OUTCOME; TestBorrowedDoorSweepCannotSeeServerOwned pins
// which check produces it.
func TestBorrowedDoorServerOwned(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	becomeHub(t, e)
	origin := newPeer(t, e, "spoke-a")
	m := newFederatedModel(t, e, "peerA", store.PeerBackendURL(origin), "borrowed")
	local := newCatalogModel(t, e, "node-a", "local-row")

	// Row 1 — alone, the field is refused: the body mentions none of the five
	// admin-owned fields, so the pre-sweep rule fires and nothing is written.
	// The phrase is asserted in full because it is what identifies the check.
	for _, want := range []bool{true, false} {
		seedServerOwned(t, e, m.ID, !want)
		body := aloneBody(want)
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), body, tok)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("borrowed PATCH %s = %d, want 400 (%s)", body, resp.StatusCode, errMessage(t, resp))
			continue
		}
		if msg := errMessage(t, resp); msg != preSweepRefusal {
			t.Errorf("borrowed PATCH %s: message %q, want the pre-sweep refusal %q", body, msg, preSweepRefusal)
		}
		if got := serverOwnedCol(t, e, m.ID); got != !want {
			t.Errorf("borrowed PATCH %s wrote server_owned=%v, want the column untouched at %v", body, got, !want)
		}
	}

	// Row 2 — riding along with a field the door does accept: 200, the accepted
	// field lands, the flag is discarded without a word. Not alias-specific:
	// every door field carries it, because none of them makes the sweep look at
	// a key the request struct does not have.
	for _, seed := range []bool{true, false} {
		flag := !seed
		for _, ride := range []struct {
			body  string
			check func(t *testing.T, g *store.Model)
		}{
			{flagBody("alias", `"nick"`, flag), func(t *testing.T, g *store.Model) {
				if g.Alias != "nick" {
					t.Error("alias not applied")
				}
			}},
			{flagBody("enabled", "false", flag), func(t *testing.T, g *store.Model) {
				if g.Enabled {
					t.Error("enabled=false not applied")
				}
			}},
			{flagBody("visibility", `"internal"`, flag), func(t *testing.T, g *store.Model) {
				if g.Visibility != "internal" {
					t.Error("visibility not applied")
				}
			}},
			{flagBody("fed_visibility", `"all"`, flag), func(t *testing.T, g *store.Model) {
				if g.FedVisibility != "all" {
					t.Error("fed_visibility not applied")
				}
			}},
		} {
			seedServerOwned(t, e, m.ID, seed)
			resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), ride.body, tok)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("borrowed PATCH %s = %d, want 200 (%s)", ride.body, resp.StatusCode, errMessage(t, resp))
				continue
			}
			resp.Body.Close()
			got, err := store.ModelByID(e.db, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			ride.check(t, got)
			if serverOwnedCol(t, e, m.ID) != seed {
				t.Errorf("borrowed PATCH %s wrote server_owned, want the flag dropped (seed %v)", ride.body, seed)
			}
		}
	}

	// Row 3 — on a local row the same field is a no-op: the pre-sweep rule is
	// federated-only, and there is no struct field to write.
	for _, seed := range []bool{true, false} {
		flag := !seed
		seedServerOwned(t, e, local.ID, seed)
		resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", local.ID),
			aloneBody(flag), tok)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("local PATCH server_owned=%v = %d, want 200 no-op (%s)",
				flag, resp.StatusCode, errMessage(t, resp))
		} else {
			resp.Body.Close()
		}
		if got := serverOwnedCol(t, e, local.ID); got != seed {
			t.Errorf("local PATCH server_owned=%v wrote the column: %v, want %v", flag, got, seed)
		}
		// Riding along with a real local edit: the edit lands, the flag does not.
		vis := "internal"
		if !seed {
			vis = "public"
		}
		body := flagBody("visibility", `"`+vis+`"`, flag)
		resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", local.ID), body, tok)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("local PATCH %s = %d, want 200 (%s)", body,
				resp.StatusCode, errMessage(t, resp))
			continue
		}
		resp.Body.Close()
		got, err := store.ModelByID(e.db, local.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Visibility != vis {
			t.Errorf("local visibility edit not applied beside the dropped flag: %q, want %q",
				got.Visibility, vis)
		}
		if serverOwnedCol(t, e, local.ID) != seed {
			t.Errorf("local riding PATCH wrote server_owned, want it dropped (seed %v)", seed)
		}
	}
}

// Which check refuses, and why — the thing #149's first doc draft got
// backwards. The door is two rules: (1) a PRE-SWEEP rule, "the body mentioned
// none of the five admin-owned fields", and (2) a reflection sweep over the
// PATCH request struct, whose stated contract is "a field added to this
// endpoint is refused on a borrowed row the day it exists". `server_owned`
// falls OUTSIDE rule 2: it is not a field of that struct and `decode` does not
// reject unknown fields, so the sweep never sees it. The refusal in row 1 is
// rule 1, and the 200 in row 2 is only possible while the sweep stays blind to
// the key.
//
// Each assertion here dies under a specific refactor, which is the point — the
// sweep can be rewritten and this path must not change silently:
//   - `server_owned` added to the PATCH struct, or the refusal moved into the
//     sweep: the riding PATCH stops being 200 and the alone-case message
//     becomes the sweep's phrase;
//   - `decode` made to reject unknown fields (`DisallowUnknownFields`): every
//     case here turns into the "invalid JSON" 400;
//   - the pre-sweep rule deleted: the alone-case becomes 200 (and `{}` too,
//     already pinned by TestHubBorrowedDoor).
func TestBorrowedDoorSweepCannotSeeServerOwned(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	becomeHub(t, e)
	origin := newPeer(t, e, "spoke-a")
	m := newFederatedModel(t, e, "peerA", store.PeerBackendURL(origin), "borrowed")

	// Control: the sweep is armed, and its phrase is a DIFFERENT refusal.
	// Without this the two phrases could be synonyms and the alone-case would
	// say nothing about which check fired.
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"alias":"nick","name":"renamed"}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("provider-owned field riding with the alias = %d, want 400 (%s)",
			resp.StatusCode, errMessage(t, resp))
	}
	if msg := errMessage(t, resp); msg != sweepRefusal {
		t.Fatalf("message %q, want the sweep's refusal %q — the two phrases must stay distinguishable",
			msg, sweepRefusal)
	}

	// The alone-case refusal is rule 1, not rule 2: same body, the other phrase.
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"server_owned":true}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("PATCH {\"server_owned\":true} = %d, want 400 (%s)", resp.StatusCode, errMessage(t, resp))
	} else if msg := errMessage(t, resp); msg != preSweepRefusal {
		t.Errorf("message %q: the refusal must be the pre-sweep rule %q — if this is now %q, "+
			"the refusal moved into the sweep (or server_owned joined the PATCH struct) and this "+
			"pin needs re-thinking, not just re-wording", msg, preSweepRefusal, sweepRefusal)
	}

	// The sweep cannot see the key: a permitted field carries it and the write
	// succeeds. A struct field would have been swept and refused here.
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"alias":"nick2","server_owned":true}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("riding PATCH = %d, want 200 (%s) — the sweep saw server_owned",
			resp.StatusCode, errMessage(t, resp))
	} else {
		resp.Body.Close()
	}

	// Stronger form of the same guarantee: the decoder does not even look at the
	// key's TYPE, so it cannot be a `*bool` field of the request struct. Add the
	// field and this body stops decoding ("invalid JSON" 400).
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"alias":"nick3","server_owned":"yes"}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("type-mismatched server_owned = %d, want 200 (%s) — the endpoint now knows that field",
			resp.StatusCode, errMessage(t, resp))
	} else {
		resp.Body.Close()
	}

	// The rule is generic — "the key is not in the request struct" — not a
	// server_owned special case: an arbitrary unknown key behaves identically,
	// and so would any future wire field the endpoint never declared.
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"nobody_declared_this":true}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown key alone = %d, want 400 (%s)", resp.StatusCode, errMessage(t, resp))
	} else if msg := errMessage(t, resp); msg != preSweepRefusal {
		t.Errorf("unknown key alone: message %q, want the pre-sweep refusal %q", msg, preSweepRefusal)
	} else {
		resp.Body.Close()
	}
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"alias":"nick4","nobody_declared_this":true}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("unknown key riding = %d, want 200 (%s)", resp.StatusCode, errMessage(t, resp))
	} else {
		resp.Body.Close()
	}
}

// The pre-sweep rule is federated-only, not hub-only: on a spoke, where the
// #116 door is closed and the sweep allows the alias alone, the same two bodies
// behave the same way. That is what "the refusal is not the hub door's" means,
// and it is why a local row (no freeze at all) answers 200 instead.
func TestServerOwnedPreSweepIsFederatedOnly(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	if err := store.SetSetting(e.db, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	m := newFederatedModel(t, e, "peerS", store.PeerBackendURL(12), "spoke-view")

	seedServerOwned(t, e, m.ID, true)
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"server_owned":false}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("spoke PATCH {\"server_owned\":false} = %d, want 400 (%s)",
			resp.StatusCode, errMessage(t, resp))
	} else if msg := errMessage(t, resp); msg != preSweepRefusal {
		t.Errorf("message %q, want the pre-sweep refusal %q", msg, preSweepRefusal)
	}
	if !serverOwnedCol(t, e, m.ID) {
		t.Error("spoke refused PATCH wrote server_owned")
	}

	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"alias":"nick","server_owned":false}`, tok)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("spoke riding PATCH = %d, want 200 (%s)", resp.StatusCode, errMessage(t, resp))
	} else {
		resp.Body.Close()
	}
	got, err := store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Alias != "nick" {
		t.Error("alias not applied on the spoke row")
	}
	if !serverOwnedCol(t, e, m.ID) {
		t.Error("spoke riding PATCH wrote server_owned, want the flag dropped")
	}

	// Second direction: every arm above seeds `true` and sends `false`, so a
	// handler that always wrote `false` would pass all of them. Seed `false` and
	// send `true` — the refusal must leave it `false`.
	seedServerOwned(t, e, m.ID, false)
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"server_owned":true}`, tok)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("spoke PATCH {\"server_owned\":true} = %d, want 400 (%s)",
			resp.StatusCode, errMessage(t, resp))
	} else if msg := errMessage(t, resp); msg != preSweepRefusal {
		t.Errorf("message %q, want the pre-sweep refusal %q", msg, preSweepRefusal)
	}
	if serverOwnedCol(t, e, m.ID) {
		t.Error("spoke refused PATCH wrote server_owned (seeded false, sent true)")
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
