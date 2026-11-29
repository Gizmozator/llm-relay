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
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub}); err != nil {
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
// still doing hubPushData/SpokePublishSet reads or a Send when stop
// returns, and main closes the sql.DB the moment Close returns. pushAll
// holds pushMu for its whole run, so stop acquires it — when stop returns,
// the in-flight push's own failure handling has already run.
func TestCatalogCtlStopWaitsInFlightPush(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// Slow peer: the hub Send inside pushHubCatalog parks on the full data
	// lane, so the push is verifiably still in flight when stop() is called.
	conn := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	conn.out <- rawFrame{}
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 7}})
	defer mgr.hub.unregister(7, conn)

	pushDone := make(chan struct{})
	go func() { mgr.cats.pushAll(); close(pushDone) }()
	select {
	case <-pushDone:
		t.Fatal("catalog push finished before it could be observed in flight")
	case <-time.After(50 * time.Millisecond):
	}
	stopDone := make(chan struct{})
	go func() { mgr.cats.stop(); close(stopDone) }()
	// The push is parked in Send against a Conn that never drains; kill the
	// Conn so the send unwinds (this is what CloseAllAndWait does in prod).
	time.AfterFunc(150*time.Millisecond, func() { close(conn.closed) })
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("catalog stop() did not return after the Conn died")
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
