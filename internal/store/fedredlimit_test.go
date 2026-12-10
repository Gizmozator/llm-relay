// Store-level tests for the fairness red limit (ticket #26): the settings
// block, the reset-window math, and the check that folds a user's net from
// the fairness ledger (override precedence, admin exemption, units).
package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestFedRedWindowBounds(t *testing.T) {
	// A Wednesday mid-day: 2026-11-25 (Wed) 12:00 UTC. ISO week starts
	// Monday 2026-11-23; the month starts 2026-11-01.
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		window       string
		since, until string
		reset        time.Duration
	}{
		{"7d", now.Add(-7 * 24 * time.Hour).Format(time.RFC3339), "", 7 * 24 * time.Hour},
		{"30d", now.Add(-30 * 24 * time.Hour).Format(time.RFC3339), "", 30 * 24 * time.Hour},
		{"week", "2026-11-23T00:00:00Z", "2026-11-30T00:00:00Z", 4*24*time.Hour + 12*time.Hour},
		{"month", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z", 5*24*time.Hour + 12*time.Hour},
		{"all", store.FedRedAllSince, "", time.Hour},
	}
	for _, c := range cases {
		since, until, reset := store.FedRedWindowBounds(c.window, now)
		if since != c.since || until != c.until || reset != c.reset {
			t.Errorf("window %s = [%q,%q) reset %v, want [%q,%q) reset %v",
				c.window, since, until, reset, c.since, c.until, c.reset)
		}
	}
	// Sunday belongs to the ISO week that started the previous Monday.
	sun := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC) // Sunday
	since, until, _ := store.FedRedWindowBounds("week", sun)
	if since != "2026-11-23T00:00:00Z" || until != "2026-11-30T00:00:00Z" {
		t.Errorf("Sunday week window = [%q,%q), want the Mon–Mon span", since, until)
	}
	// Jan 4 anchors ISO week 1 across a year boundary: 2026-01-01 (Thu)
	// is inside week 1, which started 2025-12-29.
	nye := time.Date(2026, 1, 1, 6, 0, 0, 0, time.UTC)
	since, until, _ = store.FedRedWindowBounds("week", nye)
	if since != "2025-12-29T00:00:00Z" || until != "2026-01-05T00:00:00Z" {
		t.Errorf("New-year week window = [%q,%q), want 2025-12-29/2026-01-05", since, until)
	}
}

func TestISOWeekStart(t *testing.T) {
	ok := map[string]string{
		"2026-W01": "2025-12-29T00:00:00Z", // 2026 week 1 starts in 2025
		"2026-W48": "2026-11-23T00:00:00Z",
		"2025-W01": "2024-12-30T00:00:00Z",
		"2026-W53": "2026-12-28T00:00:00Z", // 2026 starts Thursday → has 53 weeks
	}
	for in, want := range ok {
		got, err := store.ISOWeekStart(in)
		if err != nil {
			t.Errorf("ISOWeekStart(%q): %v", in, err)
			continue
		}
		if got.Format(time.RFC3339) != want {
			t.Errorf("ISOWeekStart(%q) = %s, want %s", in, got.Format(time.RFC3339), want)
		}
	}
	for _, bad := range []string{"", "2026-48", "2026-w48", "2026-W00", "2026-W54",
		"2027-W53", "abc", "2026-W01-01"} {
		if _, err := store.ISOWeekStart(bad); err == nil {
			t.Errorf("ISOWeekStart(%q) accepted, want error", bad)
		}
	}
}

func TestFedRedLimitConfigDefaultsAndRoundtrip(t *testing.T) {
	d := migratedDB(t)
	cfg, err := store.GetFedRedLimitConfig(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Limit != store.FedRedOff || cfg.Unit != store.FedRedUnitEUR || cfg.Window != store.FedRedWindow30D {
		t.Fatalf("defaults = %+v, want off/eur/30d", cfg)
	}
	in := store.FedRedLimitConfig{Limit: 25, Unit: store.FedRedUnitTokens, Window: store.FedRedWindowWeek}
	if err := store.PutFedRedLimitConfig(d, in); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetFedRedLimitConfig(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("roundtrip = %+v, want %+v", got, in)
	}
	// PUT is a full replacement: an invalid field rejects the whole block
	// and leaves the stored one untouched.
	bad := []store.FedRedLimitConfig{
		{Limit: -2, Unit: "eur", Window: "30d"},   // below the off sentinel
		{Limit: -0.5, Unit: "eur", Window: "30d"}, // neither off nor ≥ 0
		{Limit: 1, Unit: "usd", Window: "30d"},    // unknown unit
		{Limit: 1, Unit: "eur", Window: "14d"},    // unknown window
		{Limit: 1e13, Unit: "eur", Window: "30d"}, // above the bound
	}
	for _, b := range bad {
		if err := store.PutFedRedLimitConfig(d, b); !errors.Is(err, store.ErrFedConfig) {
			t.Errorf("Put(%+v) = %v, want ErrFedConfig", b, err)
		}
	}
	if got2, _ := store.GetFedRedLimitConfig(context.Background(), d); got2 != in {
		t.Errorf("stored block changed after rejected PUTs: %+v", got2)
	}
}

// The three keys are ONE logical block: a write that dies halfway must
// leave the OLD block fully intact — a new limit paired with the old unit
// would enforce the wrong unit until the next save. Proven with a trigger
// that aborts the second settings UPDATE: with the single tx everything
// rolls back; with three autocommit writes the first key would already be
// committed (the torn block).
func TestPutFedRedLimitConfigAtomic(t *testing.T) {
	d := migratedDB(t)
	old := store.FedRedLimitConfig{Limit: 5, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	if err := store.PutFedRedLimitConfig(d, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE red_probe(n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER red_break BEFORE UPDATE ON settings
		BEGIN
			INSERT INTO red_probe(n) VALUES(1);
			SELECT CASE WHEN (SELECT COUNT(*) FROM red_probe) >= 2
				THEN RAISE(ABORT, 'boom: second settings write') END;
		END`); err != nil {
		t.Fatal(err)
	}
	fresh := store.FedRedLimitConfig{Limit: 25, Unit: store.FedRedUnitTokens, Window: store.FedRedWindowWeek}
	if err := store.PutFedRedLimitConfig(d, fresh); err == nil {
		t.Fatal("put survived the abort trigger")
	}
	got, err := store.GetFedRedLimitConfig(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got != old {
		t.Fatalf("torn block after failed put: got %+v, want old %+v intact", got, old)
	}
}

// #292: the converted settings read honors its ctx end to end — the
// conversion's own runtime teeth, seeded so no arm can pass vacuously.
// Green at birth against the fix (the pre-fix signature cannot even
// compile a ctx argument — the fail-first evidence for the gap lives in
// the sweep's fedredlimit.go arm and the api/proxy pins); its job here is
// the mutation direction: revert the body to a bare db.Query and every
// wedge arm below parks instead of answering.
//
// The three phases mirror the #187 harness's pair, plus the control the
// harness cannot seed (its table runs on an empty DB): the block is stored
// FIRST, so "answered with data" is observable, and the healthy recovery
// proves the earlier cancellations were the pool's doing, not a broken
// read.
func TestGetFedRedLimitConfigHonoursCancellation(t *testing.T) {
	d := migratedDB(t)
	seeded := store.FedRedLimitConfig{Limit: 42, Unit: store.FedRedUnitTokens, Window: store.FedRedWindowWeek}
	if err := store.PutFedRedLimitConfig(d, seeded); err != nil {
		t.Fatal(err)
	}

	// Wedge the pool: one connection, held by an open tx — any read that
	// cannot be cancelled queues for it forever.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	// Phase 1 — cancelled before the read begins: context.Canceled at once,
	// and never the seeded block (a data answer alongside a cancellation
	// would be the read that ran anyway).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	type result struct {
		cfg store.FedRedLimitConfig
		err error
	}
	done := make(chan result, 1)
	go func() {
		cfg, err := store.GetFedRedLimitConfig(ctx, d)
		done <- result{cfg, err}
	}()
	select {
	case res := <-done:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("cancelled read: err = %v, want context.Canceled", res.err)
		}
		if res.cfg == seeded {
			t.Error("cancelled read answered with the SEEDED block — it ran despite the cancellation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetFedRedLimitConfig outlived its cancelled ctx: still queued for a pooled connection")
	}

	// Phase 2 — cancelled while queued (the production shape: a client that
	// hung up mid-flight, not one gone before the handler began): the wait
	// for a free connection must be cancellable, not merely pre-checked.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := make(chan error, 1)
	go func() {
		_, err := store.GetFedRedLimitConfig(ctx2, d)
		done2 <- err
	}()
	time.Sleep(50 * time.Millisecond) // the read is now queued
	cancel2()
	select {
	case err := <-done2:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued read after cancel: err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetFedRedLimitConfig kept waiting for a connection after its ctx was cancelled")
	}

	// Phase 3 — the control: wedge removed, live ctx, the honest answer is
	// the seeded block. A read broken in any of the phases above cannot
	// produce this.
	tx.Rollback()
	got, err := store.GetFedRedLimitConfig(context.Background(), d)
	if err != nil {
		t.Fatalf("healthy read after recovery: %v", err)
	}
	if got != seeded {
		t.Fatalf("healthy read = %+v, want the seeded %+v", got, seeded)
	}
}

func ptrFloat(v float64) *float64 { return &v }

func TestFedRedCheckEUR(t *testing.T) {
	d := migratedDB(t)
	uid := fedUser(t, d, "alice")
	peerID := int64(1)
	// alice consumed 5.00 (5_000_000 micro) and served 1.00 → net −4.00.
	ins := func(dir string, cost int64) {
		insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: dir,
			FedPeerID: &peerID, CostTotal: cost})
	}
	ins("consumed", 5_000_000)
	ins("served", 1_000_000)
	cfg := store.FedRedLimitConfig{Limit: 3, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}

	blocked, retry, err := store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !blocked || retry <= 0 {
		t.Fatalf("net −4 with limit 3: blocked=%v retry=%v, want blocked", blocked, retry)
	}
	// limit == |net| is still allowed: the limit is the MAXIMUM red.
	cfg.Limit = 4
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if blocked {
		t.Fatal("net −4 with limit 4 must be allowed (limit is the max red)")
	}
	// Off disables everything regardless of the ledger.
	cfg.Limit = store.FedRedOff
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if blocked {
		t.Fatal("off limit must never block")
	}
}

func TestFedRedCheckTokensUnit(t *testing.T) {
	d := migratedDB(t)
	uid := fedUser(t, d, "alice")
	// consumed 1000p + 500c, served 200p → net tokens = 200 − 1500 = −1300.
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: "consumed",
		Prompt: 1000, Completion: 500})
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: "served",
		Prompt: 200})
	cfg := store.FedRedLimitConfig{Limit: 1000, Unit: store.FedRedUnitTokens, Window: store.FedRedWindow30D}
	blocked, _, err := store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("net −1300 tokens with limit 1000 must block")
	}
	cfg.Limit = 1300
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if blocked {
		t.Fatal("net −1300 with limit 1300 must be allowed")
	}
	// The EUR limit must NOT react to tokens when the unit is tokens and
	// vice versa: costs are zero here, so the EUR check passes at any limit.
	cfg = store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, time.Now())
	if blocked {
		t.Fatal("zero-cost net must not be red in EUR unit")
	}
}

func TestFedRedCheckOverridePrecedence(t *testing.T) {
	d := migratedDB(t)
	uid := fedUser(t, d, "alice")
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: "consumed",
		CostTotal: 5_000_000})
	now := time.Now()

	// Global off, override 0 → the account is limited to zero red.
	cfg := store.FedRedLimitConfig{Limit: store.FedRedOff, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	if err := store.SetUserFedRedLimit(d, uid, ptrFloat(0)); err != nil {
		t.Fatal(err)
	}
	blocked, _, err := store.FedRedCheck(context.Background(), d, cfg, uid, now)
	if err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("override 0 with global off must block any red")
	}
	// Global active 1, override 100 → the looser override wins.
	if err := store.SetUserFedRedLimit(d, uid, ptrFloat(100)); err != nil {
		t.Fatal(err)
	}
	cfg.Limit = 1
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, now)
	if blocked {
		t.Fatal("override 100 must beat global limit 1")
	}
	// Clearing the override (NULL) restores inheritance → the global 1
	// blocks the −5 net again.
	if err := store.SetUserFedRedLimit(d, uid, nil); err != nil {
		t.Fatal(err)
	}
	blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, now)
	if !blocked {
		t.Fatal("cleared override must inherit the global limit again")
	}
}

// The exempt override (#58): the negative sentinel in the column means the
// account is never cut off, no matter how deep the red or how strict the
// global limit — FedRedCheck's existing "negative effective limit = off"
// rule is what honors it, so this test pins that the rule keeps applying to
// the OVERRIDE value, not just the global one.
func TestFedRedCheckExemptOverride(t *testing.T) {
	d := migratedDB(t)
	uid := fedUser(t, d, "alice")
	// Deep red: −1000 EUR consumed, nothing served.
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: "consumed",
		CostTotal: 1_000_000_000})
	now := time.Now()
	if err := store.SetUserFedRedLimit(d, uid, ptrFloat(store.FedRedOff)); err != nil {
		t.Fatal(err)
	}
	for _, global := range []float64{0, 1, store.FedRedOff} {
		cfg := store.FedRedLimitConfig{Limit: global, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
		blocked, retry, err := store.FedRedCheck(context.Background(), d, cfg, uid, now)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			t.Fatalf("exempt override must never block (global limit %v)", global)
		}
		if retry != 0 {
			t.Errorf("exempt retry = %v, want 0 (never blocked)", retry)
		}
	}
	// Clearing back to NULL re-inherits: the global 1 blocks the −1000 net.
	if err := store.SetUserFedRedLimit(d, uid, nil); err != nil {
		t.Fatal(err)
	}
	cfg := store.FedRedLimitConfig{Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	blocked, _, err := store.FedRedCheck(context.Background(), d, cfg, uid, now)
	if err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("cleared exempt must inherit the global limit again")
	}
}

func TestFedRedCheckAdminExempt(t *testing.T) {
	d := migratedDB(t)
	admin, err := store.CreateUser(d, "root", "", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: admin.ID, ModelID: 1, FedDirection: "consumed",
		CostTotal: 1_000_000_000})
	cfg := store.FedRedLimitConfig{Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	blocked, _, err := store.FedRedCheck(context.Background(), d, cfg, admin.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if blocked {
		t.Fatal("admins are exempt from the red limit")
	}
}

func TestFedRedCheckWindowExcludesOldRows(t *testing.T) {
	d := migratedDB(t)
	uid := fedUser(t, d, "alice")
	// One consumed row 40 days ago: outside 30d, inside all-time.
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: 1, FedDirection: "consumed",
		TS: ago(40 * 24 * time.Hour), CostTotal: 5_000_000})
	now := time.Now()
	cfg := store.FedRedLimitConfig{Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}
	if blocked, _, _ := store.FedRedCheck(context.Background(), d, cfg, uid, now); blocked {
		t.Fatal("a row outside the 30d window must not count")
	}
	cfg.Window = store.FedRedWindowAll
	blocked, retry, _ := store.FedRedCheck(context.Background(), d, cfg, uid, now)
	if !blocked {
		t.Fatal("all-time window must count the old row")
	}
	if retry != time.Hour {
		t.Errorf("all-time retry = %v, want the fixed 1 h advisory", retry)
	}
	// Calendar week: a row from last week is out of this week's window.
	cfg.Window = store.FedRedWindowWeek
	// "now" is real time; the row is 40 days old → outside any week.
	if blocked, _, _ = store.FedRedCheck(context.Background(), d, cfg, uid, now); blocked {
		t.Fatal("a row from a previous week must not count in the week window")
	}
}
