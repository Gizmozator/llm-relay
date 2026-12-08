// Ticket #169 — the read path: the re-attribution pin (design test plan
// item 5, THE PIN that matters most) and the fallback it depends on.
//
// The whole point of #169: a usage row written before a model row dies is
// STILL attributed after the model is re-materialized. #155 (restart
// reconciles, row kept) and #168 (prune disables, row kept) both preserve
// the row, so both keep models.id stable and usage refs attributed — but a
// role change / hard delete kills the row, and the INNER JOIN on the dead
// model_id then drops the usage row from every fairness pass: it is billed
// by SummarizeUsage (which reads usage_log alone) yet invisible to the
// ledger. The identity table (migration 0045) outlives the row, and the
// fairness passes' COALESCE(mi.model_id, u.model_id) join resolves the old
// row to the re-materialized one.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// hasUserPrompt reports whether the consumed slice attributes exactly want
// prompts to user.
func hasUserPrompt(entries []store.FedConsumedEntry, user int64, want int64) bool {
	for _, e := range entries {
		if e.UserID == user {
			return e.Counts.Prompt == want
		}
	}
	return false
}

// TestReAttributionAfterRowDeath is THE PIN. Sequence: materialize a model
// with a UUID → write a usage row stamped with that UUID → hard-delete the
// model row (the identity table OUTLIVES it) → re-materialize with the SAME
// UUID (the identity re-links to the fresh row) → assert FedConsumedSlice
// attributes the OLD usage row to the consuming user.
//
// The three states make the mechanism self-documenting:
//
//  1. row lives      → attributed (baseline).
//  2. row dead       → billed-but-invisible: the identity still points at
//     the dead row, so COALESCE resolves to it and the INNER JOIN drops the
//     usage row. This is the #169 regression in the wild.
//  3. re-materialized → attributed again: the identity re-linked to the
//     fresh row, COALESCE resolves to it, the usage row is picked up.
//
// Before #169 (no identity table, join on u.model_id) state 3 would still
// be invisible — the usage row's model_id is the dead row — so this test is
// the regression pin.
func TestReAttributionAfterRowDeath(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	a := fedUser(t, d, "alice")
	uid := "3f1c2a6e-0000-4000-8000-000000000005"
	in := mat169Input("peer/alice/llama", uid)

	// Materialize the model (row X) and accept its price.
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var idX int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&idX); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, idX); err != nil {
		t.Fatal(err)
	}

	// State 1: the row lives — a usage row against it, stamped with the
	// identity, is attributed.
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: idX, ModelUID: uid, Prompt: 77})
	before, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUserPrompt(before, a, 77) {
		t.Fatalf("baseline: alice's 77 prompts not attributed while the model row lives: %+v", before)
	}

	// Row death: hard-delete the model row. The identity table OUTLIVES it
	// (no teardown sweeps it), though it still points at the dead X.
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, idX); err != nil {
		t.Fatal(err)
	}
	var gone int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity WHERE uid=?`, uid).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	if gone != 1 {
		t.Fatal("row death swept the identity table — it must OUTLIVE the row (#169)")
	}

	// State 2: billed-but-invisible. The identity still points at the dead
	// X, so COALESCE(mi.model_id, u.model_id) = X and the INNER JOIN drops
	// the usage row — the #169 regression.
	mid, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if hasUserPrompt(mid, a, 77) {
		t.Errorf("the usage row is attributed while the model row is dead — the identity should still point at the dead row X (state 2 must be invisible)")
	}

	// Re-materialize with the SAME UUID: a fresh row Y, and the identity
	// re-links to it.
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var idY int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&idY); err != nil {
		t.Fatal(err)
	}
	if idY == idX {
		t.Fatalf("re-materialization reused the dead row id %d — impossible after a hard delete", idX)
	}
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != idY {
		t.Fatalf("identity %q points at row %d, want the re-materialized row %d (the re-link)", uid, linked, idY)
	}

	// State 3 — THE PIN: the OLD usage row (model_id=X, dead) is now
	// attributed to alice through COALESCE(mi.model_id, u.model_id) = Y.
	after, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUserPrompt(after, a, 77) {
		t.Errorf("THE PIN FAILED: alice's 77 prompts (written before the row death) are not attributed after re-materialization — %+v", after)
	}
}

// TestReAttributionPre169RowFallsBackToModelID is the fallback half of the
// pin: a usage row with NO identity (model_uid NULL — a pre-#169 row, or a
// refused request) resolves through u.model_id exactly as today. While its
// model row lives it is attributed; the COALESCE never invents an identity
// for it.
func TestReAttributionPre169RowFallsBackToModelID(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	a := fedUser(t, d, "alice")

	// A pre-#169 materialized row: no identity (model_uid NULL).
	in := mat169Input("peer/alice/legacy", "")
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var idX int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&idX); err != nil {
		t.Fatal(err)
	}
	var uidNull bool
	if err := d.QueryRow(`SELECT model_uid IS NULL FROM models WHERE id=?`, idX).Scan(&uidNull); err != nil {
		t.Fatal(err)
	}
	if !uidNull {
		t.Fatal("a pre-#169 frame wrote an identity — model_uid must stay NULL")
	}

	// A usage row with no stamp (model_uid NULL): attributed via model_id.
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: idX, Prompt: 42})
	got, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUserPrompt(got, a, 42) {
		t.Errorf("a pre-#169 usage row (NULL model_uid) is not attributed via model_id: %+v", got)
	}
}

// TestTeardownDoesNotSweepIdentity is design test plan item 8: every
// teardown that deletes model rows leaves the durable model_identity table
// intact. This is the deliberate OPPOSITE of fed_price_accepted (#128),
// which DeleteConnSynthetic / DeleteLinkSynthetic / DeleteBackendCascade
// sweep because a freed NAME must not be inherited by a stranger — a UUID
// is not a name: a stranger origin mints its OWN UUID, so there is no
// inheritance path to close. The identity outlives the row so a
// re-materialization can re-link it and the usage rows stamped with it
// re-attribute (the mechanism TestReAttributionAfterRowDeath pins).
func TestTeardownDoesNotSweepIdentity(t *testing.T) {
	cases := []struct {
		name     string
		baseURL  string
		teardown func(t *testing.T, d *sql.DB, backendID int64)
	}{
		{
			name:    "DeleteBackendCascade",
			baseURL: store.PeerBackendURL(1),
			teardown: func(t *testing.T, d *sql.DB, backendID int64) {
				if err := store.DeleteBackendCascade(d, backendID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "PurgeSynthetic",
			baseURL: store.PeerBackendURL(2),
			teardown: func(t *testing.T, d *sql.DB, backendID int64) {
				if err := store.PurgeSynthetic(d); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "DeleteConnSynthetic",
			baseURL: store.HubBackendURL(7),
			teardown: func(t *testing.T, d *sql.DB, backendID int64) {
				if err := store.DeleteConnSynthetic(d, 7); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "DeleteLinkSynthetic",
			baseURL: store.PeerBackendURLLink(9),
			teardown: func(t *testing.T, d *sql.DB, backendID int64) {
				if err := store.DeleteLinkSynthetic(d, 9); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := migratedDB(t)
			b, err := store.EnsureSyntheticBackend(d, "fed", c.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			uid := "3f1c2a6e-0000-4000-8000-000000000008"
			if _, err := store.UpsertFedModelGated(d, b.ID, mat169Input("fed/alice/m", uid)); err != nil {
				t.Fatal(err)
			}
			// Sanity: the identity and the model row both exist before.
			var n int
			if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity WHERE uid=?`, uid).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Fatalf("identity not created: %d rows, want 1", n)
			}
			var modelsBefore int
			if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, b.ID).Scan(&modelsBefore); err != nil {
				t.Fatal(err)
			}
			if modelsBefore != 1 {
				t.Fatalf("model row not created: %d, want 1", modelsBefore)
			}

			c.teardown(t, d, b.ID)

			// The model row is gone...
			var modelsAfter int
			if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=?`, b.ID).Scan(&modelsAfter); err != nil {
				t.Fatal(err)
			}
			if modelsAfter != 0 {
				t.Errorf("%s left %d model rows, want 0 (the teardown should delete them)", c.name, modelsAfter)
			}
			// ...but the identity OUTLIVES it.
			if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity WHERE uid=?`, uid).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("%s swept the model_identity table (%d rows, want 1) — it must OUTLIVE the row (#169)", c.name, n)
			}
		})
	}
}
