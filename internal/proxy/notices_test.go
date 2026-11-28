// GET /v1/notices (ticket #51): sk-key auth on the relay port, the same
// active set the dashboard shows (local + hub cache, expired never served).
package proxy_test

import (
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestNoticesV1(t *testing.T) {
	h := newHarness(t, agentUpstream())

	// No key / bad key → 401 with the OpenAI-style envelope (same rule as
	// /v1/models — this is a key-authed surface, not a public one).
	if resp := agentGet(t, h.server.URL+"/v1/notices", ""); resp.StatusCode != 401 {
		t.Fatalf("no-key status = %d, want 401", resp.StatusCode)
	}
	if resp := agentGet(t, h.server.URL+"/v1/notices", "sk-wrong"); resp.StatusCode != 401 {
		t.Fatalf("bad-key status = %d, want 401", resp.StatusCode)
	}

	if _, _, err := store.CreateNotice(h.db, "live", "b", store.NoticeWarn, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateNotice(h.db, "dead", "b", store.NoticeInfo,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceHubNotices(h.db, 1, []store.HubNoticeItem{{
		ID: 9, Title: "from hub", Severity: store.NoticeError,
		CreatedAt: "2026-01-01T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}

	resp := agentGet(t, h.server.URL+"/v1/notices", h.key)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		Notices []struct {
			Title  string `json:"title"`
			Source string `json:"source"`
			Key    string `json:"key"`
		} `json:"notices"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if len(out.Notices) != 2 {
		t.Fatalf("notices = %+v, want the two active rows (expired never served)", out.Notices)
	}
	// Newest first: "live" (created now) before the hub row (2026-01-01).
	if out.Notices[0].Title != "live" || out.Notices[0].Source != "local" ||
		out.Notices[0].Key == "" {
		t.Fatalf("row 0 wrong: %+v", out.Notices[0])
	}
	if out.Notices[1].Title != "from hub" || out.Notices[1].Source != "hub" ||
		out.Notices[1].Key != "hub:1:9" {
		t.Fatalf("row 1 wrong: %+v", out.Notices[1])
	}
}
