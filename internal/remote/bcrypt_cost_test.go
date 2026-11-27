// Test-only bcrypt cost (ticket #43): hash at bcrypt.MinCost (4) for this
// whole test binary instead of the production cost — remote-backend tests
// seed users to issue keys over the connector.
//
// This is a _test.go file, so it never compiles into the production binary:
// production always hashes at bcrypt.DefaultCost, pinned by
// TestBcryptCostProductionDefault in internal/auth. init() runs before any
// test or helper in this binary calls auth.HashPassword.
package remote_test

import (
	"golang.org/x/crypto/bcrypt"

	"llm-relay/internal/auth"
)

func init() { auth.BcryptCost = bcrypt.MinCost }
