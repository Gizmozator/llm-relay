// Bcrypt-cost pinning (ticket #43). This test binary must NEVER lower
// auth.BcryptCost in an init(): these tests are the guard that production
// hashing stays at bcrypt.DefaultCost, so they read the declared default.
package auth_test

import (
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"llm-relay/internal/auth"
)

// embeddedCost parses the work factor out of a bcrypt hash ("$2a$CC$...").
func embeddedCost(t *testing.T, hash string) int {
	t.Helper()
	parts := strings.Split(hash, "$") // ["", "2a", "CC", salt+sum]
	if len(parts) != 4 {
		t.Fatalf("not a bcrypt hash: %q", hash)
	}
	c, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatalf("bad cost field in %q: %v", hash, err)
	}
	return c
}

// TestBcryptCostProductionDefault is the mutation guard for ticket #43: if
// the declared default of auth.BcryptCost ever moves off bcrypt.DefaultCost,
// this test fails. It pins both the variable and the cost actually embedded
// in a freshly produced hash, so the whole production path is covered, not
// just the declaration.
func TestBcryptCostProductionDefault(t *testing.T) {
	if auth.BcryptCost != bcrypt.DefaultCost {
		t.Fatalf("auth.BcryptCost = %d, want bcrypt.DefaultCost (%d): the production default must not change",
			auth.BcryptCost, bcrypt.DefaultCost)
	}
	h, err := auth.HashPassword("pin-the-production-cost")
	if err != nil {
		t.Fatal(err)
	}
	if got := embeddedCost(t, h); got != bcrypt.DefaultCost {
		t.Fatalf("HashPassword embedded cost = %d, want %d", got, bcrypt.DefaultCost)
	}
}

// TestHashPasswordUsesBcryptCost pins the wiring: HashPassword must honor
// BcryptCost — that is what lets test binaries hash at bcrypt.MinCost. The
// cost is restored via defer, so the pin above holds regardless of test
// order.
func TestHashPasswordUsesBcryptCost(t *testing.T) {
	old := auth.BcryptCost
	defer func() { auth.BcryptCost = old }()

	auth.BcryptCost = bcrypt.MinCost
	h, err := auth.HashPassword("wired-through-the-var")
	if err != nil {
		t.Fatal(err)
	}
	if got := embeddedCost(t, h); got != bcrypt.MinCost {
		t.Fatalf("HashPassword embedded cost = %d, want bcrypt.MinCost (%d): HashPassword must use BcryptCost",
			got, bcrypt.MinCost)
	}
}
