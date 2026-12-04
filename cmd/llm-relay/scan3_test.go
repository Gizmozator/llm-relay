// Scan-3 (#137) pins for the shutdown-lifecycle fixes: the notice sweep's
// cancellation contract and the both-unset first-boot warning.
package main

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/config"
	"llm-relay/internal/db"
)

// noticesSweepLoop must check ctx BEFORE the sweep: the store call takes
// no context, so without the gate a cancelled loop still ran one pass —
// against a DB the deferred close may already be tearing down. A nil *sql.DB
// proves the sweep was never reached (any pass would panic).
func TestNoticesSweepLoopCtxGate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		noticesSweepLoop(ctx, nil, nil)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not return on a cancelled context")
	}
}

// Both admin vars unset on an empty DB is a supported boot, but it leaves
// no admin and no dashboard path to create one — the state must be visible
// in the log, not a silent no-op.
func TestBootstrapAdminEmptyBothWarns(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/boot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	if err := bootstrapAdmin(d, &config.Config{}); err != nil {
		t.Fatalf("both-unset must stay a supported boot: %v", err)
	}
	if !strings.Contains(buf.String(), "no admin account was created") {
		t.Errorf("both-unset first boot must warn, log was: %q", buf.String())
	}
}
