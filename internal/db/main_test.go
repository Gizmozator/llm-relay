package db

import (
	"os"
	"testing"
)

// TestMain removes the shared seeded #207 template (#220) after the suite so
// repeated runs do not leak the ~100 MiB fixture into the OS temp dir. The
// crash-helper child re-exec of this binary never builds the template (it
// takes the WT207_CRASH_HELPER branch), so its cleanup is a no-op.
func TestMain(m *testing.M) {
	code := m.Run()
	cleanupSeeded207()
	os.Exit(code)
}
