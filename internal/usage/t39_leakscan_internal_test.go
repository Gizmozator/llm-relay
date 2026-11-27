// Leak guard (ticket #39 ocr round): the recorder writer goroutine must
// exit on every Close path — clean drain and abandoned drain.
package usage

import (
	"runtime"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestT39RecorderLeakScan(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/usage.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	time.Sleep(300 * time.Millisecond)
	base := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		r := NewRecorder(d)
		r.Start()
		r.Submit(&store.UsageEvent{UserID: 1})
		r.Close(2 * time.Second)
	}
	// Abandoned-drain path too: fill the buffer, never let it drain.
	d2, err := db.Open(t.TempDir() + "/usage2.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d2); err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	d2.SetMaxOpenConns(1)
	tx, err := d2.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	old := abandonGrace
	abandonGrace = 50 * time.Millisecond
	defer func() { abandonGrace = old }()
	for i := 0; i < 3; i++ {
		r := NewRecorder(d2)
		r.Start()
		r.Submit(&store.UsageEvent{UserID: 1})
		time.Sleep(30 * time.Millisecond)
		r.Submit(&store.UsageEvent{UserID: 2})
		r.Close(30 * time.Millisecond)
	}
	_ = tx.Rollback()
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > base+2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base+2 {
		buf := make([]byte, 1<<16)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutine leak: baseline %d, after recorder lifecycles %d\n%s", base, n, buf)
	}
}
