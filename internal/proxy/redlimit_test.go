// Proxy-level tests for the fairness red-limit gate (ticket #26): a user
// over the limit is cut off with 429 + Retry-After before any proxy work;
// under it (or off, or exempt) traffic flows and meters normally.
package proxy_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func harnessUserID(t *testing.T, h *harness, name string) int64 {
	t.Helper()
	var id int64
	if err := h.db.QueryRow(`SELECT id FROM users WHERE username=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// redConsume writes one consumed fed usage row for uid (the ledger side of
// "this user used the federation").
func redConsume(t *testing.T, h *harness, uid int64, costMicro int64) {
	t.Helper()
	if err := store.InsertUsage(h.db, &store.UsageEvent{
		TS:     time.Now().UTC().Format(time.RFC3339),
		UserID: uid, ModelID: 1, Endpoint: "chat",
		FedDirection: "consumed", CostTotal: costMicro,
	}); err != nil {
		t.Fatal(err)
	}
}

func usageRowCount(t *testing.T, h *harness) int {
	t.Helper()
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// waitUsageRows waits for the async recorder to flush n rows in.
func waitUsageRows(t *testing.T, h *harness, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for usageRowCount(t, h) < n {
		if time.Now().After(deadline) {
			t.Fatalf("usage rows = %d, want %d", usageRowCount(t, h), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func fptr(v float64) *float64 { return &v }

func TestRedLimitBlocksConsumption(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	if err := store.PutFedRedLimitConfig(h.db, store.FedRedLimitConfig{
		Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 5_000_000) // net −5 EUR, limit 1 → red

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello"}]}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	ra := resp.Header.Get("Retry-After")
	if want := strconv.Itoa(int((30 * 24 * time.Hour).Seconds())); ra != want {
		t.Errorf("Retry-After = %q, want %q (seconds to the 30d reset)", ra, want)
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	if msg, _ := body["error"].(map[string]any); msg == nil {
		t.Errorf("error envelope missing: %v", body)
	}
	// The shed request never reaches the upstream and never meters: give
	// the async recorder a grace period, then require an empty ledger.
	time.Sleep(300 * time.Millisecond)
	if n := usageRowCount(t, h); n != 1 {
		t.Errorf("usage rows = %d, want only the pre-seeded consumed row", n)
	}
}

// Exempt override (#58): a user whose per-user override is the negative
// sentinel is never cut off — deep red under an active global limit
// included. This proves the sentinel survives the whole proxy path (gate →
// FedRedCheck reads the column), not just the store function. The override
// is written BEFORE the first request so no stale verdict can mask it.
func TestRedLimitExemptOverridePasses(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	if err := store.PutFedRedLimitConfig(h.db, store.FedRedLimitConfig{
		Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserFedRedLimit(h.db, uid, fptr(store.FedRedOff)); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 100_000_000) // net −100 EUR: deep red under limit 1

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello world this is a test prompt"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (exempt override must never block)", resp.StatusCode)
	}
	// And it meters normally — exempt from the cutoff, not from the ledger.
	waitUsageRows(t, h, 2)
}

func TestRedLimitUnderLimitPassesAndMeters(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	if err := store.PutFedRedLimitConfig(h.db, store.FedRedLimitConfig{
		Limit: 10, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 5_000_000) // net −5, limit 10 → in the clear

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello world this is a test prompt"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	// Metering keeps running under the limit: the proxied request lands
	// its own usage row next to the pre-seeded consumed one.
	waitUsageRows(t, h, 2)
}

func TestRedLimitOffByDefault(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	redConsume(t, h, uid, 100_000_000) // deep red, but nothing configured
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello world this is a test prompt"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (limit off by default)", resp.StatusCode)
	}
}

func TestRedLimitAdminExempt(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	role := "admin"
	if _, err := store.UpdateUser(h.db, uid, nil, nil, &role, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.PutFedRedLimitConfig(h.db, store.FedRedLimitConfig{
		Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 5_000_000)
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello world this is a test prompt"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (admins are exempt)", resp.StatusCode)
	}
}

func TestRedLimitPerUserOverrideWithGlobalOff(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	// Global stays off (nothing stored); the override alone limits this one
	// account to zero red — the deliberate "police one account" admin move.
	if err := store.SetUserFedRedLimit(h.db, uid, fptr(0)); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 1) // one micro of red trips a zero limit
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("status = %d, want 429 (override active while global off)", resp.StatusCode)
	}
}

func TestRedLimitRetryAfterCalendarWeek(t *testing.T) {
	h := newHarness(t, chatUpstream(t))
	uid := harnessUserID(t, h, "bob")
	if err := store.PutFedRedLimitConfig(h.db, store.FedRedLimitConfig{
		Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindowWeek}); err != nil {
		t.Fatal(err)
	}
	redConsume(t, h, uid, 1_000_000)
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pub-model","messages":[{"role":"user","content":"hello"}]}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	ra, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil {
		t.Fatalf("Retry-After = %q, want integer seconds", resp.Header.Get("Retry-After"))
	}
	week := int((7 * 24 * time.Hour).Seconds())
	if ra <= 0 || ra > week {
		t.Errorf("Retry-After = %d, want 1..%d (seconds to next Monday)", ra, week)
	}
}
