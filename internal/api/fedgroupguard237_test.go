// Federated-group edit refusal at the API door (ticket #237): the groups
// arm of the #9/#52 federated-model freeze. A materialized (federated=1)
// group is governed by the frames that carry it, and — unlike a borrowed
// MODEL row, where #52 carves the alias out — a group has NO locally
// owned field, so the freeze has an empty allow-set and the whole PATCH
// is refused with 400 before a single column is written: empty body
// included, with nothing writable there is nothing a PATCH could legally
// say. The store carries the same invariant structurally
// (store.UpdateGroup → ErrFederatedGroupEdit → the same 400 via
// writeGroupErr); these pins drive the real handler over real HTTP.
//
// Scope fence pinned here as deliberately as the refusal: READS of a
// frozen group stay open, LOCAL groups keep every edit, and DELETE of a
// frozen group stays open — #237 sanctions the UPDATE surface only; the
// delete asymmetry against AdminDeleteModel (which DOES refuse frozen
// rows) is reported for follow-up, not silently extended here.
// Deterministic: one SQLite-backed testEnv per test, no sleeps, no
// goroutines, no network beyond the in-process handler.
package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// constFedGroupPhrase237 is the fixed refusal phrase, identical at the
// door and in the store sentinel (writeGroupErr maps it to the same 400).
const constFedGroupPhrase237 = "cannot edit a federated group - managed by the peer"

// seedFedGroupDoor237 seeds one materialized group through the real
// frame-path writer (a synthetic peer backend + two models, then
// UpsertFederatedGroup) and returns its id plus the member ids.
func seedFedGroupDoor237(t *testing.T, e *testEnv, peerID int64, name string) (groupID int64, memberIDs []int64) {
	t.Helper()
	be, err := store.CreateBackend(e.db, "peer-door", store.PeerBackendURL(peerID), "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(e.db, be.ID, "up-door-a", "door-a")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(e.db, be.ID, "up-door-b", "door-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFederatedGroup(e.db, name, []int64{m1.ID, m2.ID}, []float64{1, 1}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT id FROM model_groups WHERE name=?`, name).Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	return groupID, []int64{m1.ID, m2.ID}
}

// groupState237 reads the row the way the guard must leave it: through the
// store, not through the door under test.
func groupState237(t *testing.T, e *testEnv, id int64) (name string, enabled, expose, fed bool, memberCount int, price any) {
	t.Helper()
	g, members, err := store.GetGroup(e.db, id)
	if err != nil {
		t.Fatal(err)
	}
	if g.PriceModelID != nil {
		price = *g.PriceModelID
	}
	return g.Name, g.Enabled, g.ExposeMembers, g.Federated, len(members), price
}

// Every PATCH body a client can send at a frozen group is refused whole
// with the fixed 400 phrase, and the row is untouched afterwards. RED on
// the pristine base: the door has no guard, so every body answers 200
// (or a validation error other than the freeze) and the mutation lands.
func TestFederatedGroupPATCHRefusedWhole(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	fedID, members := seedFedGroupDoor237(t, e, 237, "fedpool-door")

	bodies := []struct {
		body    string
		wantMsg string // the fixed freeze phrase, except where noted
	}{
		{`{"name":"renamed"}`, constFedGroupPhrase237},
		{`{"enabled":false}`, constFedGroupPhrase237},
		{`{"enabled":true}`, constFedGroupPhrase237},
		{`{"expose_members":true}`, constFedGroupPhrase237},
		{`{"members":[{"model_id":` + itoa64(members[0]) + `,"weight":1,"position":0}]}`, constFedGroupPhrase237},
		{`{"members":[]}`, constFedGroupPhrase237}, // an empty replacement list is a wholesale clear — a write
		{`{"price_model_id":` + itoa64(members[0]) + `}`, constFedGroupPhrase237},
		{`{"price_model_id":null}`, constFedGroupPhrase237},
		{`{}`, constFedGroupPhrase237}, // even an empty body: nothing writable, nothing to say
		// The freeze outranks combos and member validation: the client
		// hears "no" for the peer-owned class, not a per-field verdict.
		{`{"enabled":false,"name":"x"}`, constFedGroupPhrase237},
		{`{"members":[{"model_id":999999}]}`, constFedGroupPhrase237},
		// The decode-time blank-name check rides AHEAD of the freeze,
		// exactly as on the model door (AdminUpdateModel trims before its
		// sweep): the client hears "no" either way, and an empty name was
		// never a write proposal. Pinned as-is so the precedence is honest.
		{`{"name":""}`, "name cannot be empty"},
	}
	for _, c := range bodies {
		resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", fedID), c.body, tok)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %s on a federated group = %d, want 400 (%s)",
				c.body, resp.StatusCode, errMessage(t, resp))
			continue
		}
		if msg := errMessage(t, resp); msg != c.wantMsg {
			t.Errorf("PATCH %s: message = %q, want %q", c.body, msg, c.wantMsg)
		}
	}

	name, enabled, expose, fed, memberCount, price := groupState237(t, e, fedID)
	if name != "fedpool-door" || !enabled || expose || !fed || memberCount != 2 || price != nil {
		t.Errorf("federated row changed despite the guard: name=%q enabled=%v expose=%v fed=%v members=%d price=%v",
			name, enabled, expose, fed, memberCount, price)
	}
}

// The door's boundaries that are NOT the freeze: an unknown group id keeps
// its 404 (the guard must not turn it into a 400), and the freeze never
// shadows a validation class on a LOCAL group. The 404 leg is green on
// the pristine base by design; the rest pin the fence around the guard.
func TestFederatedGroupGuardBoundaries(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	// Unknown id keeps its 404.
	if resp := e.do(t, "PATCH", "/api/admin/groups/999999", `{"name":"x"}`, tok); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown id PATCH = %d, want 404", resp.StatusCode)
		resp.Body.Close()
	}

	// A LOCAL group keeps every edit class, including the ones the frozen
	// row refuses — and its validation errors stay validation errors.
	lb, err := store.CreateBackend(e.db, "local-door", "http://127.0.0.1:239", "")
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(e.db, lb.ID, "up-local-door", "local-door")
	if err != nil {
		t.Fatal(err)
	}
	lg, err := store.CreateGroup(e.db, "localpool-door")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"name":"localpool-door-2","enabled":true,"expose_members":true,"members":[{"model_id":` +
		itoa64(lm.ID) + `,"weight":1,"position":0}]}`
	if resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", lg.ID), body, tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("local group PATCH = %d, want 200 (%s)", resp.StatusCode, errMessage(t, resp))
	}
	name, enabled, expose, fed, memberCount, _ := groupState237(t, e, lg.ID)
	if name != "localpool-door-2" || !enabled || !expose || fed || memberCount != 1 {
		t.Errorf("local group after PATCH = name=%q enabled=%v expose=%v fed=%v members=%d, want the edit applied",
			name, enabled, expose, fed, memberCount)
	}
	// A validation error on a LOCAL group is still that error, not a freeze.
	if resp := e.do(t, "PATCH", pathf("/api/admin/groups/%d", lg.ID), `{"name":""}`, tok); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("local blank-name PATCH = %d, want 400", resp.StatusCode)
		resp.Body.Close()
	} else if msg := errMessage(t, resp); strings.Contains(msg, constFedGroupPhrase237) {
		t.Errorf("local blank-name PATCH carried the freeze phrase %q", msg)
	}
}

// Reads of a frozen group stay open, and DELETE stays open too — the
// deliberate scope boundary of #237 (the UPDATE surface only; the delete
// asymmetry against AdminDeleteModel is reported for follow-up). These
// legs are green on the pristine base by design and stay green after the
// fix: they pin that the guard did NOT grow past its sanctioned class.
func TestFederatedGroupDoorSparesReadsDeletesAndScopeBoundary(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	fedID, _ := seedFedGroupDoor237(t, e, 238, "fedpool-read")

	// GET of a frozen group: 200, the row readable, the federated flag on.
	resp := e.do(t, "GET", pathf("/api/admin/groups/%d", fedID), "", tok)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("GET a federated group = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	var view struct {
		Name      string `json:"name"`
		Federated bool   `json:"federated"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode group view: %v", err)
	}
	if view.Name != "fedpool-read" || !view.Federated {
		t.Errorf("group view = %+v, want the seeded federated group flagged", view)
	}

	// DELETE of a frozen group stays open (scope boundary, disclosed):
	// 204 now, and the row is gone — the next frame push re-creates it,
	// which is exactly the residual #237 leaves for a follow-up ticket.
	resp = e.do(t, "DELETE", pathf("/api/admin/groups/%d", fedID), "", tok)
	if resp.StatusCode != http.StatusNoContent {
		resp.Body.Close()
		t.Fatalf("DELETE a federated group = %d, want 204 (the #237 boundary: update surface only)", resp.StatusCode)
	}
	resp.Body.Close()
	if _, _, err := store.GetGroup(e.db, fedID); err != store.ErrNotFound {
		t.Errorf("federated group after DELETE: err = %v, want ErrNotFound", err)
	}
}
