// Scan-3 hardening round (ticket #138), notices loop: shutdown must not
// wait out every wedged peer's send budget one by one.
package fed

import (
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// [scan-3 medium] noticesCtl.stop() waits pushMu out; without a per-
// iteration stopped re-check the wait is the SUM of every remaining peer's
// send budget (N wedged peers ≈ N×sendBudget of Manager.Close stall). With
// the re-check the loop abandons the remaining destinations after the send
// already in flight, bounding stop() to ~one budget.
func TestNoticesStopBoundsWedgedPeerLoop(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// Three wedged peers: bare Conns whose data lane is full and never
	// drained (no writer goroutine exists).
	for id := int64(1); id <= 3; id++ {
		conn := &Conn{out: make(chan rawFrame, 1), ctrl: make(chan rawFrame, 4),
			closed: make(chan struct{}), opts: Options{Log: log.New(io.Discard, "", 0)}}
		conn.out <- rawFrame{}
		mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: id}})
		defer mgr.hub.unregister(id, conn)
	}
	if _, _, err := store.CreateNotice(d, "push me", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	const budget = 250 * time.Millisecond
	mgr.notifs.sendBudget = budget
	pushDone := make(chan struct{})
	go func() { mgr.notifs.pushAll(); close(pushDone) }()
	time.Sleep(50 * time.Millisecond) // let the first send park in SendTimeout
	start := time.Now()
	mgr.notifs.stop()
	elapsed := time.Since(start)
	<-pushDone
	// With the fix: stop waits out the ONE send already in flight (~budget).
	// Without it: stop waits for all three wedged peers (~3×budget, and the
	// first send is already ~50 ms in).
	if elapsed > 2*budget {
		t.Fatalf("stop() waited %v for the wedged push loop — the per-iteration stopped re-check is missing (want <= %v)", elapsed, 2*budget)
	}
}
