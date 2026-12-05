// Scan-3 hardening round (ticket #138), materializer: the peering link
// offline flip must take the same lock its online twin already takes.
package fed

import (
	"io"
	"log"
	"testing"
	"time"
)

// [scan-3 medium] linkOffline flipped the link's synthetic backend without
// the materializer lock (linkOnline took it): an unlocked disable could
// land AFTER a reconnected channel's linkOnline + frame re-enable and
// leave the link's rows disabled while it is up — the #37 rule
// setPeerOnline already enforces.
func TestLinkOfflineTakesMaterializerLock(t *testing.T) {
	mgr := NewManager(scanDB(t), &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	mgr.mat.mu.Lock()
	done := make(chan struct{})
	go func() { mgr.mat.linkOffline(1); close(done) }()
	select {
	case <-done:
		mgr.mat.mu.Unlock()
		t.Fatal("linkOffline ran without the materializer lock — it can interleave with a frame applier's re-enable")
	case <-time.After(150 * time.Millisecond):
	}
	mgr.mat.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("linkOffline never ran after the lock was released")
	}
}
