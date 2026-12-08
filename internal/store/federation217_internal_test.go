// #217 Part 2's atomicity pin: the door that refuses a transition to spoke
// must run INSIDE PutFederationSettings' settings transaction — after
// db.Begin(), before tx.Commit().
//
// Why a shape pin and not only behaviour: the observable outcome of a
// refused switch (settings untouched, no connection written) is identical
// whether the check reads the holdings inside the tx, before it, or after
// it — SQLite's rollback makes the intra-tx orderings indistinguishable,
// and a check hoisted above Begin races a concurrent membership write
// instead of judging the same snapshot the writes will. What IS
// observable — a refused switch leaving the stored role and the connection
// list untouched — is pinned behaviourally by
// TestPutFederationSettingsNonLocalRefusal; what this pin adds is the
// placement the behaviour cannot see: the gate call sits between Begin and
// Commit, judging the settings tx's own snapshot (the same rule
// hubconns.go's dbExec doc states for the #96 slug check).
//
// Same convention as TestFedServedBySourceQueryIsOrderedAndCapped (#185):
// goFuncBody strips comments, so prose quoting the call cannot satisfy the
// pin, and a rename that drops the call turns it red for everyone.
package store

import (
	"os"
	"strings"
	"testing"
)

func TestPutFederationSettingsNonLocalGatePlacement(t *testing.T) {
	src, err := os.ReadFile("federation.go")
	if err != nil {
		t.Fatal(err)
	}
	body := goFuncBody(t, string(src), "PutFederationSettings")
	iBegin := strings.Index(body, "db.Begin()")
	iGate := strings.Index(body, "assertSpokeMembershipLegal(tx)")
	iCommit := strings.Index(body, "tx.Commit()")
	if iBegin < 0 || iCommit < 0 {
		t.Fatalf("placement pin lost its landmarks: db.Begin()=%d, tx.Commit()=%d — the tx shape changed and this pin must be re-read, not relaxed", iBegin, iCommit)
	}
	if iGate < 0 {
		t.Fatalf("PutFederationSettings no longer calls assertSpokeMembershipLegal — #217's door " +
			"(refuse a switch to spoke while a local group holds a non-local member) is gone; " +
			"if it moved, the replacement must judge the SAME settings snapshot, inside the tx")
	}
	if !(iBegin < iGate && iGate < iCommit) {
		t.Errorf("the #217 gate sits outside the settings transaction (Begin=%d, gate=%d, Commit=%d): "+
			"a refused switch must judge the same snapshot the writes run on and must never have "+
			"written anything when it refuses", iBegin, iGate, iCommit)
	}
}
