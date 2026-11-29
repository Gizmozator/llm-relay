// The #47 exemption is ONE canonical fold: the positive server-owned claim
// (serverOwnedWhereB) and its negation (serverOwnedFreeWhereB = NOT of it),
// composed so the two halves cannot drift. Every view interpolates the
// consts: FedUserTotals pass 4 (the fairness net the red limit gates on)
// and FedConsumedSlice (its consumed view) use the exemption; the fairness
// Local column (#56) reads the positive set — the consumption the ledger
// stays silent about. SQL lives in strings the compiler cannot compare, so a
// hand-copied variant would desynchronize the views silently —
// TestFedUserTotalsServerOwnedExemption catches behavioral drift
// end-to-end, this pin catches the textual drift at the source: the raw
// predicate may exist exactly ONCE in the package (the positive const), the
// exemption must be composed from it, and every query builder must
// reference the consts by name.
package store

import (
	"os"
	"strings"
	"testing"
)

const serverOwnedPositive = `m.server_owned=1 AND b.base_url LIKE 'hub://%'`
const serverOwnedFreeCanonical = `NOT (` + serverOwnedPositive + `)`

func TestServerOwnedPredicateShared(t *testing.T) {
	mat, err := os.ReadFile("fedmaterialize.go")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := os.ReadFile("fedstats.go")
	if err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile("fedserverowned.go")
	if err != nil {
		t.Fatal(err)
	}

	// The positive predicate is defined exactly once, as the const, in
	// fedmaterialize.go (next to syntheticWhereB — the package precedent
	// for a shared join predicate), and the exemption is COMPOSED from it —
	// the raw negated text may not appear as a literal any more.
	if n := strings.Count(string(mat), serverOwnedPositive); n != 1 {
		t.Errorf("positive predicate appears %d times in fedmaterialize.go, want 1 (the const definition)", n)
	}
	if !strings.Contains(string(mat), "const serverOwnedWhereB = `"+serverOwnedPositive+"`") {
		t.Error("serverOwnedWhereB const not found with the canonical text")
	}
	if !strings.Contains(string(mat), "const serverOwnedFreeWhereB = `NOT (` + serverOwnedWhereB + `)`") {
		t.Error("serverOwnedFreeWhereB must be composed as NOT(serverOwnedWhereB), not hand-copied")
	}
	if n := strings.Count(string(mat), serverOwnedFreeCanonical); n != 0 {
		t.Errorf("negated predicate appears %d times in fedmaterialize.go, want 0 — compose it from serverOwnedWhereB", n)
	}

	// fedstats.go carries NO inline copy of the predicate — both query
	// builders interpolate the const.
	if n := strings.Count(string(stats), serverOwnedPositive); n != 0 {
		t.Errorf("fedstats.go contains %d inline copies of the exemption predicate, want 0 — interpolate serverOwnedFreeWhereB instead (the two ledger views must never drift)", n)
	}
	if n := strings.Count(string(stats), "serverOwnedFreeWhereB"); n < 2 {
		t.Errorf("fedstats.go references serverOwnedFreeWhereB %d times, want >= 2 (FedUserTotals pass 4 AND FedConsumedSlice)", n)
	}

	// The Local column reads the POSITIVE set by const name too — the
	// column must show exactly what the ledger exempts (#56).
	if n := strings.Count(string(local), serverOwnedPositive); n != 0 {
		t.Errorf("fedserverowned.go contains %d inline copies of the server-owned predicate, want 0 — interpolate serverOwnedWhereB (the Local column must mirror the ledger exemption exactly)", n)
	}
	if n := strings.Count(string(local), "serverOwnedWhereB"); n < 1 {
		t.Errorf("fedserverowned.go references serverOwnedWhereB %d times, want >= 1 (the spoke Local rollup)", n)
	}
}
