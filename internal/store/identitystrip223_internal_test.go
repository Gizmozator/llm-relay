// #223 ocr review — the contract pin for upsertFedModelIdentity's
// verdict/error pairing. Internal (package store) because the boundary
// function is package-private: the exported pins in identitystrip223_test.go
// exercise the STRIP behaviour end to end, while this one pins the function's
// own contract, which no exported surface can inject a failure into.
//
// The finding: the (bool, error) return coupled ambiguously — a failed
// upsertModelIdentity returned (true, err), so the verdict only had meaning
// when err == nil, and a future verdict-FIRST caller would read a failed
// durable write as an accepted claim and cache a UUID the durable table does
// not hold (the #223 leak, re-opened one layer down). The pairing is now
// STRUCTURAL: every non-nil error travels with false. This pin drives the
// failure for real — a BEFORE INSERT trigger on model_identity aborts the
// durable write while the #171 guard's COUNT query still succeeds, so the
// error lands exactly on upsertModelIdentity.
//
// The other three cases guard the neighbours of the contract: empty uid is
// vacuously accepted and writes nothing; an unclaimed uid is recorded
// (true, nil); a foreign claim is refused (false, NIL — a refusal is not a
// failure, and #171's silent-refusal semantics must not drift into the
// error channel).
package store

import (
	"testing"

	"llm-relay/internal/db"
)

func TestUpsertFedModelIdentityVerdictErrorPairing(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/identity-verdict-223.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	b1, err := EnsureSyntheticBackend(d, "federation: peer 1", PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	b2, err := EnsureSyntheticBackend(d, "federation: peer 2", PeerBackendURL(2))
	if err != nil {
		t.Fatal(err)
	}

	mat := func(name, uid string) FedModelInput {
		return FedModelInput{Name: name, UpstreamModel: "up",
			PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
			ContextLength: 1000, ModelUID: uid}
	}
	const (
		victimUID = "3f1c2a6e-0000-4000-8000-000000000226"
		ownUID    = "3f1c2a6e-0000-4000-8000-000000000229"
	)
	if _, err := UpsertFedModelGated(d, b1.ID, mat("peer/vic/m", victimUID)); err != nil {
		t.Fatal(err)
	}
	var idVictim int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
		b1.ID, "peer/vic/m").Scan(&idVictim); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertFedModelGated(d, b2.ID, mat("peer/bob/m", ownUID)); err != nil {
		t.Fatal(err)
	}
	var idBob int64
	if err := d.QueryRow(`SELECT id FROM models WHERE backend_id=? AND name=?`,
		b2.ID, "peer/bob/m").Scan(&idBob); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 2 {
		t.Fatalf("fixture: %d durable identity rows, want 2 (one per materialized row)", before)
	}

	// Empty uid: nothing claimed, nothing to refuse — vacuously accepted,
	// and NO write happens (the early return runs before any SQL).
	if ok, err := upsertFedModelIdentity(d, "", idBob, b2.ID); !ok || err != nil {
		t.Errorf("empty uid: got (%t, %v), want (true, nil) — a frame with no claim must not look refused", ok, err)
	}
	var afterEmpty int
	if err := d.QueryRow(`SELECT COUNT(*) FROM model_identity`).Scan(&afterEmpty); err != nil {
		t.Fatal(err)
	}
	if afterEmpty != before {
		t.Errorf("empty uid wrote a durable row: count %d, want %d", afterEmpty, before)
	}

	// Unclaimed uid: recorded on the caller's backend — (true, nil), the
	// only shape in which true may ever appear.
	const freshUID = "3f1c2a6e-0000-4000-8000-000000000227"
	if ok, err := upsertFedModelIdentity(d, freshUID, idBob, b2.ID); !ok || err != nil {
		t.Errorf("fresh claim: got (%t, %v), want (true, nil) — a legitimate first claim must read as accepted", ok, err)
	}

	// Foreign claim (#171): refused — (false, NIL). A refusal is not a
	// failure: the error channel stays reserved for real write failures, and
	// the durable table keeps the victim's hint untouched.
	if ok, err := upsertFedModelIdentity(d, victimUID, idBob+999, b2.ID); ok || err != nil {
		t.Errorf("foreign claim: got (%t, %v), want (false, nil) — refusal is silent, not an error", ok, err)
	}
	var linked int64
	if err := d.QueryRow(`SELECT model_id FROM model_identity WHERE uid=?`, victimUID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != idVictim {
		t.Errorf("foreign claim moved the identity: model_id = %d, want the victim's row %d", linked, idVictim)
	}

	// THE CONTRACT PIN: a failed durable write must never be mistaken for
	// acceptance. The trigger aborts every INSERT into model_identity while
	// the guard's COUNT query still succeeds, so the failure lands exactly
	// on upsertModelIdentity — the pair that used to be (true, err).
	if _, err := d.Exec(`CREATE TRIGGER pin_identity_fail BEFORE INSERT ON model_identity
		BEGIN SELECT RAISE(ABORT, 'pin: durable identity write refused'); END`); err != nil {
		t.Fatal(err)
	}
	const doomedUID = "3f1c2a6e-0000-4000-8000-000000000228"
	ok, err := upsertFedModelIdentity(d, doomedUID, idBob, b2.ID)
	if err == nil {
		t.Fatal("the trigger did not fail the durable write — this pin is testing nothing")
	}
	if ok {
		t.Errorf("VERDICT/ERROR MISPAIRING: a failed durable write returned verdict TRUE (%v) — "+
			"a verdict-first reader would cache a UUID the durable table never recorded", err)
	}
}
