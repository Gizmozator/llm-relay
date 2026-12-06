// The fairness panel's Total column (#146) at the API seam: both stats
// endpoints carry "spend", it is scoped like the rest of the payload, and its
// figure IS the Usage page's own number for that account — the point of the
// column is that nobody has to compare two pages to find the money.
package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestFedStatsSpendColumn(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	alice := userToken(t, e, "alice")
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}

	var adminID, aliceID int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username='alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	// A backend owned by the admin, a model on it, and alice spending on it
	// with her own key — the reported shape.
	be, err := store.CreateBackendWithOwner(e.db, "gpu", "http://gpu:8080", "", &adminID)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, be.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: m.ID,
		Prompt: 611, CostTotal: 611_000})
	// Self-use on a backend alice owns: billed to her, never in her consumed.
	ownBE, err := store.CreateBackendWithOwner(e.db, "alice-gpu", "http://alice:8080", "", &aliceID)
	if err != nil {
		t.Fatal(err)
	}
	mOwn, err := store.CreateModel(e.db, ownBE.ID, "up-own", "alice-model")
	if err != nil {
		t.Fatal(err)
	}
	insertFedRow(t, e, &store.UsageEvent{UserID: aliceID, ModelID: mOwn.ID, CostTotal: 60})
	// A second account with usage: the admin's own spend. Without it the
	// personal endpoint would pass even if it ignored the caller scope, so
	// this row is what proves the column is scoped.
	insertFedRow(t, e, &store.UsageEvent{UserID: adminID, ModelID: m.ID, CostTotal: 900})

	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	want, _, _, err := store.SummarizeUsage(context.Background(), e.db,
		&store.UsageFilter{UserID: aliceID, Since: since}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if want.CostMicro != 611_060 {
		t.Fatalf("fixture Usage figure = %d, want 611060", want.CostMicro)
	}

	type spendEntry struct {
		UserID int64  `json:"user_id"`
		User   string `json:"user"`
		Counts struct {
			CostMicro int64 `json:"cost_micro"`
		} `json:"counts"`
	}
	var hub struct {
		Spend []spendEntry `json:"spend"`
	}
	if code := getJSON(t, e, "/api/admin/federation/stats", tok, &hub); code != 200 {
		t.Fatalf("admin stats = %d", code)
	}
	if len(hub.Spend) != 2 {
		t.Fatalf("admin spend = %+v, want alice and the admin (both have usage)", hub.Spend)
	}
	for _, s := range hub.Spend {
		if s.UserID == adminID && s.Counts.CostMicro != 900 {
			t.Errorf("admin's own spend = %d, want 900", s.Counts.CostMicro)
		}
		if s.UserID != aliceID {
			continue
		}
		if s.Counts.CostMicro != want.CostMicro {
			t.Errorf("admin view spend for alice = %d, want the Usage figure %d",
				s.Counts.CostMicro, want.CostMicro)
		}
		if s.User != "alice" {
			t.Errorf("spend label = %q, want alice", s.User)
		}
	}

	// The personal endpoint is scoped: alice sees only her own figure.
	var mine struct {
		Spend []spendEntry `json:"spend"`
	}
	if code := getJSON(t, e, "/api/federation/stats", alice, &mine); code != 200 {
		t.Fatalf("personal stats = %d", code)
	}
	if len(mine.Spend) != 1 || mine.Spend[0].UserID != aliceID ||
		mine.Spend[0].Counts.CostMicro != want.CostMicro {
		t.Errorf("personal spend = %+v, want alice's %d", mine.Spend, want.CostMicro)
	}
}
