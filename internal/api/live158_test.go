// #158 — the dashboard's /api/live util rows carry the group a member row
// belongs to, so the dashboard folds a member under its pool instead of
// drawing two peer series for one traffic. The admin route is where the fold
// was missing (the server-side member→pool fold is !isAdmin), so it is pinned
// here first; the personal route annotates a public member of an emitted pool.
package api_test

import (
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestLiveUtilGroupAnnotation(t *testing.T) {
	e := newLiveEnv(t, nil)
	yes := true
	g, err := store.CreateGroup(e.db, "live-pool")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := store.CreateModel(e.db, 1, "up-live", "live-mem")
	if err != nil {
		t.Fatal(err)
	}
	// Enabled + exposed: the member is public, so it keeps a row of its own.
	if _, err := store.UpdateGroup(e.db, g.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: mem.ID, Position: 0},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	// Completed work under the MEMBER's name → a "live-mem" util series on both
	// routes (BusyByModel keys the folded requested name).
	admID := userID(t, e.db, "admin")
	if err := store.InsertUsage(e.db, &store.UsageEvent{
		TS: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339), UserID: admID,
		Endpoint: "chat", ModelRequ: "live-mem", ModelID: mem.ID,
		LatencyMS: 90_000, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}

	groupOf := func(r liveResp) map[string]string {
		out := map[string]string{}
		for _, u := range r.Util {
			out[u.Model] = u.Group
		}
		return out
	}

	// Admin route: the member row is annotated with its group.
	tok := liveLogin(t, e, "admin", "adminpass1")
	resp := liveGet(t, e, "/api/admin/live", tok)
	var r liveResp
	json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	if got := groupOf(r)["live-mem"]; got != "live-pool" {
		t.Errorf("admin live-mem group = %q, want live-pool", got)
	}

	// Personal route: the public member of the emitted pool is annotated too,
	// and the pool row itself carries no group (it IS the group).
	tokF := liveLogin(t, e, "friend", "userpass1")
	respF := liveGet(t, e, "/api/live", tokF)
	var rf liveResp
	json.NewDecoder(respF.Body).Decode(&rf)
	respF.Body.Close()
	got := groupOf(rf)
	if got["live-mem"] != "live-pool" {
		t.Errorf("personal live-mem group = %q, want live-pool", got["live-mem"])
	}
	if got["live-pool"] != "" {
		t.Errorf("personal live-pool group = %q, want none (it IS the group)", got["live-pool"])
	}
}
