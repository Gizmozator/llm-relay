// Output-token limits (#37) across the federation boundary: the spoke
// publish fold (min, 0 = unset never wins) and the materialize round-trip
// (frame values land verbatim on the borrowed row, updates move in place).
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

// Two shareable members with different stated caps/defaults fold to the
// conservative claim: min over stated values, an unset 0 never wins.
func TestSpokePublishFoldOutLimits(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(bid int64, name string) *store.Model {
		m, err := store.CreateModel(d, bid, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	p1 := mk(b1.ID, "pool-a")
	p2 := mk(b2.ID, "pool-b")
	fedAll(t, d, p1.ID)
	fedAll(t, d, p2.ID)
	setPrices(t, d, p1.ID, 100, 200, 10, 20)
	setPrices(t, d, p2.ID, 100, 200, 10, 20)
	// p1 states a big cap and a default; p2 a smaller cap and NO default:
	// merged = min cap (2048), the only stated default (1024).
	if err := store.UpdateModelMeta(d, p1.ID, nil, nil, nil, nil, nil,
		ptr(int64(8192)), ptr(int64(1024))); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateModelMeta(d, p2.ID, nil, nil, nil, nil, nil,
		ptr(int64(2048)), nil); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "pool", p1.ID, p2.ID)

	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	var pool store.CatalogShareableModel
	for _, m := range models {
		if m.Name == "pool" {
			pool = m
		}
	}
	if pool.MaxTokensCap != 2048 {
		t.Errorf("merged cap = %d, want 2048 (min over stated)", pool.MaxTokensCap)
	}
	if pool.MaxTokensDefault != 1024 {
		t.Errorf("merged default = %d, want 1024 (0 never wins over a stated value)",
			pool.MaxTokensDefault)
	}

	// Both unset → merged unset (0), not garbage.
	q1 := mk(b1.ID, "free-a")
	q2 := mk(b2.ID, "free-b")
	fedAll(t, d, q1.ID)
	fedAll(t, d, q2.ID)
	setPrices(t, d, q1.ID, 0, 0, 0, 0)
	setPrices(t, d, q2.ID, 0, 0, 0, 0)
	newGroup(t, d, "bare", q1.ID, q2.ID)

	// Cross-member contradiction: A states a small cap, B a larger default
	// (no cap). The independent folds would pair cap 4096 with default
	// 16384 — a claim NO member honors — so the post-fold pass must drop
	// the default and keep the cap.
	x1 := mk(b1.ID, "cross-a")
	x2 := mk(b2.ID, "cross-b")
	fedAll(t, d, x1.ID)
	fedAll(t, d, x2.ID)
	setPrices(t, d, x1.ID, 0, 0, 0, 0)
	setPrices(t, d, x2.ID, 0, 0, 0, 0)
	if err := store.UpdateModelMeta(d, x1.ID, nil, nil, nil, nil, nil,
		ptr(int64(4096)), nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateModelMeta(d, x2.ID, nil, nil, nil, nil, nil,
		nil, ptr(int64(16384))); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "cross", x1.ID, x2.ID)

	models, _, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		if m.Name == "bare" && (m.MaxTokensCap != 0 || m.MaxTokensDefault != 0) {
			t.Errorf("bare group merged meta = %d/%d, want 0/0", m.MaxTokensCap, m.MaxTokensDefault)
		}
	}
	for _, m := range models {
		if m.Name == "cross" {
			if m.MaxTokensCap != 4096 {
				t.Errorf("cross merged cap = %d, want 4096 (the stated ceiling stands)", m.MaxTokensCap)
			}
			if m.MaxTokensDefault != 0 {
				t.Errorf("cross merged default = %d, want 0 (an over-cap default is a claim no member honors)",
					m.MaxTokensDefault)
			}
		}
	}
}

// Round-trip: a published entry's meta reaches the materialized row, and a
// re-push moves the values in place (row id stable, like the other meta).
func TestFedMaterializeOutLimitsRoundTrip(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "alpha-up", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, m.ID)
	if err := store.UpdateModelMeta(d, m.ID, ptr(int64(32768)), nil, nil, nil, nil,
		ptr(int64(8192)), ptr(int64(1024))); err != nil {
		t.Fatal(err)
	}
	shared, _, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	var entry store.CatalogShareableModel
	for _, c := range shared {
		if c.Name == "alpha" {
			entry = c
		}
	}
	if entry.MaxTokensCap != 8192 || entry.MaxTokensDefault != 1024 || entry.ContextLength != 32768 {
		t.Fatalf("published entry = %+v, want the row's meta", entry)
	}

	// Receiving side: materialize the entry onto a synthetic backend.
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{
		Name: "hub/alpha", UpstreamModel: "alpha",
		ContextLength: entry.ContextLength,
		MaxTokensCap:  entry.MaxTokensCap, MaxTokensDefault: entry.MaxTokensDefault,
	}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	acceptBirthGate(t, d, "hub/alpha") // #124: born gated
	row, _, err := store.ModelByName(d, "hub/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if row.MaxTokensCap != 8192 || row.MaxTokensDefault != 1024 {
		t.Errorf("materialized meta = %d/%d, want 8192/1024", row.MaxTokensCap, row.MaxTokensDefault)
	}

	// Re-push with a changed cap: same row id, values move with the frame.
	in.MaxTokensCap = 4096
	in.MaxTokensDefault = 0
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	up, err := store.ModelByID(d, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if up.MaxTokensCap != 4096 || up.MaxTokensDefault != 0 {
		t.Errorf("after re-push = %d/%d, want 4096/0 (frame is the provider's word)",
			up.MaxTokensCap, up.MaxTokensDefault)
	}
}

// A peer frame must never land a negative in the output-limit columns
// (no CHECK on the columns; every other ingest clamps): both Upsert arms
// sanitize negative → 0 = unset, same discipline as sanitizeFedFastpass.
func TestUpsertFedModelOutLimitsSanitize(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) (capV, defV int64) {
		t.Helper()
		if err := d.QueryRow(`SELECT max_tokens_cap, max_tokens_default FROM models WHERE name=?`,
			name).Scan(&capV, &defV); err != nil {
			t.Fatal(err)
		}
		return
	}
	// INSERT arm: negatives read as unset.
	if err := store.UpsertFedModel(d, syn.ID, store.FedModelInput{
		Name: "hub/neg", UpstreamModel: "neg", MaxTokensCap: -5, MaxTokensDefault: -1,
	}); err != nil {
		t.Fatal(err)
	}
	if c, d2 := read("hub/neg"); c != 0 || d2 != 0 {
		t.Fatalf("insert arm negatives not clamped: cap %d default %d, want 0/0", c, d2)
	}
	// UPDATE arm: a later frame with negatives clears back to unset.
	if err := store.UpsertFedModel(d, syn.ID, store.FedModelInput{
		Name: "hub/neg", UpstreamModel: "neg", MaxTokensCap: 8192, MaxTokensDefault: 1024,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, syn.ID, store.FedModelInput{
		Name: "hub/neg", UpstreamModel: "neg", MaxTokensCap: -3, MaxTokensDefault: -2,
	}); err != nil {
		t.Fatal(err)
	}
	if c, d2 := read("hub/neg"); c != 0 || d2 != 0 {
		t.Fatalf("update arm negatives not clamped: cap %d default %d, want 0/0", c, d2)
	}
	// A sane frame still rides through untouched.
	if err := store.UpsertFedModel(d, syn.ID, store.FedModelInput{
		Name: "hub/ok", UpstreamModel: "ok", MaxTokensCap: 8192, MaxTokensDefault: 1024,
	}); err != nil {
		t.Fatal(err)
	}
	if c, d2 := read("hub/ok"); c != 8192 || d2 != 1024 {
		t.Fatalf("sane frame mangled: cap %d default %d", c, d2)
	}
}
