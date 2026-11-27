// Owner price edits bill the next request (ticket #36): the proxy re-reads
// the model row per request (no cache), and the user PATCH writes through
// store.UpdateModelPatchOwned — the exact call the PATCH /api/models/{id}
// handler makes — so a price an owner sets is what the NEXT consumer request
// pays and the owner earns, exactly like an admin-set price.
package proxy_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// usageRowsAt waits until at least n usage rows are flushed and returns them
// newest first.
func usageRowsAt(t *testing.T, h *harness, n int) []store.UsageRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, rows, err := store.UsageDetail(context.Background(), h.db, &store.UsageFilter{AllUsers: true}, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) >= n {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d usage rows, got %d", n, len(rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOwnerPriceEditBillsNextRequest(t *testing.T) {
	// 1M prompt + 1M completion tokens, no cache: cost = price_in + price_out.
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],
			"usage":{"prompt_tokens":1000000,"completion_tokens":1000000}}`))
	})
	h := newHarness(t, up)

	var bobID int64
	users, err := store.ListUsers(h.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.Username == "bob" {
			bobID = u.ID
		}
	}
	if bobID == 0 {
		t.Fatal("harness user bob missing")
	}
	// The harness backend becomes bob's own hardware — the fairness owner the
	// #36 guard keys on.
	if _, err := store.SetBackendOwner(h.db, 1, &bobID); err != nil {
		t.Fatal(err)
	}
	models, err := store.ListModels(h.db)
	if err != nil || len(models) != 1 {
		t.Fatalf("harness models = %+v, err %v", models, err)
	}
	modelID := models[0].ID

	body := `{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`

	// Baseline: harness prices in 100/M, out 200/M → 300 µ€ for 1M+1M.
	resp := h.post(t, "/v1/chat/completions", body, nil)
	resp.Body.Close()
	if rows := usageRowsAt(t, h, 1); rows[0].CostMicro != 300 {
		t.Fatalf("baseline cost = %d µ€, want 300", rows[0].CostMicro)
	}

	// The owner edits the price through the user surface's store path.
	if _, err := store.UpdateModelPatchOwned(h.db, modelID, bobID, store.ModelPatch{
		Prices: [4]*int64{ptr(200), ptr(400), nil, nil},
	}); err != nil {
		t.Fatal(err)
	}

	// The very next request bills the new price — no restart, no cache flush.
	resp = h.post(t, "/v1/chat/completions", body, nil)
	resp.Body.Close()
	if rows := usageRowsAt(t, h, 2); rows[0].CostMicro != 600 {
		t.Fatalf("post-edit cost = %d µ€, want 600 (200+400)", rows[0].CostMicro)
	}
}
