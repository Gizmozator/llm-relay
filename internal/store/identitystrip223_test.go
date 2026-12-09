// Ticket #223 — the refused claim must strip the CACHE column too.
//
// #171 made a foreign UUID claim refuse SILENTLY in the durable table:
// upsertFedModelIdentity keeps model_identity untouched when the UUID is
// already owned by a row on another backend. But the promise in that
// refusal — "it behaves exactly like a pre-#169 frame" — only held for the
// durable table. Both materialize arms wrote the frame's UUID into the
// models.model_uid CACHE column unconditionally (the INSERT arm's
// nullable(in.ModelUID), the three UPDATE arms'
// model_uid=COALESCE(?, model_uid)), and proxy.record stamps every usage
// row with the cache column value (ModelUID: m.ModelUID).
//
// So a peer that replays a victim origin's UUID — observable, the hub
// relays catalogs with ModelUID intact — materialized a row that CACHED the
// victim's uid, and every identity-keyed fold (LEFT JOIN model_identity mi
// ON mi.uid = u.model_uid + COALESCE(mi.model_id, u.model_id): BusyByModel,
// FedConsumedSlice, the fairness passes) then resolved the ATTACKER's
// consumption through the VICTIM's row: the victim model's busy bucket,
// served-owner credit and fairness accounting inflated. This is the inverse
// of the theft #171 closed, through the one column its fix did not cover.
//
// The pins below assert the write is verdict-aware in BOTH arms: a refused
// claim never lands in the cache column — a born row carries NULL, an
// existing row keeps whatever identity it legitimately had — so no usage row
// stamped from it can resolve through anyone else's identity.
package store_test

import (
	"context"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// TestRefusedClaimStripsCacheColumn is THE PIN for #223 (the INSERT arm).
// Sequence: a victim origin materializes a model carrying UUID V (and a
// wire alias) → an ATTACKER origin materializes its OWN model on its own
// backend replaying the SAME UUID V and co-opting the same wire alias →
// record traffic through the attacker's row exactly the way proxy.record
// does (stamp = the row's exposed cache value) → assert:
//
//	(a) the attacker row's models.model_uid is NULL/empty — the refused
//	    claim never reaches the cache column,
//	(b) no usage row besides the victim's own legitimate one carries the
//	    claimed UUID, and the durable table still points at the victim
//	    (#171's boundary holds underneath),
//	(c) the identity-keyed folds attribute the attacker's busy time to the
//	    ATTACKER's model name, never the victim's — and the victim's own
//	    consumption accounting is unchanged.
//
// Before #223 the INSERT arm cached the claimed UUID: (a) found the
// victim's uid on the attacker's row, (b) found the stamped usage row
// carrying it, and (c) folded the attacker's 1500 ms under the VICTIM's
// model name (the alias cooption resolves through mi to the victim's row,
// whose alias matches the requested wire name).
func TestRefusedClaimStripsCacheColumn(t *testing.T) {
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
	const uid = "3f1c2a6e-0000-4000-8000-000000000223"

	// The victim origin owns the identity. It also carries a wire alias —
	// the attacker below co-opts the SAME alias on its own backend (legal:
	// models_alias_uq is unique per BACKEND), which is what makes the busy
	// fold's alias fold resolve the attacker's traffic through the victim's
	// row when the cache column leaks.
	vIn := mat169Input("peer/alice/llama", uid)
	vIn.Alias = "shared-wire"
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
	// The victim's legitimate usage, stamped with its own identity (no busy
	// span: LatencyMS 0 keeps the busy buckets purely about the attacker).
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: idVictim, ModelUID: uid,
		ModelRequ: "peer/alice/llama", Prompt: 77})

	// The attacker replays the victim's UUID on its OWN backend, under a
	// name of its own, co-opting the victim's wire alias. The resolve query
	// is scoped WHERE backend_id=?, so the victim's row never matches and
	// this takes the INSERT arm — where the unconditional nullable(in.ModelUID)
	// used to cache the claimed UUID next to the (correctly) refused identity.
	aIn := mat169Input("peer/evil/stolen", uid)
	aIn.Alias = "shared-wire"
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

	// (a) THE CACHE COLUMN: a refused claim must never be cached. The
	// production reader (proxy.record's source of the stamp) must expose
	// no identity for the attacker's row.
	mAttack, err := store.ModelByID(d, idAttack)
	if err != nil {
		t.Fatal(err)
	}
	if mAttack.ModelUID != "" {
		t.Errorf("CACHE LEAK: the refused claim %q was written into the attacker row's models.model_uid — "+
			"every usage row stamped from it resolves through the victim's identity", mAttack.ModelUID)
	}
	// And #171's durable boundary still holds underneath: the identity
	// never moved off the victim's row.
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, uid).Scan(&linked); err != nil {
		t.Fatalf("the victim's identity vanished: %v", err)
	}
	if linked != idVictim {
		t.Errorf("HIJACK: identity %q was re-pointed at row %d (the attacker's), want the victim's row %d",
			uid, linked, idVictim)
	}

	// (b) Record traffic through the attacker's row EXACTLY the way
	// proxy.record does: the stamp is the resolved model's exposed ModelUID
	// — whatever the cache column holds. Pre-fix that is the victim's uid;
	// post-fix it is "".
	stamp := mAttack.ModelUID
	insertFed(t, d, &store.UsageEvent{UserID: a, ModelID: idAttack, ModelUID: stamp,
		ModelRequ: "shared-wire", Prompt: 500, LatencyMS: 1500})

	var stolen int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE model_uid=? AND model_id<>?`,
		uid, idVictim).Scan(&stolen); err != nil {
		t.Fatal(err)
	}
	if stolen != 0 {
		t.Errorf("ATTRIBUTION STOLEN: %d usage row(s) besides the victim's own carry the claimed UUID %q", stolen, uid)
	}

	// (c) THE FOLDS: the attacker's busy time must land under the ATTACKER's
	// model name. Pre-fix the stamp resolves through mi to the victim's row,
	// whose alias ("shared-wire") matches the requested wire name, so the
	// fold buckets the attacker's 1500 ms under "peer/alice/llama".
	busy, err := store.BusyByModel(context.Background(), d, &store.UsageFilter{AllUsers: true}, time.Now(), 5)
	if err != nil {
		t.Fatal(err)
	}
	totals := map[string]int64{}
	for _, b := range busy {
		var s int64
		for _, v := range b.Values {
			s += v
		}
		totals[b.Model] = s
	}
	if totals["peer/alice/llama"] != 0 {
		t.Errorf("ATTRIBUTION STOLEN: the victim's model name carries %d ms of busy time — "+
			"the attacker's traffic resolved through the victim's identity: %+v", totals["peer/alice/llama"], totals)
	}
	if totals["peer/evil/stolen"] <= 0 {
		t.Errorf("the attacker's busy time is not attributed to the attacker's own model: %+v", totals)
	}

	// And the victim's consumer accounting is untouched: alice is billed for
	// both rows exactly (77 legitimate + 500 attacker) — the user-level fold
	// is stable across the boundary.
	after, err := store.FedConsumedSlice(context.Background(), d, ago(30*24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUserPrompt(after, a, 577) {
		t.Errorf("the consumed ledger moved: want alice at 577 prompts, got %+v", after)
	}
}

// TestRefusedClaimKeepsOwnIdentityOnRepush is the UPDATE-arm half of #223:
// a row that ALREADY carries a legitimately claimed identity must keep it
// when a later frame replays a FOREIGN UUID at it through the name arm.
// Pre-fix all three UPDATE arms wrote model_uid=COALESCE(?, model_uid)
// with the frame's claimed UUID, so the refused replay CLOBBERED the row's
// own identity — an attacker could not only stamp through a victim's
// identity but also erase a row's real one, permanently costing it
// identity-keyed attribution.
//
// The three sub-tests walk the three UPDATE arms, because the fix has to
// cover every one of them:
//
//   - plain-repush: accepted row, equal prices → the clear arm.
//   - change-gate:  accepted row, different prices → the #59 gate arm.
//   - birth-gate:   never-accepted (birth-gated) row, equal prices →
//     the routine re-push arm (the #124 birth-gate exception).
//
// Each asserts the row keeps its OWN uid W through the refused replay, and
// that neither durable identity moved (#171 still holds underneath).
func TestRefusedClaimKeepsOwnIdentityOnRepush(t *testing.T) {
	cases := []struct {
		name      string
		reprice   bool // frame 2 changes a price → the change-gate arm
		birthGate bool // frame 1 stays unaccepted → the birth-gated re-push arm
	}{
		{name: "plain-repush"},
		{name: "change-gate", reprice: true},
		{name: "birth-gate", birthGate: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := migratedDB(t)
			victim, err := store.EnsureSyntheticBackend(d, "federation: peer 1", store.PeerBackendURL(1))
			if err != nil {
				t.Fatal(err)
			}
			bob, err := store.EnsureSyntheticBackend(d, "federation: peer 3", store.PeerBackendURL(3))
			if err != nil {
				t.Fatal(err)
			}
			const (
				victimUID = "3f1c2a6e-0000-4000-8000-000000000224"
				ownUID    = "3f1c2a6e-0000-4000-8000-000000000225"
			)

			// The victim owns victimUID on its own backend.
			vIn := mat169Input("peer/vic/model", victimUID)
			if _, err := store.UpsertFedModelGated(d, victim.ID, vIn); err != nil {
				t.Fatal(err)
			}
			var idVictim int64
			if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
				victim.ID, vIn.Name).Scan(&idVictim); err != nil {
				t.Fatal(err)
			}
			// Bob's row, born with its OWN legitimately claimed identity.
			wIn := mat169Input("peer/bob/model", ownUID)
			if _, err := store.UpsertFedModelGated(d, bob.ID, wIn); err != nil {
				t.Fatal(err)
			}
			var idBob int64
			if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
				bob.ID, wIn.Name).Scan(&idBob); err != nil {
				t.Fatal(err)
			}
			if !c.birthGate {
				if _, err := store.AcceptFedModelPrice(d, idBob); err != nil {
					t.Fatal(err)
				}
			}

			// The replay: Bob's backend, the SAME canonical name (so the
			// resolve query matches the existing row through the NAME arm —
			// the UUID arm cannot match, the row's cache holds ownUID), but
			// the VICTIM's foreign UUID.
			replay := mat169Input("peer/bob/model", victimUID)
			if c.reprice {
				replay.PriceIn = wIn.PriceIn + 1
			}
			if _, err := store.UpsertFedModelGated(d, bob.ID, replay); err != nil {
				t.Fatalf("a foreign claim must not error the materialization: %v", err)
			}

			// THE ASSERTION: the row's own identity survived the refused
			// replay — cache column AND durable table.
			mBob, err := store.ModelByID(d, idBob)
			if err != nil {
				t.Fatal(err)
			}
			if mBob.ModelUID != ownUID {
				t.Errorf("IDENTITY CLOBBERED: the refused foreign claim overwrote the row's own cache identity — "+
					"model_uid = %q, want %q", mBob.ModelUID, ownUID)
			}
			var linked int64
			if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, ownUID).Scan(&linked); err != nil {
				t.Fatalf("the row's own identity vanished: %v", err)
			}
			if linked != idBob {
				t.Errorf("own identity %q points at row %d, want %d", ownUID, linked, idBob)
			}
			var vLinked int64
			if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, victimUID).Scan(&vLinked); err != nil {
				t.Fatalf("the victim's identity vanished: %v", err)
			}
			if vLinked != idVictim {
				t.Errorf("HIJACK: victim identity %q points at row %d, want the victim's row %d",
					victimUID, vLinked, idVictim)
			}
		})
	}
}
