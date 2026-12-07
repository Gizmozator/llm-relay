package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOpenChmodsSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode = %o, want 600", fi.Mode().Perm())
	}
}

// applyUpTo runs the embedded migrations up to (and including) `last`,
// recording them in schema_version exactly like Migrate does — this builds a
// database at a pre-0010 schema so the rebuild path is exercised.
func applyUpTo(t *testing.T, d *sql.DB, last string) {
	t.Helper()
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
		version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name() > last {
			continue
		}
		content, err := migrations.ReadFile("migrations/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(string(content)); err != nil {
			t.Fatalf("apply %s: %v", f.Name(), err)
		}
		if _, err := d.Exec(`INSERT INTO schema_version(version, applied_at) VALUES(?, 'test')`, f.Name()); err != nil {
			t.Fatal(err)
		}
	}
}

// 0010 rebuilds models in place (drop name UNIQUE, add visibility +
// UNIQUE(backend_id,name)). Existing rows, ids, the AUTOINCREMENT sequence and
// every column value must survive, and the relaxed uniqueness must hold.
func TestMigrateRebuildsModelsPreservingRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	applyUpTo(t, d, "0009_bench_pp.sql")

	if _, err := d.Exec(`INSERT INTO backends(id,name,base_url,created_at)
		VALUES(1,'a','http://a','t'),(2,'b','http://b','t')`); err != nil {
		t.Fatal(err)
	}
	// Old schema: name is globally UNIQUE, so the rows need distinct names.
	if _, err := d.Exec(`INSERT INTO models(id,backend_id,upstream_model,name,enabled,
			price_in,price_out,price_cache_read,price_cache_write,context_length,
			concurrency_limit,bench_tok_per_s,bench_at,busy_threshold_pct,bench_pp_tok_per_s)
		VALUES(7,1,'up-a','alpha',1,11,12,13,14,4096,3,9.5,'2026-01-01T00:00:00Z',80,100.5),
		      (9,2,'up-b','beta',0,0,0,0,0,0,0,0,NULL,0,0),
		      (11,1,'up-c','gamma-old',1,0,0,0,0,0,0,0,NULL,0,0)`); err != nil {
		t.Fatal(err)
	}
	// Delete the top-id row BEFORE migrating: the rebuild must still carry
	// the AUTOINCREMENT high-water mark (11), not just max(surviving id)=9,
	// or new inserts reuse ids 10/11 and orphaned usage_log rows re-attach
	// to the wrong model.
	if _, err := d.Exec(`DELETE FROM models WHERE id=11`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	var id, backendID, enabled, priceIn, ctxLen, thr int64
	var name, vis, benchAt string
	var bench, benchPP float64
	err = d.QueryRow(`SELECT id, backend_id, name, visibility, enabled, price_in, context_length,
			bench_tok_per_s, bench_pp_tok_per_s, COALESCE(bench_at,''), busy_threshold_pct
		FROM models WHERE id=7`).
		Scan(&id, &backendID, &name, &vis, &enabled, &priceIn, &ctxLen, &bench, &benchPP, &benchAt, &thr)
	if err != nil {
		t.Fatal(err)
	}
	if name != "alpha" || vis != "public" || enabled != 1 || priceIn != 11 || ctxLen != 4096 ||
		bench != 9.5 || benchPP != 100.5 || benchAt != "2026-01-01T00:00:00Z" || thr != 80 {
		t.Errorf("rebuilt row 7 wrong: name=%q vis=%q en=%d price=%d ctx=%d tg=%v pp=%v at=%q thr=%d",
			name, vis, enabled, priceIn, ctxLen, bench, benchPP, benchAt, thr)
	}
	var disabled int
	if err := d.QueryRow(`SELECT enabled FROM models WHERE id=9`).Scan(&disabled); err != nil || disabled != 0 {
		t.Errorf("row 9 survived disabled: err=%v enabled=%d", err, disabled)
	}

	// The global name UNIQUE is gone: same name on another backend is fine...
	if _, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name) VALUES(2,'up-a','alpha')`); err != nil {
		t.Fatalf("same name on second backend rejected: %v", err)
	}
	// ...but same name on the same backend is still rejected.
	if _, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name) VALUES(1,'up-c','alpha')`); err == nil {
		t.Fatal("same name on same backend accepted, want UNIQUE failure")
	}
	// visibility is constrained to the two known values.
	if _, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name,visibility) VALUES(2,'up-x','x','bogus')`); err == nil {
		t.Fatal("bogus visibility accepted, want CHECK failure")
	}
	// AUTOINCREMENT continued past the pre-migration high-water mark (11),
	// not just past max(surviving id) (9): the sqlite_sequence row must
	// survive the rebuild even though row 11 was deleted beforehand.
	res, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name) VALUES(2,'up-d','gamma')`)
	if err != nil {
		t.Fatal(err)
	}
	if newID, _ := res.LastInsertId(); newID <= 11 {
		t.Errorf("new model id = %d, want > 11 (pre-migration high-water mark)", newID)
	}

	// The group tables exist and accept rows.
	if _, err := d.Exec(`INSERT INTO model_groups(name) VALUES('pool')`); err != nil {
		t.Fatalf("model_groups unusable: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO model_group_members(group_id,model_id,weight,position)
		VALUES((SELECT id FROM model_groups WHERE name='pool'),9,2.5,1)`); err != nil {
		t.Fatalf("model_group_members unusable: %v", err)
	}
	// A member row must reference real rows (FKs are live).
	if _, err := d.Exec(`INSERT INTO model_group_members(group_id,model_id) VALUES(1,9999)`); err == nil {
		t.Fatal("member with unknown model_id accepted, want FK failure")
	}

	// Re-running Migrate stays a no-op (0010 is recorded).
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
}

// TestWriteTxSerializeUnderConcurrentCommits pins the _txlock=immediate DSN
// setting: guard-read-then-write transactions must never leak
// SQLITE_BUSY_SNAPSHOT when another connection commits in between (with the
// default deferred mode the read takes a snapshot and any interleaved commit
// fails the later write immediately — busy_timeout does not wait it out).
// Two goroutines run short read-then-insert transactions with disjoint keys:
// no row ever conflicts, so any error here is lock machinery, not data.
func TestWriteTxSerializeUnderConcurrentCommits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contend.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	const rounds = 25
	errCh := make(chan error, 2)
	for g := 0; g < 2; g++ {
		go func(g int) {
			for i := 0; i < rounds; i++ {
				tx, err := d.Begin()
				if err != nil {
					errCh <- err
					return
				}
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil {
					tx.Rollback()
					errCh <- err
					return
				}
				if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES(?, ?)`,
					fmt.Sprintf("c%d-%d", g, i), "x"); err != nil {
					tx.Rollback()
					errCh <- err
					return
				}
				if err := tx.Commit(); err != nil {
					tx.Rollback()
					errCh <- err
					return
				}
			}
			errCh <- nil
		}(g)
	}
	for g := 0; g < 2; g++ {
		if err := <-errCh; err != nil {
			t.Fatalf("contended write tx: %v", err)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'c%-%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2*rounds {
		t.Errorf("settings rows = %d, want %d", n, 2*rounds)
	}
}

// 0022 absorbs the legacy single-hub settings triple into the first
// hub_connections row. A spoke paired between the federation release and
// the TLS commit has hub_url+hub_token but NO hub_pin key — the subselect
// for a missing key is NULL and hub_pin is NOT NULL, so without the
// COALESCE the whole migration aborts and the relay never starts after
// upgrade. Pinned here: full triple, missing pin, idempotence, and the
// "both-or-nothing" guard (a half-paired spoke gets no phantom connection).
func TestMigrate0022AbsorbsLegacyHub(t *testing.T) {
	open0021 := func(t *testing.T) *sql.DB {
		t.Helper()
		d, err := Open(filepath.Join(t.TempDir(), "fed.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		applyUpTo(t, d, "0021_fed_red_limit.sql")
		return d
	}
	set := func(t *testing.T, d *sql.DB, key, value string) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO settings(key,value) VALUES(?,?)`, key, value); err != nil {
			t.Fatal(err)
		}
	}
	// connRow reads the single absorbed row (fails unless exactly one).
	type connRow struct {
		label, url, token, pin, hubName, slug string
		enabled                               int
	}
	oneConn := func(t *testing.T, d *sql.DB) connRow {
		t.Helper()
		var r connRow
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM hub_connections`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("hub_connections rows = %d, want 1", n)
		}
		if err := d.QueryRow(`SELECT label, hub_url, fed_token, hub_pin, hub_name, slug, enabled
			FROM hub_connections`).Scan(&r.label, &r.url, &r.token, &r.pin, &r.hubName, &r.slug,
			&r.enabled); err != nil {
			t.Fatal(err)
		}
		return r
	}
	legacyKeysGone := func(t *testing.T, d *sql.DB) {
		t.Helper()
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM settings
			WHERE key IN ('hub_url','hub_token','hub_pin','hub_fed_name')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%d legacy settings keys survived, want 0", n)
		}
	}

	t.Run("full triple", func(t *testing.T) {
		d := open0021(t)
		set(t, d, "hub_url", "https://hub.example.fi")
		set(t, d, "hub_token", "fed-abc")
		set(t, d, "hub_pin", "sha256:aa")
		set(t, d, "hub_fed_name", "ranta")
		if err := Migrate(d); err != nil {
			t.Fatal(err)
		}
		r := oneConn(t, d)
		if r.label != "Primary hub" || r.url != "https://hub.example.fi" || r.token != "fed-abc" ||
			r.pin != "sha256:aa" || r.hubName != "ranta" || r.slug != "" || r.enabled != 1 {
			t.Errorf("absorbed row = %+v", r)
		}
		legacyKeysGone(t, d)
	})

	t.Run("missing pin", func(t *testing.T) {
		d := open0021(t)
		set(t, d, "hub_url", "https://hub.example.fi")
		set(t, d, "hub_token", "fed-abc")
		// No hub_pin key: pre-TLS spoke. The absorb must not die on NOT NULL.
		if err := Migrate(d); err != nil {
			t.Fatalf("migrate without hub_pin key: %v", err)
		}
		r := oneConn(t, d)
		if r.pin != "" || r.url != "https://hub.example.fi" || r.token != "fed-abc" {
			t.Errorf("absorbed row = %+v, want empty pin", r)
		}
		legacyKeysGone(t, d)
	})

	t.Run("idempotent", func(t *testing.T) {
		d := open0021(t)
		set(t, d, "hub_url", "https://hub.example.fi")
		set(t, d, "hub_token", "fed-abc")
		if err := Migrate(d); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(d); err != nil {
			t.Fatal(err)
		}
		oneConn(t, d) // still exactly one row after the second pass
	})

	t.Run("non-spoke untouched", func(t *testing.T) {
		// No legacy keys at all (standalone/hub role): nothing to absorb.
		d := open0021(t)
		if err := Migrate(d); err != nil {
			t.Fatal(err)
		}
		if n := func() int {
			var n int
			if err := d.QueryRow(`SELECT COUNT(*) FROM hub_connections`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}(); n != 0 {
			t.Errorf("hub_connections rows = %d, want 0", n)
		}
		// Half-paired (url without token): still no phantom connection —
		// the absorb requires BOTH keys, and the stray key is dropped with
		// the rest (one source of truth).
		d2 := open0021(t)
		set(t, d2, "hub_url", "https://hub.example.fi")
		if err := Migrate(d2); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := d2.QueryRow(`SELECT COUNT(*) FROM hub_connections`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("half-paired spoke got %d connection rows, want 0", n)
		}
		legacyKeysGone(t, d2)
	})
}

// #40: the applied-check must run inside the migration tx. Two processes
// booting at once used to both read exists==0 outside the tx and both
// apply — the loser died on "table already exists" / the schema_version
// PK even though the migration had succeeded. With the check inside the
// immediate-lock tx, a second Migrate over the same file is a clean no-op
// even when the first holds the write lock mid-run.
func TestMigrateConcurrentIsNoOp(t *testing.T) {
	path := t.TempDir() + "/race.db"
	d1, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d1.Close()
	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, d := range []*sql.DB{d1, d2} {
		wg.Add(1)
		go func(i int, d *sql.DB) {
			defer wg.Done()
			errs[i] = Migrate(d)
		}(i, d)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrate %d = %v, want nil (double-apply must not happen)", i, err)
		}
	}
	// Exactly one row per migration file, and the schema is usable.
	var n int
	if err := d1.QueryRow(`SELECT COUNT(*) FROM schema_version`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	if n != len(files) {
		t.Errorf("schema_version rows = %d, want %d (one per file)", n, len(files))
	}
	if _, err := d1.Exec(`INSERT INTO users(username, pass_hash, role, created_at) VALUES('u','h','user','now')`); err != nil {
		t.Errorf("schema unusable after concurrent migrate: %v", err)
	}
}

// 0034 (#116): the borrowed-row admin flags become real on a hub, and the
// default share mode is 'all' (inherit the provider). Rows materialized
// before #116 carry 'off' — the value the materializer never wrote and no
// gate ever read — so the migration flips every synthetic-backend row
// ('peer://…' borrowed-from-spokes AND 'hub://…' spoke-side) to 'all',
// matching what the INSERT default becomes. Spoke-side flags are inert, so
// flipping them is harmless; a deliberate 'allowlist'/'owner' is left alone.
func TestMigrate0034FlipsBorrowedRows(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "b34.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0033_fed_provider_online.sql")
	insert := func(beName, beURL, model, vis string) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO backends(name, base_url, created_at) VALUES(?,?, 'now')`,
			beName, beURL); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO models(backend_id, upstream_model, name, fed_visibility)
			SELECT id, 'up', ?, ? FROM backends WHERE name=?`, model, vis, beName); err != nil {
			t.Fatal(err)
		}
	}
	insert("local", "http://engine:8080", "local-off", "off")
	insert("peer5", "peer://5", "borrowed-off", "off")
	insert("peerp9", "peer://p9", "link-off", "off")
	insert("hubc1", "hub://c1", "spokeside-off", "off")
	insert("peer6", "peer://6", "borrowed-list", "allowlist")

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	visOf := func(model string) string {
		t.Helper()
		var v string
		if err := d.QueryRow(`SELECT fed_visibility FROM models WHERE name=?`, model).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, model := range []string{"borrowed-off", "link-off", "spokeside-off"} {
		if v := visOf(model); v != "all" {
			t.Errorf("%s fed_visibility = %q, want all (flipped by 0034)", model, v)
		}
	}
	if v := visOf("local-off"); v != "off" {
		t.Errorf("local row = %q, want off (local rows are not borrowed)", v)
	}
	if v := visOf("borrowed-list"); v != "allowlist" {
		t.Errorf("deliberate allowlist row = %q, want allowlist (only 'off' flips)", v)
	}
	// The new table exists and cascades with the model row.
	if _, err := d.Exec(`INSERT INTO users(username, pass_hash, role, created_at) VALUES('o','h','user','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO peers(name, owner_user_id, key_hash, created_at) VALUES('p',1,'h1','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO fed_peer_allowlist(model_id, peer_id) VALUES(1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM models WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_peer_allowlist`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("allowlist rows survived the model delete: %d", n)
	}
}

// 0035 (#118): models.price_image and usage_log.images / cost_images exist
// and default to 0 — an untouched row is a free image model and a
// token-only usage row carries no image line.
func TestMigrate0035ImageDefaults(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "b35.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0034_fed_peer_allowlist.sql")
	if _, err := d.Exec(`INSERT INTO backends(name, base_url, created_at) VALUES('b','http://e:1','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models(backend_id, upstream_model, name) VALUES(1,'up','img')`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	var priceImage int64
	if err := d.QueryRow(`SELECT price_image FROM models WHERE name='img'`).Scan(&priceImage); err != nil {
		t.Fatal(err)
	}
	if priceImage != 0 {
		t.Errorf("pre-existing model price_image = %d, want 0", priceImage)
	}
	// A usage row written after the migration (omitting the new columns —
	// exactly what a token-only insert does) defaults both image columns 0.
	if _, err := d.Exec(`INSERT INTO usage_log(ts, endpoint) VALUES('now','chat')`); err != nil {
		t.Fatal(err)
	}
	var images, costImages int64
	if err := d.QueryRow(`SELECT images, cost_images FROM usage_log`).Scan(&images, &costImages); err != nil {
		t.Fatal(err)
	}
	if images != 0 || costImages != 0 {
		t.Errorf("usage defaults = %d/%d, want 0/0", images, costImages)
	}
}

// 0036 (#119): rows predating the migration are SEEDED with the discovery
// name heuristics — a pre-existing whisper/-vision/sd row must not be born
// text/text while the same release's input gate blocks its real traffic.
// This test is the SQL-vs-Go-table consistency pin: every marker in
// store.modalityHeuristics gets a row here, and the expected CSVs are the
// Go pipeline's outputs (heuristics extend text, sorted+deduped).
func TestMigrate0036ModalityBackfill(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "b36.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0035_image_pricing.sql")
	if _, err := d.Exec(`INSERT INTO backends(name, base_url, created_at) VALUES('b','http://e:1','now')`); err != nil {
		t.Fatal(err)
	}
	names := []string{"whisper-large", "llava-vl", "llava-vision", "mytts",
		"voice-audio-x", "speech-synth", "sd-xl", "sdxl", "flux-dev",
		"dall-e-3", "imagen-2", "plain-chat", "Whisper-CAPITALS"}
	for _, n := range names {
		if _, err := d.Exec(`INSERT INTO models(backend_id, upstream_model, name) VALUES(1,?,?)`, n, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"whisper-large":    {"audio,text", "text"},
		"llava-vl":         {"image,text", "text"},
		"llava-vision":     {"image,text", "text"},
		"mytts":            {"text", "audio,text"},
		"voice-audio-x":    {"text", "audio,text"},
		"speech-synth":     {"text", "audio,text"},
		"sd-xl":            {"text", "image,text"},
		"sdxl":             {"text", "image,text"},
		"flux-dev":         {"text", "image,text"},
		"dall-e-3":         {"text", "image,text"},
		"imagen-2":         {"text", "image,text"},
		"plain-chat":       {"text", "text"},
		"Whisper-CAPITALS": {"audio,text", "text"}, // LIKE is ASCII case-insensitive
	}
	for name, w := range want {
		var in, out string
		if err := d.QueryRow(`SELECT input_modalities, output_modalities FROM models WHERE name=?`, name).Scan(&in, &out); err != nil {
			t.Fatal(err)
		}
		if in != w[0] || out != w[1] {
			t.Errorf("%s backfill = (%q,%q), want (%q,%q)", name, in, out, w[0], w[1])
		}
		var src string
		if err := d.QueryRow(`SELECT modalities_source FROM models WHERE name=?`, name).Scan(&src); err != nil {
			t.Fatal(err)
		}
		if src != "auto" {
			t.Errorf("%s source = %q, want auto (nobody chose the backfill)", name, src)
		}
	}
}

// 0037 (#128): fed_price_accepted exists after Migrate and holds ONE ROW
// PER (name, price) pair ever accepted — the composite key keeps the whole
// acceptance history of a name (accept P, later accept Q: a walk-back to P
// across a restart must not re-gate a price the admin demonstrably agreed
// to), and re-inserting the same quadruple — the shape recordAcceptedPrice
// writes on a repeat accept — dedupes via ON CONFLICT DO NOTHING.
func TestMigrate0037PriceAcceptedTable(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "b37.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0036_modalities.sql")
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES('hub/a/m',1,2,3,4)`); err != nil {
		t.Fatal(err)
	}
	// A second accepted price for the same name is a SEPARATE record, not
	// an overwrite: both stay agreed.
	if _, err := d.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES('hub/a/m',9,2,3,4)
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	// The same quadruple again dedupes on the composite key.
	if _, err := d.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES('hub/a/m',1,2,3,4)
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Query(`SELECT price_in, price_out, price_cache_read, price_cache_write
		FROM fed_price_accepted WHERE name='hub/a/m' ORDER BY price_in`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][4]int64
	for rows.Next() {
		var p [4]int64
		if err := rows.Scan(&p[0], &p[1], &p[2], &p[3]); err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != [4]int64{1, 2, 3, 4} || got[1] != [4]int64{9, 2, 3, 4} {
		t.Errorf("records = %v, want both accepted prices kept once each", got)
	}
}

// 0037 backfill (#128 fix round): rows accepted BEFORE this migration existed
// — synthetic serving rows, price_pending=0 — carry no record, so without the
// upgrade backfill the first restart after the upgrade re-gates every one of
// them, the exact symptom the table exists to remove. The backfill records
// the serving synthetic rows and leaves alone the gated ones (a pending
// proposal is not an acceptance) and the local ones (not this table's
// business). Migrations run at DB-open BEFORE PurgeSynthetic, so the upgrade
// still sees the rows to read.
func TestMigrate0037BackfillsAcceptedPrices(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "old37.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0036_modalities.sql")
	// The pre-0037 world: a hub-side peer:// backend and a spoke-side hub://
	// backend, each with one SERVING (price_pending=0 — accepted or
	// grandfathered) and one gated model, plus a local backend whose serving
	// row must stay out of the table.
	if _, err := d.Exec(`INSERT INTO backends(id,name,base_url,created_at)
		VALUES(1,'peer','peer://7','t'),(2,'hub-c1','hub://c1','t'),(3,'local','http://local','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name,enabled,
			price_in,price_out,price_cache_read,price_cache_write,price_pending)
		VALUES(1,'up-a','hub/a/accepted',1,11,12,13,14,0),
		      (1,'up-b','hub/a/gated',1,21,22,23,24,1),
		      (2,'up-c','hub/c/accepted',1,31,32,33,34,0),
		      (3,'up-d','local-row',1,41,42,43,44,0)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	var p [4]int64
	for name, want := range map[string][4]int64{
		"hub/a/accepted": {11, 12, 13, 14},
		"hub/c/accepted": {31, 32, 33, 34},
	} {
		if err := d.QueryRow(`SELECT price_in, price_out, price_cache_read, price_cache_write
			FROM fed_price_accepted WHERE name=?`, name).Scan(&p[0], &p[1], &p[2], &p[3]); err != nil {
			t.Fatalf("serving synthetic row %q got no acceptance record: %v", name, err)
		}
		if p != want {
			t.Errorf("%s record = %v, want the row's serving prices %v", name, p, want)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_price_accepted WHERE name IN
		('hub/a/gated','local-row')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("backfilled %d rows that must stay out (gated synthetic / local) — a pending proposal is not an acceptance", n)
	}
}

// 0038 (#132): models.raw_entry — the stored /v1/models entry behind a
// detection. Nullable TEXT with NO default and no backfill: a row that predates
// the migration has genuinely never had its entry captured, and inventing an
// empty one would make "the engine replied nothing" indistinguishable from "we
// never looked". The column must be writable and readable as plain text, and
// every pre-existing row must come out NULL.
func TestMigrate0038RawEntryColumn(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "old38.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0037_fed_price_accepted.sql")
	if _, err := d.Exec(`INSERT INTO backends(id,name,base_url,created_at)
		VALUES(1,'local','http://local','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models(backend_id,upstream_model,name)
		VALUES(1,'up-a','a'),(1,'up-b','b')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	// Column exists, is TEXT, and is nullable with no default.
	var name, typ string
	var notNull int
	var dflt sql.NullString
	if err := d.QueryRow(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('models')
		WHERE name='raw_entry'`).Scan(&name, &typ, &notNull, &dflt); err != nil {
		t.Fatalf("raw_entry column missing after 0038: %v", err)
	}
	if strings.ToLower(typ) != "text" {
		t.Errorf("raw_entry type = %q, want TEXT", typ)
	}
	if notNull != 0 {
		t.Error("raw_entry must be nullable — absent is the honest answer for a row never probed")
	}
	if dflt.Valid {
		t.Errorf("raw_entry default = %v, want none (absent is NULL, not '')", dflt)
	}

	// Pre-existing rows read back NULL, not ''.
	rows, err := d.Query(`SELECT raw_entry FROM models ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v.Valid {
			t.Errorf("row %d has raw_entry = %q after the upgrade, want NULL", n, v.String)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("saw %d rows, want the 2 pre-existing ones", n)
	}

	// Round-trip: the writer's bounded copy is stored verbatim, and an
	// overwrite replaces it (one value per row — the column never grows).
	if _, err := d.Exec(`UPDATE models SET raw_entry=? WHERE id=1`, `{"id":"up-a","v":1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET raw_entry=? WHERE id=1`, `{"id":"up-a","v":2}`); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := d.QueryRow(`SELECT raw_entry FROM models WHERE id=1`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != `{"id":"up-a","v":2}` {
		t.Errorf("raw_entry = %q, want the newest probe's entry", got)
	}
	// Re-running Migrate is a no-op: the ALTER must not fire twice.
	if err := Migrate(d); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

// backfill0041 returns the backfill statement exactly as 0041 spells it, taken
// from the embedded migration file (everything from its UPDATE onward — the
// UPDATE is the file's last statement). Reading it instead of copying it means
// the idempotency pin below tests the statement that actually ships: change the
// migration's WHERE and this test sees it.
func backfill0041(t *testing.T) string {
	t.Helper()
	content, err := migrations.ReadFile("migrations/0041_key_name_snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(content), "UPDATE usage_log")
	if i < 0 {
		t.Fatal("0041 carries no backfill UPDATE")
	}
	return strings.TrimSpace(string(content)[i:])
}

// 0041 (#152/#153): usage_log.key_name — the name snapshot the usage views read
// instead of joining api_keys, so a key purge or an account delete can no longer
// blank the key column in past rows. The backfill must reproduce EXACTLY what
// the old join answered (history renders unchanged after the upgrade) and must
// leave three cases NULL on purpose: a row whose key row is already gone (it
// keeps rendering "(deleted key)" — there is no name left to recover, and
// inventing one would be a lie), the synthetic federation rows (api_key_id 0)
// and a row with no key id at all. The column is nullable TEXT with no default:
// "no name recorded" must stay distinguishable from a name.
func TestMigrate0041KeyNamesSurvive(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "old41.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0040_group_price_source.sql")
	if _, err := d.Exec(`INSERT INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'alice','h','user','t'),(2,'bob','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO api_keys(id,user_id,name,key_hash,key_prefix,created_at)
		VALUES(1,1,'laptop','h1','sk-1','t'),(2,1,'phone','h2','sk-2','t'),(3,2,'work','h3','sk-3','t')`); err != nil {
		t.Fatal(err)
	}
	// One row per case. Key 3 is deleted below, so its row is the pre-upgrade
	// orphan the backfill must NOT name.
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,api_key_id) VALUES
		('2026-12-01T10:00:00Z','chat',1,1),
		('2026-12-01T10:01:00Z','chat',1,1),
		('2026-12-01T10:02:00Z','chat',1,2),
		('2026-12-01T10:03:00Z','chat',2,3),
		('2026-12-01T10:04:00Z','chat',1,0),
		('2026-12-01T10:05:00Z','chat',1,NULL),
		('2026-12-01T10:06:00Z','chat',1,99)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM api_keys WHERE id=3`); err != nil {
		t.Fatal(err)
	}

	// The pre-upgrade read path's answer for every row: the join the views used
	// (COALESCE'd to '' exactly like usageRowSelect did).
	before := map[int64]string{}
	rows, err := d.Query(`SELECT u.id, COALESCE(k.name,'') FROM usage_log u
		LEFT JOIN api_keys k ON k.id = u.api_key_id ORDER BY u.id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		before[id] = name
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(before) != 7 {
		t.Fatalf("seeded %d usage rows, want 7", len(before))
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	// Column shape: nullable TEXT, no default (NULL is the honest "no name").
	var colName, colType string
	var notNull int
	var dflt sql.NullString
	if err := d.QueryRow(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('usage_log')
		WHERE name='key_name'`).Scan(&colName, &colType, &notNull, &dflt); err != nil {
		t.Fatalf("key_name column missing after 0041: %v", err)
	}
	if strings.ToLower(colType) != "text" {
		t.Errorf("key_name type = %q, want TEXT", colType)
	}
	if notNull != 0 {
		t.Error("key_name must be nullable — no-name rows must stay distinguishable from named ones")
	}
	if dflt.Valid {
		t.Errorf("key_name default = %v, want none", dflt)
	}

	// Every row's snapshot equals what the join used to answer — '' (stored as
	// NULL) for the rows with no key row to read a name from.
	got, err := d.Query(`SELECT id, COALESCE(key_name,'') FROM usage_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	n := 0
	for got.Next() {
		var id int64
		var name string
		if err := got.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		n++
		if want := before[id]; name != want {
			t.Errorf("row %d key_name = %q, want %q (the backfill must match the join it replaces)", id, name, want)
		}
	}
	if err := got.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Fatalf("saw %d rows, want 7", n)
	}
	// Named explicitly because they are the ones a careless backfill would name:
	// the two orphans (key 99 never existed, key 3 was deleted before the
	// upgrade) and the two federation-shaped rows (api_key_id 0 and NULL).
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE key_name IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("%d rows left unnamed, want 4 (two orphans + federation + no-key-id)", n)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE key_name IS NULL
		AND api_key_id IN (0, 99)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("only %d of the orphan/federation rows stayed unnamed, want 2", n)
	}

	// Idempotent: re-applying the statement never overwrites a name that is
	// already on a row, and repairs one that is missing.
	if _, err := d.Exec(`UPDATE usage_log SET key_name='frozen' WHERE api_key_id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE usage_log SET key_name=NULL WHERE api_key_id=2`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(backfill0041(t)); err != nil {
		t.Fatal(err)
	}
	var frozen, repaired string
	if err := d.QueryRow(`SELECT key_name FROM usage_log WHERE api_key_id=1 LIMIT 1`).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	if frozen != "frozen" {
		t.Errorf("re-running the backfill overwrote a recorded name (%q)", frozen)
	}
	if err := d.QueryRow(`SELECT key_name FROM usage_log WHERE api_key_id=2`).Scan(&repaired); err != nil {
		t.Fatal(err)
	}
	if repaired != "phone" {
		t.Errorf("re-running the backfill left a missing name as %q, want phone", repaired)
	}
	// Re-running Migrate is a no-op: the ALTER must not fire twice.
	if err := Migrate(d); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

// backfill0043 returns the backfill statement exactly as 0043 spells it, read
// from the embedded migration file (everything from its UPDATE onward), so the
// idempotency pin below tests the statement that actually ships.
func backfill0043(t *testing.T) string {
	t.Helper()
	content, err := migrations.ReadFile("migrations/0043_fed_credit.sql")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(content), "UPDATE usage_log")
	if i < 0 {
		t.Fatal("0043 carries no backfill UPDATE")
	}
	return strings.TrimSpace(string(content)[i:])
}

// 0043 (#165): usage_log.fed_credit — the stamp that says "I am the credit leg
// of a federation double entry whose primary leg this box already has", so the
// busy/utilization math counts one window per physical occupation instead of
// two. The backfill has to reconstruct that stamp for rows written before the
// column existed, and it must get three things right:
//
//   - the hub's credit legs (a served row naming a local peer, or a peering
//     link) become 1 — those are the rows that were doubling the hub's busy time;
//   - a spoke's own served row stays 0: it names neither a peer nor a link (its
//     counterparty is a hub_connection, stamped fed_conn_id), and it is the ONLY
//     row this box holds for a request it served, so its window must survive;
//   - plain local rows and consumed legs stay 0 — they are primary legs.
//
// The column is INTEGER NOT NULL DEFAULT 0: 0 is "primary leg / not a credit",
// so every row the backfill does not touch keeps the pre-upgrade behaviour.
func TestMigrate0043FedCreditStamp(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "old43.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	applyUpTo(t, d, "0042_hub_owner_name.sql")
	// One row per federation shape the writers produce. ts/endpoint are the only
	// NOT NULL columns beyond the defaults.
	if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,fed_direction,fed_peer_id,fed_user,fed_conn_id,fed_link_id) VALUES
		('2026-12-01T10:00:00Z','chat',1,'',NULL,'',NULL,NULL),          -- 1 plain local row
		('2026-12-01T10:01:00Z','chat',1,'consumed',7,'',NULL,NULL),     -- 2 hub primary leg
		('2026-12-01T10:01:00Z','chat',2,'served',7,'alice',NULL,NULL),  -- 3 hub credit mirror
		('2026-12-01T10:02:00Z','chat',3,'served',9,'origin',NULL,NULL), -- 4 transit served leg
		('2026-12-01T10:03:00Z','chat',-200,'served',NULL,'partner',NULL,4), -- 5 peering served leg
		('2026-12-01T10:04:00Z','chat',-1,'served',NULL,'hub-user',3,NULL),  -- 6 spoke's own served row
		('2026-12-01T10:05:00Z','chat',-1,'served',NULL,'hub-user',NULL,NULL) -- 7 pre-#24 spoke row
	`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	// Column shape: INTEGER NOT NULL DEFAULT 0 — 0 must be the stored default,
	// not just a Go-side convention, or a raw writer would insert NULL and the
	// busy filter (fed_credit = 0) would silently drop the row.
	var name, typ string
	var notnull, dflt int
	if err := d.QueryRow(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('usage_log')
		WHERE name='fed_credit'`).Scan(&name, &typ, &notnull, &dflt); err != nil {
		t.Fatalf("fed_credit column missing after 0043: %v", err)
	}
	if strings.ToLower(typ) != "integer" {
		t.Errorf("fed_credit type = %q, want INTEGER", typ)
	}
	if notnull != 1 {
		t.Error("fed_credit must be NOT NULL — a NULL leg would vanish from the busy query")
	}
	if dflt != 0 {
		t.Errorf("fed_credit default = %d, want 0 (primary leg is the default)", dflt)
	}

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := d.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The three credit legs are stamped, and ONLY those.
	if n := count(`SELECT COUNT(*) FROM usage_log WHERE fed_credit = 1 AND id IN (3,4,5)`); n != 3 {
		t.Errorf("%d of the three credit legs got the stamp, want 3", n)
	}
	if n := count(`SELECT COUNT(*) FROM usage_log WHERE fed_credit = 1 AND id NOT IN (3,4,5)`); n != 0 {
		t.Errorf("%d rows outside the credit-leg shapes were stamped, want 0", n)
	}
	// Named one by one because each is a shape a careless backfill would stamp:
	// the spoke's own served row (the anti-naive case: no peer, no link, and no
	// primary leg on this box) and the two primary legs.
	for _, id := range []int{1, 2, 6, 7} {
		if n := count(`SELECT COUNT(*) FROM usage_log WHERE id = ? AND fed_credit = 0`, id); n != 1 {
			t.Errorf("row %d must stay unstamped (it is the leg that carries the busy window), got %d", id, n)
		}
	}
	// A served row naming a hub_connection and nothing else is the shape that
	// must survive: if this ever reads as a credit leg, a spoke reports 0 % busy
	// for every federated request it served.
	if n := count(`SELECT COUNT(*) FROM usage_log WHERE fed_credit = 1 AND fed_peer_id IS NULL
		AND fed_link_id IS NULL`); n != 0 {
		t.Errorf("%d served rows with no peer and no link were stamped, want 0", n)
	}

	// Idempotent: re-running never unstamps a stamped row and never stamps a row
	// outside the shape, so a repair pass is always safe to repeat.
	if _, err := d.Exec(`UPDATE usage_log SET fed_credit = 0 WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE usage_log SET fed_credit = 1 WHERE id = 6`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(backfill0043(t)); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT COUNT(*) FROM usage_log WHERE id = 3 AND fed_credit = 1`); n != 1 {
		t.Error("re-running the backfill did not restore the stamp on a credit-leg row")
	}
	if n := count(`SELECT COUNT(*) FROM usage_log WHERE id = 6 AND fed_credit = 1`); n != 1 {
		t.Error("re-running the backfill unstamped a row it had never stamped")
	}
	// Re-running Migrate is a no-op: the ALTER must not fire twice.
	if err := Migrate(d); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

// 0045 (#169) is ADDITIVE: applying it to a database that already holds
// usage_log rows must not rewrite them and must leave their model_uid NULL
// (no backfill — old rows carry no UUID, and the read path's
// COALESCE(mi.model_id, u.model_id) falls back to model_id for them). The
// model_identity table is created empty and the two model_uid columns
// appear. This is the migration half of design test plan item 7; the
// read-path fallback itself is pinned at the store layer by
// TestReAttributionPre169RowFallsBackToModelID.
func TestMigrate0045IsAdditiveNoBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Build the pre-#169 schema (up to 0044) and write usage rows into it.
	applyUpTo(t, d, "0044_fed_pruned.sql")
	if _, err := d.Exec(`INSERT INTO usage_log(ts, endpoint, model_id, cost_total)
		VALUES('2026-01-01T00:00:00Z','chat',1,100),('2026-01-02T00:00:00Z','chat',1,200)`); err != nil {
		t.Fatal(err)
	}

	// Apply 0045.
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	// The old rows survived with model_uid NULL — 0045 must not backfill.
	var nulls, total int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE model_uid IS NULL`).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 2 || nulls != total {
		t.Errorf("usage_log: %d/%d rows have NULL model_uid, want all %d (0045 must not backfill, must not rewrite)", nulls, total, total)
	}

	// The identity table exists and is empty (no UUIDs yet).
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity`).Scan(&n); err != nil {
		t.Fatalf("model_identity table missing after 0045: %v", err)
	}
	if n != 0 {
		t.Errorf("model_identity holds %d rows, want 0 (0045 creates it empty)", n)
	}

	// Both model_uid cache columns exist.
	for _, tbl := range []string{"models", "usage_log"} {
		var hasCol int
		if err := d.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='model_uid'`, tbl).Scan(&hasCol); err != nil {
			t.Fatal(err)
		}
		if hasCol != 1 {
			t.Errorf("%s.model_uid column missing after 0045", tbl)
		}
	}
}
