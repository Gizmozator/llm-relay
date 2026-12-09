package store

import (
	"os"
	"testing"

	"llm-relay/internal/testfixture"
)

// TestMain removes the shared migrated template directory (#220) after the
// suite so repeated runs do not leak it into the OS temp dir. Re-exec'd
// children and early-branch helpers never build the template, so Cleanup is
// a no-op there — the same pattern as internal/db's #207 seeded-template
// cleanup.
func TestMain(m *testing.M) {
	code := m.Run()
	testfixture.Cleanup()
	os.Exit(code)
}
