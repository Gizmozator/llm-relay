// Stable model identity (#169): a UUID v4 minted at the ORIGIN — the box
// that owns the model row — at the moment the model is first created or
// synced there, carried on every federation frame about the model, and
// stamped onto every usage row written against it. The identity survives
// what the canonical name cannot: a slug/owner/uniquify rename, a prune, a
// role change, a hard delete. It does NOT survive a provider renaming its
// upstream model (the origin mints a fresh UUID for the new upstream id —
// a provider rename IS a new model, by owner decision), and a locally
// deleted-and-resynced model gets a FRESH UUID (it does not re-link:
// keying the identity on (backend_id, upstream_model) would be exactly the
// rename-fragile key this ticket exists to remove).
//
// Two stores, deliberately different lifetimes:
//
//   - model_identity (migration 0045) is the DURABLE truth. It is never
//     swept by any teardown — the opposite of fed_price_accepted (#128),
//     which teardown sweeps because a freed NAME must not be inherited by
//     a stranger. A UUID is not a name: a stranger origin mints its OWN
//     UUID, so there is no inheritance path to close.
//   - models.model_uid is the hot-path CACHE of the identity (the usage
//     writer resolves a model to *store.Model on every request; reading
//     the UUID off the row avoids a second query). It dies with the row.
//
// Per-origin on purpose: two peers advertising the same logical model get
// DIFFERENT UUIDs — the UUID identifies the origin model, not the logical
// model. That is what disambiguates #168's name collision ("same model
// re-advertised" = same UUID; "different model that happens to share a
// name" = different UUID).
package store

import (
	"github.com/google/uuid"
)

// newModelUID mints one fresh UUID v4 for a model identity. Every call is
// a NEW identity — there is no derivation from (backend, upstream_model) or
// from the name, because both are mutable and a derivation would re-link
// rows the design deliberately keeps separate (a provider rename, a local
// re-sync).
func newModelUID() (string, error) {
	u, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// upsertModelIdentity records (or refreshes) one identity in the durable
// table: the UUID is the key, modelID the current best-effort local row.
// ON CONFLICT refreshes the hint — a re-materialization after a row death
// re-links the identity to the new row, which is what lets the usage rows
// stamped with the UUID re-attribute through the fairness passes'
// COALESCE(mi.model_id, u.model_id) join. An empty uid is a no-op: a
// frame from a pre-#169 peer carries no identity, and a row materialized
// from it keeps model_uid NULL (today's behaviour, byte for byte).
//
// Runs on the caller's executor so the identity write commits as ONE fact
// with the row write it describes (the materializer's tx, the creation
// tx). Never called from a teardown: the table outlives the row.
func upsertModelIdentity(q dbExec, uid string, modelID int64) error {
	if uid == "" {
		return nil
	}
	_, err := q.Exec(`INSERT INTO model_identity(uid, model_id, created_at)
		VALUES(?,?,strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(uid) DO UPDATE SET model_id=excluded.model_id`,
		uid, modelID)
	return err
}
