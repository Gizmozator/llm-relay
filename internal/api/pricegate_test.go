// Price-acceptance gate API (#59, reworked by #124): the admin accept
// endpoint. The gate itself is store-side (the store tests hold the trigger
// matrix); these cover the HTTP contract: accept applies + restores serving
// + can announce via a #51 notice (default and custom text, and the birth
// arm's "now serving" text), the reject door is GONE (404, nothing moves),
// and every no-proposal case answers 409 (404 for a missing row) without
// touching anything.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// seedGatedModel materializes a row at 100/200/300/400 and then re-pushes
// price_in=100000 through the real upsert, so the row sits gated exactly as
// a live catalog frame would leave it.
func seedGatedModel(t *testing.T, e *testEnv, name string) *store.Model {
	t.Helper()
	be, err := store.CreateBackend(e.db, "peer-gate-"+name, store.PeerBackendURL(7), "")
	if err != nil {
		t.Fatal(err)
	}
	base := store.FedModelInput{Name: name, UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400}
	if err := store.UpsertFedModel(e.db, be.ID, base); err != nil {
		t.Fatal(err)
	}
	gouge := base
	gouge.PriceIn = 100000
	if err := store.UpsertFedModel(e.db, be.ID, gouge); err != nil {
		t.Fatal(err)
	}
	m, err := store.ModelByID(e.db, mustRowID(t, e, name))
	if err != nil {
		t.Fatal(err)
	}
	if !m.PricePending {
		t.Fatal("fixture not gated")
	}
	return m
}

func mustRowID(t *testing.T, e *testEnv, name string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRow(`SELECT id FROM models WHERE name=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type gateModelResp struct {
	Model struct {
		ID           int64  `json:"id"`
		PriceIn      int64  `json:"price_in"`
		PricePending bool   `json:"price_pending"`
		PendingIn    *int64 `json:"pending_price_in"`
	} `json:"model"`
	Notice *struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
		Body  string `json:"body"`
	} `json:"notice"`
	NoticeError string `json:"notice_error"`
}

func doGate(t *testing.T, e *testEnv, tok string, id int64, verb, body string) (int, gateModelResp) {
	t.Helper()
	resp := e.do(t, "POST", fmt.Sprintf("/api/admin/models/%d/price/%s", id, verb), body, tok)
	defer resp.Body.Close()
	var out gateModelResp
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func adminNoticeTitles(t *testing.T, e *testEnv, tok string) []string {
	t.Helper()
	resp := e.do(t, "GET", "/api/admin/notices", "", tok)
	defer resp.Body.Close()
	var out struct {
		Notices []struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		} `json:"notices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, n := range out.Notices {
		titles = append(titles, n.Title+"|"+n.Body)
	}
	return titles
}

func auditHas(t *testing.T, e *testEnv, action, target string) bool {
	t.Helper()
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action=? AND target=?`,
		action, target).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestPriceGateAcceptWithNotice(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := seedGatedModel(t, e, "hub/alice/model")

	status, out := doGate(t, e, tok, m.ID, "accept", `{"notify":true}`)
	if status != 200 {
		t.Fatalf("accept status = %d", status)
	}
	if out.Model.PricePending || out.Model.PriceIn != 100000 || out.Model.PendingIn != nil {
		t.Fatalf("accept did not apply: %+v", out.Model)
	}
	if out.Notice == nil {
		t.Fatal("no notice created")
	}
	if out.Notice.Title != "Price change: hub/alice/model" {
		t.Fatalf("notice title = %q", out.Notice.Title)
	}
	for _, want := range []string{"0.0001", "0.1", "input"} {
		if !strings.Contains(out.Notice.Body, want) {
			t.Fatalf("notice body %q missing %q", out.Notice.Body, want)
		}
	}
	if titles := adminNoticeTitles(t, e, tok); len(titles) != 1 {
		t.Fatalf("admin notices = %v", titles)
	}
	if !auditHas(t, e, "model.price_accept", "hub/alice/model") ||
		!auditHas(t, e, "notice.create", out.Notice.Title) {
		t.Fatal("accept/notice audit lines missing")
	}
	// Nothing left to accept.
	if status, _ := doGate(t, e, tok, m.ID, "accept", `{}`); status != 409 {
		t.Fatalf("second accept = %d, want 409", status)
	}
}

func TestPriceGateAcceptCustomAndSilent(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	t.Run("custom text", func(t *testing.T) {
		m := seedGatedModel(t, e, "hub/alice/custom")
		status, out := doGate(t, e, tok, m.ID, "accept",
			`{"notify":true,"title":"New price for custom","body":"provider raised it"}`)
		if status != 200 || out.Notice == nil || out.Notice.Title != "New price for custom" ||
			out.Notice.Body != "provider raised it" {
			t.Fatalf("custom notice: %d %+v", status, out)
		}
	})
	t.Run("silent accept", func(t *testing.T) {
		m := seedGatedModel(t, e, "hub/alice/silent")
		status, out := doGate(t, e, tok, m.ID, "accept", `{}`)
		if status != 200 || out.Notice != nil || out.Model.PricePending {
			t.Fatalf("silent accept: %d %+v", status, out)
		}
	})
}

func TestPriceGateAcceptValidation(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := seedGatedModel(t, e, "hub/alice/model")

	// An over-long title is refused BEFORE the accept lands: the admin must
	// not lose their decision to a text-validation miss.
	resp := e.do(t, "POST", fmt.Sprintf("/api/admin/models/%d/price/accept", m.ID),
		`{"notify":true,"title":"`+strings.Repeat("x", 201)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("long title = %d, want 400", resp.StatusCode)
	}
	if cur, _ := store.ModelByID(e.db, m.ID); !cur.PricePending {
		t.Fatal("rejected request must not have applied the price")
	}
	// Unknown row: 404.
	if status, _ := doGate(t, e, tok, 999999, "accept", `{}`); status != 404 {
		t.Fatalf("unknown id = %d, want 404", status)
	}
	// A never-gated row: 409 (nothing to apply).
	be, err := store.CreateBackend(e.db, "plain", "http://plain:1", "")
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(e.db, be.ID, "up", "localrow")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := doGate(t, e, tok, lm.ID, "accept", `{}`); status != 409 {
		t.Fatalf("ungated row = %d, want 409", status)
	}
}

// The body is optional (contract): a bodyless POST is a plain accept, and
// notice-text validation only runs when notify is actually requested — a
// stray over-long title beside a silent accept must not 400 a decision that
// posts nothing.
func TestPriceGateAcceptBodyOptional(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)

	m := seedGatedModel(t, e, "hub/alice/nobody")
	if status, out := doGate(t, e, tok, m.ID, "accept", ``); status != 200 ||
		out.Model.PricePending || out.Notice != nil {
		t.Fatalf("bodyless accept = %d %+v", status, out)
	}

	m2 := seedGatedModel(t, e, "hub/alice/silentjunk")
	long := `{"title":"` + strings.Repeat("x", 201) + `"}`
	if status, out := doGate(t, e, tok, m2.ID, "accept", long); status != 200 ||
		out.Model.PricePending || out.Notice != nil {
		t.Fatalf("silent accept with junk title = %d %+v", status, out)
	}
}

// TestPriceGateRejectGone (#124 Decision 3): the reject door is deleted,
// not hidden — the route 404s and the row is untouched (still gated with
// its proposal intact; "leave it gated" IS the no).
func TestPriceGateRejectGone(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := seedGatedModel(t, e, "hub/alice/model")

	status, _ := doGate(t, e, tok, m.ID, "reject", ``)
	if status != 404 {
		t.Fatalf("reject = %d, want 404 (endpoint removed)", status)
	}
	cur, err := store.ModelByID(e.db, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.PricePending || cur.PendingPriceIn == nil || *cur.PendingPriceIn != 100000 {
		t.Fatalf("404 must not touch the gate: %+v", cur)
	}
	if auditHas(t, e, "model.price_reject", "hub/alice/model") {
		t.Fatal("reject audit line must not exist")
	}
}

// TestPriceGateBirthAccept (#124): a row born gated (first materialization,
// no re-push) accepts with the BIRTH notice text — "now serving", no
// old→new arrows (old == new: the proposal was already in the active
// columns).
func TestPriceGateBirthAccept(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	be, err := store.CreateBackend(e.db, "peer-birth", store.PeerBackendURL(7), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(e.db, be.ID, store.FedModelInput{
		Name: "hub/alice/new", UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400}); err != nil {
		t.Fatal(err)
	}
	id := mustRowID(t, e, "hub/alice/new")

	status, out := doGate(t, e, tok, id, "accept", `{"notify":true}`)
	if status != 200 {
		t.Fatalf("birth accept = %d", status)
	}
	if out.Model.PricePending || out.Model.PriceIn != 100 || out.Model.PendingIn != nil {
		t.Fatalf("birth accept did not clear: %+v", out.Model)
	}
	if out.Notice == nil {
		t.Fatal("no notice created")
	}
	if out.Notice.Title != "Now serving: hub/alice/new" {
		t.Fatalf("birth notice title = %q", out.Notice.Title)
	}
	if strings.Contains(out.Notice.Body, "->") {
		t.Fatalf("birth notice must not show arrows: %q", out.Notice.Body)
	}
	for _, want := range []string{"now shares it on this relay", "0.0001", "input"} {
		if !strings.Contains(out.Notice.Body, want) {
			t.Fatalf("birth notice body %q missing %q", out.Notice.Body, want)
		}
	}
	if !auditHas(t, e, "model.price_accept", "hub/alice/new") {
		t.Fatal("accept audit line missing")
	}
}

// [pricegate.go:128] {"notify":true,"title":""} — the accept drawer sends
// the raw input state, so clearing the prefilled title used to 400 the whole
// accept (validateNoticeText: "title is required") and the price decision
// never happened. An empty title now means "use the generated default".
func TestAcceptEmptyTitleUsesGeneratedDefault(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	m := seedGatedModel(t, e, "empty-title-model")
	code, out := doGate(t, e, tok, m.ID, "accept", `{"notify":true,"title":"  "}`)
	if code != http.StatusOK {
		t.Fatalf("accept with blank title = %d, want 200", code)
	}
	if out.Notice == nil {
		t.Fatalf("no notice created: %+v", out)
	}
	if !strings.Contains(out.Notice.Title, "empty-title-model") {
		t.Fatalf("notice title = %q, want the generated default", out.Notice.Title)
	}
}

// [pricegate.go:155] The generated notice text interpolates the
// provider-supplied model name, which has no length bound anywhere in the
// materialize path — a scripted accept with an over-long pushed name used to
// broadcast a hub-wide notice violating the bounds every other writer
// enforces. The generated text is now clamped to those bounds.
func TestAcceptClampsGeneratedNoticeText(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	long := strings.Repeat("n", 300)
	m := seedGatedModel(t, e, long)
	code, out := doGate(t, e, tok, m.ID, "accept", `{"notify":true}`)
	if code != http.StatusOK {
		t.Fatalf("accept = %d, want 200", code)
	}
	if out.Notice == nil {
		t.Fatalf("no notice created: %+v", out)
	}
	if len([]rune(out.Notice.Title)) > 200 {
		t.Fatalf("notice title %d runes, want <= 200", len([]rune(out.Notice.Title)))
	}
	if len([]rune(out.Notice.Body)) > 4000 {
		t.Fatalf("notice body %d runes, want <= 4000", len([]rune(out.Notice.Body)))
	}
}
