// The #47 exemption is ONE canonical predicate (serverOwnedFreeWhereB) that
// BOTH ledger views interpolate: FedUserTotals pass 4 (the fairness net the
// red limit gates on) and FedConsumedSlice (its consumed view). SQL lives
// in strings the compiler cannot compare, so a hand-copied variant would
// desynchronize the two views silently — TestFedUserTotalsServerOwnedExemption
// catches behavioral drift end-to-end, this pin catches the textual drift at
// the source: the raw predicate may exist exactly ONCE in the package (the
// const), and both query builders must reference the const by name.
package store

import (
	"os"
	"strings"
	"testing"
)

const serverOwnedFreeCanonical = `NOT (m.server_owned=1 AND b.base_url LIKE 'hub://%')`

func TestServerOwnedPredicateShared(t *testing.T) {
	mat, err := os.ReadFile("fedmaterialize.go")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := os.ReadFile("fedstats.go")
	if err != nil {
		t.Fatal(err)
	}

	// The canonical text is defined exactly once, as the const, in
	// fedmaterialize.go (next to syntheticWhereB — the package precedent
	// for a shared join predicate).
	if n := strings.Count(string(mat), serverOwnedFreeCanonical); n != 1 {
		t.Errorf("canonical predicate appears %d times in fedmaterialize.go, want 1 (the const definition)", n)
	}
	if !strings.Contains(string(mat), "const serverOwnedFreeWhereB = `"+serverOwnedFreeCanonical+"`") {
		t.Error("serverOwnedFreeWhereB const not found with the canonical text")
	}

	// fedstats.go carries NO inline copy of the predicate — both query
	// builders interpolate the const.
	if n := strings.Count(string(stats), "server_owned=1 AND b.base_url"); n != 0 {
		t.Errorf("fedstats.go contains %d inline copies of the exemption predicate, want 0 — interpolate serverOwnedFreeWhereB instead (the two ledger views must never drift)", n)
	}
	if n := strings.Count(string(stats), "serverOwnedFreeWhereB"); n < 2 {
		t.Errorf("fedstats.go references serverOwnedFreeWhereB %d times, want >= 2 (FedUserTotals pass 4 AND FedConsumedSlice)", n)
	}
}
