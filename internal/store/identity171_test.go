// Ticket #171 — the ORIGIN boundary on #169's identity.
//
// #169 made a model's identity stable WITHIN an origin. It did not bound who
// may claim an identity, and model_identity.uid is a bare global primary key
// (migration 0045), so an unconditional upsert let a peer that replays a
// victim origin's UUID re-point the victim's durable identity at its own row.
// The UUID is observable — the hub relays each origin's catalog to every other
// spoke with ModelUID intact (internal/fed/catalog.go) — so this is a peer a
// real deployment can actually meet, not a theoretical one.
//
// The consequence is attribution theft: every COALESCE(mi.model_id,
// u.model_id) consumer (busyBuckets, FedConsumedSlice, the identity-keyed
// fairness folds) resolves the victim's usage through the attacker's row. And
// because the victim's next re-push re-points it back, the accounting
// FLIP-FLOPS rather than settling — which reads as flaky metering, not an
// attack.
//
// These pins assert the boundary in both directions: a foreign claim is
// refused SILENTLY (the row still materializes, it just keeps no durable
// identity), and the legitimate same-origin re-link still works.
package store_test

import (
	"context"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// TestForeignIdentityClaimIsRefused is THE PIN for #171. Sequence: a victim
// origin materializes a model carrying UUID U → an ATTACKER origin materializes
// a different model on its own backend claiming the SAME UUID U → assert the
// durable identity still points at the victim's row, that the attacker's row
// still materialized (the refusal is silent, not an error), and that the
// victim's usage is still attributed to the victim's consumer.
//
// Before #171 the identity re-pointed at the attacker's row and the last
// assertion failed: alice's prompts were billed against the attacker's model.
func TestForeignIdentityClaimIsRefused(t *testing.T) {
	d := migratedDB(t)
	victim, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	attacker, err := store.EnsureSyntheticBackend(d, "federation: peer 2", store.PeerBackendURL(2))
	if err != nil {
		t.Fatal(err)
	}
	a := fedUser(t, d, "alice")
	uid := "3f1c2a6e-0000-4000-8000-000000000006"

	// The victim origin owns the identity.
	vIn := mat169Input("peer/alice/llama", uid)
	if _, err := store.UpsertFedModelGated(d, victim.ID, vIn); err != nil {
		t.Fatal(err)
	}
	var idVictim int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
		victim.ID, vIn.Name).Scan(&idVictim); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, idVictim); err != nil {
		t.Fatal(err)
	}
	// Usage against the victim's row, stamped with the identity.
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: idVictim, ModelUID: uid, Prompt: 77})

	// The attacker claims the SAME UUID on its OWN backend, under a name of
	// its own. The resolve query is scoped WHERE backend_id=?, so the victim's
	// row never matches and this takes the INSERT arm — which is exactly where
	// the unconditional upsert used to re-point the identity.
	aIn := mat169Input("peer/evil/stolen", uid)
	if _, err := store.UpsertFedModelGated(d, attacker.ID, aIn); err != nil {
		t.Fatalf("a foreign claim must not error the materialization: %v", err)
	}
	var idAttack int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
		attacker.ID, aIn.Name).Scan(&idAttack); err != nil {
		t.Fatalf("the attacker's row must still materialize (silent refusal, not a rejection): %v", err)
	}
	if idAttack == idVictim {
		t.Fatalf("attacker row %d collides with the victim's — the test is not exercising two origins", idVictim)
	}

	// THE ASSERTION: the identity never moved.
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatalf("the victim's identity vanished: %v", err)
	}
	if linked != idVictim {
		t.Errorf("HIJACK: identity %q was re-pointed at row %d (the attacker's), want the victim's row %d",
			uid, linked, idVictim)
	}

	// And the attribution follows: alice's 77 prompts are still hers.
	after, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUserPrompt(after, a, 77) {
		t.Errorf("ATTRIBUTION STOLEN: alice's 77 prompts are no longer attributed to her after the foreign claim: %+v", after)
	}
}

// TestSameOriginReLinkStillWorks is the other half of the boundary: the guard
// must NOT break #169's legitimate re-link. A row dies (model_id = 0 in the
// identity table), the SAME origin re-materializes with the same UUID, and the
// identity re-links to the fresh row.
//
// The JOIN in modelIdentityForeign drops an identity whose row is gone, so a
// dead identity is not "foreign" and the claim is free. Without this the fix
// would have traded a hijack for a broken re-attribution.
func TestSameOriginReLinkStillWorks(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	uid := "3f1c2a6e-0000-4000-8000-000000000007"
	in := mat169Input("peer/alice/llama", uid)

	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var idX int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&idX); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, idX); err != nil {
		t.Fatal(err)
	}

	// Same origin, same UUID, fresh row: the identity must re-link.
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var idY int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&idY); err != nil {
		t.Fatal(err)
	}
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatalf("the re-link lost the identity: %v", err)
	}
	if linked != idY {
		t.Errorf("re-link broken: identity %q points at row %d, want the re-materialized row %d", uid, linked, idY)
	}
}

// TestUnclaimedIdentityIsClaimable covers the first-claim path on a second
// origin: a UUID no row owns yet is recorded against the claiming backend. This
// is what a genuine new origin looks like — it mints its OWN UUID (#169's
// per-origin rule), so there is nothing to refuse.
func TestUnclaimedIdentityIsClaimable(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: peer 2", store.PeerBackendURL(2))
	if err != nil {
		t.Fatal(err)
	}
	uid := "3f1c2a6e-0000-4000-8000-000000000008"
	in := mat169Input("peer/bob/mistral", uid)

	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`, b.ID, in.Name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatalf("a fresh origin's own UUID was not recorded: %v", err)
	}
	if linked != id {
		t.Errorf("fresh identity points at row %d, want %d", linked, id)
	}
}
