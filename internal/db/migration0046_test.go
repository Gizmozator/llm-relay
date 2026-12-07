// Migration 0046 (#173): usage_log.served_owner_user_id.
//
// The fairness ledger's SERVED side is derived by joining
// usage_log → models → backends, and usage_log.model_id has no foreign key, so
// a hard-deleted model row deletes one leg of the double entry while the
// consumed leg (a pass that reads usage_log alone) keeps charging. The stamp
// records at write time what the join cannot reconstruct later, and the
// backfill gives history the same protection wherever it is still derivable.
//
// What the backfill must get right — and what would silently corrupt a ledger
// if it were written loosely:
//
//   - an owned, non-synthetic backend stamps its owner;
//   - an UNOWNED backend (#47: the relay's own capacity) stays NULL — "no
//     credit" is not the same as "unknown", and a NULL keeps today's behaviour;
//   - a SYNTHETIC peer:///hub:// backend stays NULL even when it carries an
//     owner (#136): crediting a local account with served for a partner's
//     hardware inflates their Net on capacity they did not provide;
//   - a row whose model row is already gone stays NULL: the stamp is a
//     write-time fact, and inventing one from nothing is how a ledger starts
//     crediting people for traffic they never served.
package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// backfill0046 returns the backfill statement exactly as 0046 spells it (the
// file from its UPDATE onward), so the idempotency pin tests the statement that
// actually ships rather than a copy that can drift.
func backfill0046(t *testing.T) string {
	t.Helper()
	content, err := migrations.ReadFile("migrations/0046_served_owner.sql")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(content), "UPDATE usage_log")
	if i < 0 {
		t.Fatal("0046 carries no backfill UPDATE")
	}
	return strings.TrimSpace(string(content)[i:])
}

func TestMigrate0046ServedOwnerStamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old46.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	// Pre-0046 schema, then rows, then Migrate: the backfill runs against real
	// history exactly as it does on a live box at startup.
	applyUpTo(t, d, "0045_model_identity.sql")
	if _, err := d.Exec(`INSERT INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','t'),(2,'other','h','user','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO backends(id,name,base_url,created_at,owner_user_id) VALUES
		(1,'owned','http://gpu1',      't',1),
		(2,'server','http://gpu2',     't',NULL),
		(3,'peer','peer://7',          't',1),
		(4,'hubrow','hub://c3',        't',2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models(id,backend_id,upstream_model,name) VALUES
		(10,1,'up-a','a'),(11,2,'up-b','b'),(12,3,'up-c','c'),(13,4,'up-d','d')`); err != nil {
		t.Fatal(err)
	}
	// id 99 points at a model row that does not exist — the shape a hard
	// delete leaves behind (no FK on usage_log.model_id).
	if _, err := d.Exec(`INSERT INTO usage_log(id,ts,endpoint,user_id,model_id,cost_total) VALUES
		(1,'2026-12-01T10:00:00Z','chat',2,10,100),
		(2,'2026-12-01T10:01:00Z','chat',2,11,100),
		(3,'2026-12-01T10:02:00Z','chat',2,12,100),
		(4,'2026-12-01T10:03:00Z','chat',2,13,100),
		(5,'2026-12-01T10:04:00Z','chat',2,99,100)`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	// Column shape: a plain nullable INTEGER. NOT NULL/DEFAULT would force a
	// sentinel into "nobody is credited", and the ledger reads NULL as that.
	var name, typ string
	var notnull, dflt sql.NullString
	if err := d.QueryRow(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('usage_log')
		WHERE name='served_owner_user_id'`).Scan(&name, &typ, &notnull, &dflt); err != nil {
		t.Fatalf("served_owner_user_id column missing after 0046: %v", err)
	}
	if strings.ToLower(typ) != "integer" {
		t.Errorf("column type = %q, want INTEGER", typ)
	}
	if notnull.String != "" && notnull.String != "0" {
		t.Errorf("column is NOT NULL; NULL must stay representable (it means nobody is credited)")
	}
	if dflt.Valid {
		t.Errorf("column has default %q; a writer that omits it must land on NULL", dflt.String)
	}

	stamp := func(row int) sql.NullInt64 {
		t.Helper()
		var v sql.NullInt64
		if err := d.QueryRow(`SELECT served_owner_user_id FROM usage_log WHERE id=?`, row).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := stamp(1); !v.Valid || v.Int64 != 1 {
		t.Errorf("owned local backend: stamp = %v, want 1", v)
	}
	for _, row := range []int{2, 3, 4, 5} {
		if v := stamp(row); v.Valid {
			t.Errorf("usage row %d stamped %d, want NULL (unowned backend, synthetic backend, or a model row that is already gone)",
				row, v.Int64)
		}
	}

	// Idempotent: a second pass must not rewrite a stamped row, and must not
	// invent a stamp for the rows the rules keep NULL. Migrate itself cannot
	// re-fire (schema_version records the file), so the statement is run again
	// directly — the same bytes the migration ships.
	if _, err := d.Exec(backfill0046(t)); err != nil {
		t.Fatal(err)
	}
	if v := stamp(1); !v.Valid || v.Int64 != 1 {
		t.Errorf("re-running the backfill changed the stamp to %v, want 1", v)
	}
	var unstamped int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE served_owner_user_id IS NULL`).Scan(&unstamped); err != nil {
		t.Fatal(err)
	}
	if unstamped != 4 {
		t.Errorf("re-running the backfill stamped %d rows, want the 4 the rules keep NULL", 5-unstamped)
	}

	// The stamp follows the OWNER, not the row: pointing a backend at a
	// different account is an operator edit, and history keeps the account the
	// traffic actually served (the join still wins at read time, so this only
	// matters once the model row is gone).
	if _, err := d.Exec(`UPDATE backends SET owner_user_id=2 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(backfill0046(t)); err != nil {
		t.Fatal(err)
	}
	if v := stamp(1); !v.Valid || v.Int64 != 1 {
		t.Errorf("backfill re-stamped an existing row to %v; the stamp is a write-time snapshot", v)
	}
}
