// Ticket #39 hardening tests: Manager.Close retires the peer-event worker
// and refuses post-Close Reloads; dialer stop() is safe on a never-started
// dialer; and a failed slug read fails the dial attempt instead of
// publishing an un-namespaced "" slug.
package fed

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func t39DB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/fed.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func t39Opts() Options {
	return Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour}
}

// Close must retire the peer-event worker (the goroutine used to range a
// never-closed channel forever, doing DB work past teardown).
func TestCloseStopsPeerEventWorker(t *testing.T) {
	m := NewManager(t39DB(t), &Options{Log: log.New(io.Discard, "", 0)})
	m.Close()
	select {
	case <-m.eventsDone:
	case <-time.After(5 * time.Second):
		t.Fatal("peer-event worker still running after Close (events never closed)")
	}
}

// A Reload landing after Close (admin PUT racing shutdown) must not start
// dialers nobody will ever stop: it returns an error and changes nothing.
func TestReloadAfterCloseFails(t *testing.T) {
	m := NewManager(t39DB(t), &Options{Log: log.New(io.Discard, "", 0)})
	m.Close()
	if err := m.Reload(); err == nil {
		t.Fatal("Reload after Close returned nil — post-Close dialers would be unstoppable")
	}
	// Close is idempotent (a second Close must not double-close events).
	m.Close()
}

// stop() on a dialer that was created but never started must return at
// once: <-d.done would wait for a run() that only a still-pending start()
// would ever launch (Reload's start loop vs. ConnStop race).
func TestStopNeverStartedDialer(t *testing.T) {
	d := newDialer(nil, store.HubConnection{ID: 1, HubURL: "https://relay.example.fi"},
		t39Opts(), nil)
	stopped := make(chan struct{})
	go func() { d.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop() blocked on a dialer whose run() never started")
	}
	// A start() after stop() must stay a no-op (nothing may dial).
	d.start()
	time.Sleep(100 * time.Millisecond)
	if d.started {
		t.Error("start() after stop() launched the loop")
	}
}

// A HubConnectionByID failure after the handshake must fail the attempt
// (redial re-reads) instead of publishing a "" slug that materializes
// un-namespaced rows until the next push. The test server deletes the
// connection row between hello and hello_ack, so the read deterministically
// finds nothing.
func TestDialOnceFailsWhenSlugUnreadable(t *testing.T) {
	d := t39DB(t)
	var rowID int64
	hold := make(chan struct{})
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		_ = store.DeleteHubConnection(d, rowID) // the blip: row gone at slug read
		ack, _ := Encode(&HelloAck{T: THelloAck, Proto: Protocol, Name: "hub", Version: "v"})
		_ = c.Write(ctx, websocket.MessageText, ack)
		<-hold // keep the socket up: the OLD code would Serve on this conn
	}))
	t.Cleanup(hub.Close)
	t.Cleanup(func() { close(hold) }) // runs before hub.Close (LIFO): no blocked handler
	pin := "sha256:" + hex.EncodeToString(sha256Hash(hub.Certificate().Raw))
	hc, err := store.CreateHubConnection(d, "h1", hub.URL, "fed-token", pin, true)
	if err != nil {
		t.Fatal(err)
	}
	rowID = hc.ID
	dialable, err := store.ListDialableHubConnections(d)
	if err != nil || len(dialable) != 1 {
		t.Fatalf("dialable rows: %v (%v)", dialable, err)
	}
	dialer := newDialer(d, dialable[0], t39Opts(), NewManager(d, &Options{Log: log.New(io.Discard, "", 0)}))
	defer dialer.cancel()

	res := make(chan error, 1)
	go func() { res <- dialer.dialOnce() }()
	select {
	case err := <-res:
		if err == nil {
			t.Fatal("dialOnce succeeded despite the unreadable slug row")
		}
	case <-time.After(10 * time.Second):
		t.Fatal(`dialOnce did not fail on the slug read (old code served on with slug="")`)
	}
}

func sha256Hash(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}
