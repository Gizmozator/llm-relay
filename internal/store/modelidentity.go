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

// modelIdentityForeign reports whether uid is ALREADY claimed by a row on a
// DIFFERENT backend (#171). That is the cross-origin hijack: model_identity.uid
// is a bare global primary key, so an unconditional upsert lets a peer that
// replays a victim origin's UUID re-point the victim's durable identity at its
// own row — and every COALESCE(mi.model_id, u.model_id) consumer (busyBuckets,
// FedConsumedSlice, the identity-keyed fairness folds) then attributes the
// victim's usage to the attacker.
//
// The UUID is observable, so this is not a theoretical peer: the hub relays
// each origin's catalog to every other spoke with ModelUID intact
// (internal/fed/catalog.go), which is exactly what makes the field worth
// carrying. A peer that learns a UUID must not be able to spend it.
//
// An identity whose row is GONE (model_id = 0) is NOT foreign: the JOIN drops
// it, so the claim is free. That is the legitimate re-link — the row died and
// the same origin re-materialized it (#169). It is also the one residual
// window: a dead identity can be claimed by a stranger, because nothing in the
// table records which origin owned it. Closing that needs the owning backend
// persisted alongside the uid; left open deliberately rather than guessed at,
// and noted on #171.
func modelIdentityForeign(q rowQuerier, uid string, backendID int64) (bool, error) {
	if uid == "" {
		return false, nil
	}
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM model_identity mi
		JOIN models m ON m.id = mi.model_id
		WHERE mi.uid=? AND m.backend_id<>?`, uid, backendID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// upsertFedModelIdentity is the FEDERATION ingest boundary for #169's
// identity: it records the frame's UUID only when that UUID is not already
// claimed by a row on another backend (#171). The frame's UUID is a peer's
// CLAIM, like every other field on a catalog frame — the modalities are
// sanitized (sanitizeFedModalities) and the bench speed is quarantined
// (MemberWeightInBounds) for the same reason, and so is this.
//
// A refused claim is SILENT, not an error: the row still materializes, it just
// keeps no durable identity, so it behaves exactly like a pre-#169 frame. That
// is the safe degradation — a lying peer loses identity stability for itself
// and cannot touch anyone else's.
//
// The bool verdict (#223) bounds where else the claim may surface: false means
// the UUID was REFUSED, and the caller must keep it out of the
// models.model_uid cache column as well. The cache column is what
// proxy.record stamps onto every usage row (ModelUID: m.ModelUID), so
// caching a refused claim re-opens through the stamp exactly the attribution
// theft the durable guard closes — every LEFT JOIN model_identity fold would
// resolve the claiming peer's traffic through the identity it targets. An
// empty uid is vacuously OK (nothing claimed, nothing to refuse) and writes
// nothing.
//
// The pairing is STRUCTURAL, not conventional (#223 ocr): a non-nil error is
// ALWAYS returned with false, so a verdict-first reader can never mistake a
// failed durable write for an accepted claim and cache a UUID the durable
// table does not hold. true is returned only when the row was recorded (or
// there was nothing to record).
//
// The local creation paths (store.go) do NOT go through here: they mint a
// fresh UUID from newModelUID, which cannot collide with a peer's claim.
func upsertFedModelIdentity(q dbExec, uid string, modelID, backendID int64) (bool, error) {
	if uid == "" {
		return true, nil
	}
	foreign, err := modelIdentityForeign(q, uid, backendID)
	if err != nil {
		return false, err
	}
	if foreign {
		return false, nil
	}
	if err := upsertModelIdentity(q, uid, modelID); err != nil {
		return false, err
	}
	return true, nil
}
