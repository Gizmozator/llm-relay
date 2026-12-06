// Manager.Close must stop the catalog push loop too (#51 review): it has
// the identical debounce + failure-retry design as noticesCtl, so a timer
// armed just before Close (CatalogChanged from the API, or the peer-event
// worker) would otherwise fire afterwards — a late pushAll reads the DB
// against the store main closes right after Close returns, and a failed
// push re-arms the loop past shutdown. Internal test: it pokes cc.* state.
package fed

import (
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestCatalogCtlStopCancelsArms(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	mgr.cats.changed() // arms the (hour-long) debounce
	mgr.cats.mu.Lock()
	armed := mgr.cats.timer != nil
	mgr.cats.mu.Unlock()
	if !armed {
		t.Fatal("changed() did not arm the timer")
	}
	mgr.Close() // must stop the loop (m.cats.stop)
	mgr.cats.mu.Lock()
	timerAfter := mgr.cats.timer
	mgr.cats.mu.Unlock()
	if timerAfter != nil {
		t.Fatal("Close left a pending catalog timer armed")
	}
	// And later arms are refused — changed() and the pushAll failure path
	// alike.
	mgr.cats.changed()
	mgr.cats.pushAll()
	mgr.cats.mu.Lock()
	after, stopped := mgr.cats.timer, mgr.cats.stopped
	mgr.cats.mu.Unlock()
	if after != nil || !stopped {
		t.Fatalf("changed()/pushAll after stop: timer=%v stopped=%v", after, stopped)
	}
}

// catalogCtl.stop() must also WAIT OUT a pushAll that already passed the
// stopped check (the R7 residual noticesCtl.stop closes): such a push is
// still doing hubPushData/SpokePublishReport reads or a Send when stop
// returns, and main closes the sql.DB the moment Close returns. pushAll
// holds pushMu for its whole run, so stop acquires it — when stop returns,
// the in-flight push's own failure handling has already run.
//
// The wait must be bounded by the send budget ALONE (review round 2):
// Close calls cats.stop() BEFORE hub.CloseAllAndWait, so while stop waits
// nothing kills the Conn — a slow-but-live peer (queue never drains, Conn
// healthy) may only be released by the send's own timer. No Conn-kill
// crutch here: the send must time out by itself.
func TestCatalogCtlStopWaitsInFlightPush(t *testing.T) {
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
	// Slow-but-live peer: the hub Send inside pushHubCatalog parks on the
	// full data lane and the queue NEVER drains (closed is never closed) —
	// only a send-side timer can free this push.
	conn := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	conn.out <- rawFrame{}
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 7}})
	defer mgr.hub.unregister(7, conn)
	mgr.cats.sendBudget = 300 * time.Millisecond // shrink: the wait must end on this timer

	pushDone := make(chan struct{})
	go func() { mgr.cats.pushAll(); close(pushDone) }()
	select {
	case <-pushDone:
		t.Fatal("catalog push finished before it could be observed in flight")
	case <-time.After(50 * time.Millisecond):
	}
	stopDone := make(chan struct{})
	go func() { mgr.cats.stop(); close(stopDone) }()
	select {
	case <-stopDone:
	case <-time.After(mgr.cats.sendBudget + 3*time.Second):
		t.Fatal("catalog stop() parked on a hub Send with no timer: the in-flight push never timed out")
	}
	// stop() returned ⇒ the in-flight push is over: rearmAfterFailure (the
	// last thing pushAll does inside pushMu) already recorded the streak.
	// Without the pushMu wait, stop returns at ~50ms and retry is still 0.
	mgr.cats.mu.Lock()
	retry := mgr.cats.retry
	mgr.cats.mu.Unlock()
	if retry == 0 {
		t.Fatal("catalog stop() returned while the in-flight push was still running")
	}
}

// Manager.Close must return within the send budget even when a catalog
// push is in flight to a slow-but-live peer (review round 2): Close stops
// the catalog loop BEFORE hub.CloseAllAndWait, so the stop-wait can only
// be freed by the in-flight send's own timer — an unbounded hub.Send parks
// stop() and Close never reaches the teardown that would free it.
func TestCatalogCtlCloseBoundedWithSlowPeer(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	conn := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	conn.out <- rawFrame{} // full: the peer never drains (slow-but-live)
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 7}})
	mgr.cats.sendBudget = 300 * time.Millisecond // shrink: Close's wait ends on this timer
	pushDone := make(chan struct{})
	go func() { mgr.cats.pushAll(); close(pushDone) }()
	select {
	case <-pushDone:
		t.Fatal("catalog push finished before it could be observed in flight")
	case <-time.After(50 * time.Millisecond):
	}
	// Drop the Conn from the registry so CloseAllAndWait never touches the
	// bare test Conn (nil ws — a harness artifact; the parked send holds
	// its own pointer and stays parked exactly as it would with the peer
	// still registered). If the push had NOT yet reached the send it would
	// now miss and finish — caught below, so the test cannot false-pass.
	mgr.hub.unregister(7, conn)
	select {
	case <-pushDone:
		t.Fatal("push missed instead of parking in the send — it was never in flight")
	case <-time.After(50 * time.Millisecond):
	}
	closeDone := make(chan struct{})
	go func() { mgr.Close(); close(closeDone) }()
	select {
	case <-closeDone:
	case <-time.After(mgr.cats.sendBudget + 3*time.Second):
		t.Fatal("Manager.Close hung: cats.stop() waited on a hub Send with no timer")
	}
	select {
	case <-pushDone:
	default:
		t.Fatal("Close returned before the in-flight push was waited out")
	}
}
