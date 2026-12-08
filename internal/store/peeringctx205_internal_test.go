// #205: the /v1 serve gate runs on the caller's ctx — and a cancellation must
// never be mistaken for a policy verdict.
//
// PeerLinkSharesModel answers with a bool, and only one of its two answers
// authorizes anything: (false, nil) means "this link may not use this model",
// which the proxy serves as a 403. A read that reported a hung-up caller that
// way would hand the peer the same envelope the operator's own revocation
// produces, and the disconnect would be recorded as a denial nobody made. So
// the pin is not merely "it returns an error" — the fixture shares the model
// for real (the control below proves it), so the cancelled case cannot fall
// back on the honest answer and must come back with the ctx error.
//
// The other half of the property — the read is cancellable while it is QUEUED
// for a connection, not merely pre-checked — is pinned by #187's runtime pin
// (TestFedStatsReadsCancelWhileQueuedForAConnection), which this function is
// now a member of.
//
// Fail-first: revert PeerLinkSharesModel to a bare db.QueryRow and the
// cancelled case answers (true, nil) — the query runs to completion for a
// caller that is already gone — so this test dies on the wrong answer, not on
// a timeout.
package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"llm-relay/internal/db"
)

// sharedLinkFixture builds a link with one LOCAL model on its share list and
// returns the pool plus (linkID, modelID). The share is real, so "not shared"
// is a wrong answer for any input that is not a genuine denial.
func sharedLinkFixture(t *testing.T) (*sql.DB, int64, int64) {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/peeringctx205.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := PutFederationSettings(d, FederationSettings{Role: FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := CreatePeerLink(d, "to-b", "https://relay-b.example", "hp-partnertoken", PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	be, err := CreateBackend(d, "engine-a", "http://engine.example:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := CreateModel(d, be.ID, "alpha", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetPeerLinkShare(d, link.ID, []int64{m.ID}, nil); err != nil {
		t.Fatal(err)
	}
	return d, link.ID, m.ID
}

func TestPeerLinkSharesModelCancelIsNotADenial(t *testing.T) {
	d, linkID, modelID := sharedLinkFixture(t)

	// Control: the row IS shared with this link. Without it, the cancelled
	// cases below could pass on a fixture that simply never shared anything.
	ok, err := PeerLinkSharesModel(context.Background(), d, linkID, modelID)
	if err != nil || !ok {
		t.Fatalf("control (live ctx, shared model) = %v/%v, want true/nil", ok, err)
	}

	t.Run("cancelled before the call", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ok, err := PeerLinkSharesModel(ctx, d, linkID, modelID)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled: a caller that hung up must not get a "+
				"nil error, because (false, nil) is the denial answer (#205)", err)
		}
		if ok {
			t.Error("a cancelled ctx reported the model shared: the read never ran, so it " +
				"cannot know that (#205)")
		}
	})

	// An expired deadline is the same class of fact as a cancel: the caller is
	// gone. It must not arrive as sql.ErrNoRows dressed up as "not shared".
	t.Run("deadline already passed", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
		defer cancel()
		ok, err := PeerLinkSharesModel(ctx, d, linkID, modelID)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded, not a denial (#205)", err)
		}
		if ok {
			t.Error("a cancelled ctx reported the model shared (#205)")
		}
	})
}
