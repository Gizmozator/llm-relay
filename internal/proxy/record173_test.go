// #173 write side: every usage row carries the fairness owner of the backend
// that ACTUALLY served it, so the ledger's served half survives the models
// rows it was derived from. Two shapes matter and only the second is obvious:
//
//   - a plain request stamps its backend's owner;
//   - a GROUP request stamps the MEMBER that answered, not the pooled name's
//     first member — the pool is a routing device, and the account whose
//     hardware did the work is the one the ledger must credit.
package proxy_test

import (
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// oneRowOwner waits for the recorder to flush its single row and returns the
// serving-owner stamp as written (NULL is a meaningful answer here, so it
// comes back as a NullInt64 rather than being unwrapped).
func oneRowOwner(t *testing.T, d *sql.DB) sql.NullInt64 {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			var v sql.NullInt64
			if err := d.QueryRow(`SELECT served_owner_user_id FROM usage_log`).Scan(&v); err != nil {
				t.Fatal(err)
			}
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 1 usage row, got %d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRecordStampsServingOwner(t *testing.T) {
	h := newHarness(t, okUpstream())
	owner, err := store.CreateUser(h.db, "cap", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBackendOwner(h.db, 1, &owner.ID); err != nil {
		t.Fatal(err)
	}
	resp := h.post(t, "/v1/chat/completions", `{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	v := oneRowOwner(t, h.db)
	if !v.Valid || v.Int64 != owner.ID {
		t.Errorf("served_owner_user_id = %v, want %d — the row must remember who it served, "+
			"because the ledger cannot reconstruct it once the model row is gone (#173)", v, owner.ID)
	}
}

// The member that answers is the member whose owner is credited. The offline
// member is FIRST in position order and owned by someone else, so a stamp
// taken from the pooled name (or from the pre-walk candidate) would name the
// wrong account and hand them credit for capacity they never provided.
func TestRecordStampsGroupMemberOwner(t *testing.T) {
	live := httptest.NewServer(okUpstream())
	defer live.Close()
	g := newGateHarnessWith(t, okUpstream())

	ownerA, err := store.CreateUser(g.h.db, "served-a", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	ownerB, err := store.CreateUser(g.h.db, "served-b", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	beLive, err := store.CreateBackendWithOwner(g.h.db, "live-be", live.URL, "", &ownerA.ID)
	if err != nil {
		t.Fatal(err)
	}
	mLive, err := store.CreateModel(g.h.db, beLive.ID, "up-live", "m-live")
	if err != nil {
		t.Fatal(err)
	}
	beDead, err := store.CreateBackendWithOwner(g.h.db, "dead-be", closedEngineURL(), "", &ownerB.ID)
	if err != nil {
		t.Fatal(err)
	}
	mDead, err := store.CreateModel(g.h.db, beDead.ID, "up-dead", "m-dead")
	if err != nil {
		t.Fatal(err)
	}
	groupOver(t, g, mDead.ID, mLive.ID)

	resp := g.h.post(t, "/v1/chat/completions",
		strings.Replace(gateBodies["/v1/chat/completions"]["text"], "pub-model", "pool", 1), nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	v := oneRowOwner(t, g.h.db)
	if !v.Valid || v.Int64 != ownerA.ID {
		t.Errorf("served_owner_user_id = %v, want %d (the member that answered); "+
			"%d owns the offline member and must not be credited with its capacity", v, ownerA.ID, ownerB.ID)
	}
}
