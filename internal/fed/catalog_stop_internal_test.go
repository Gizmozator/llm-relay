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
