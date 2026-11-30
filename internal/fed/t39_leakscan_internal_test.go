// Leak guard (ticket #39 ocr round): the fed manager lifecycle (peer-event
// worker, dialers, hub) must not leave goroutines behind.
package fed

import (
	"io"
	"log"
	"runtime"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestT39LeakScan(t *testing.T) {
	time.Sleep(300 * time.Millisecond) // let stragglers from package init die
	base := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		d, err := db.Open(t.TempDir() + "/fed.db")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(d); err != nil {
			t.Fatal(err)
		}
		if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
			t.Fatal(err)
		}
		m := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
			PingInterval: time.Hour, PongTimeout: time.Hour})
		if err := m.Reload(); err != nil {
			t.Fatal(err)
		}
		m.Close()
		_ = d.Close() // close inside the loop: pool goroutines are not the leak target
	}
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > base+2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base+2 {
		buf := make([]byte, 1<<16)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutine leak: baseline %d, after 5 manager lifecycles %d\n%s", base, n, buf)
	}
}
