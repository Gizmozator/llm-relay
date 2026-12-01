// versionWarnEnabled failure logging (night scan): a persistent
// settings-read failure used to log on EVERY /api/version request (the
// dashboard polls it) — unbounded spam. The failure is now logged once per
// process; the value semantics (read failure keeps the warning enabled)
// are unchanged.
package api

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"llm-relay/internal/db"
)

func TestVersionWarnReadFailureLoggedOnce(t *testing.T) {
	// The guard is process-wide; reset it for this test (other tests in
	// the package may or may not have consumed it depending on order).
	versionWarnReadFailureLogged.Store(false)
	t.Cleanup(func() { versionWarnReadFailureLogged.Store(false) })

	// An unmigrated DB: every GetSetting fails ("no such table") — the
	// persistent-failure shape the once-guard exists for.
	d, err := db.Open(t.TempDir() + "/unmigrated.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	for i := 0; i < 3; i++ {
		if !versionWarnEnabled(d) {
			t.Fatalf("call %d: read failure must keep the warning enabled", i+1)
		}
	}
	if n := strings.Count(buf.String(), "version_warn setting read failed"); n != 1 {
		t.Errorf("read failure logged %d times, want exactly 1 per process (got: %q)", n, buf.String())
	}
}
