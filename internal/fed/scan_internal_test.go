// Internal (package fed) regression tests for the whole-repo scan fix
// round: endpoint matching against query-suffixed paths, CloseAllAndWait's
// quiesce guarantee, and the hub-side canonical-name uniquifier's
// intra-frame bookkeeping.
package fed

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/db"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// waitTimeout mirrors fedWaitTimeout (wait_test.go, package fed_test):
// internal tests cannot see that constant, so the value is kept in lockstep
// here. Same rule: bounds only eventually-converges waits.
const waitTimeout = 20 * time.Second

// wsPair is a live (server, client) websocket pair on a throwaway listener.
func wsPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		accepted <- c
		<-release
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	dctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	client, _, err := websocket.Dial(dctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseNow() })
	return <-accepted, client
}

// The serve gate is HasPrefix "/v1/", so a sender-controlled path like
// "/v1/chat/completions?x=1" IS served — the endpoint map must strip the
// query and match, or meterTransit silently skips the fairness rows.
func TestFedEndpointForStripsQuery(t *testing.T) {
	cases := map[string]string{
		"/v1/chat/completions":      proxy.EpChat,
		"/v1/chat/completions?x=1":  proxy.EpChat,
		"/v1/chat/completions#frag": proxy.EpChat, // mux routes on path, fragment parked
		"/v1/messages?a=b&c=2":      proxy.EpMessages,
		"/v1/messages?a=1#frag":     proxy.EpMessages,
		"/v1/completions?":          proxy.EpCompletions,
		"/v1/embeddings":            proxy.EpEmbeddings,
		"/v1/responses":             proxy.EpResponses,
		"/v1/responses?x=1":         proxy.EpResponses, // #125
		"/v1/nope?x=1":              "",
		"/v1/chat/completionsx?a=1": "",
	}
	for path, want := range cases {
		if got := fedEndpointFor(path); got != want {
			t.Errorf("fedEndpointFor(%q) = %q, want %q", path, got, want)
		}
	}
}

// CloseAllAndWait must return only after every registered pump has EXITED:
// a frame already past onCatalog's guards runs on the pump goroutine, and
// only pump exit proves no materialization can land after Reload's purge.
func TestCloseAllAndWaitQuiescesPumps(t *testing.T) {
	server, client := wsPair(t)
	h := NewHub(nil, Options{}, "hub", "v")
	c := NewConn(server, Options{})
	inside := make(chan struct{})
	leave := make(chan struct{})
	c.On(TStatus, func(*Conn, Frame) { close(inside); <-leave })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)
	h.mu.Lock()
	h.entries[7] = &entry{conn: c, info: PeerInfo{PeerID: 7}}
	h.mu.Unlock()

	data, err := Encode(&Status{T: TStatus, PeerID: 7})
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
	defer wcancel()
	if err := client.Write(wctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	<-inside // the pump is parked INSIDE the handler: Close alone would
	// return here while materialization could still land afterwards.
	go func() { time.Sleep(80 * time.Millisecond); close(leave) }()

	start := time.Now()
	h.CloseAllAndWait("test")
	if el := time.Since(start); el < 50*time.Millisecond {
		t.Fatalf("returned after %v: did not wait for the in-flight handler", el)
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("pump still running when CloseAllAndWait returned")
	}
}

// A stuck pump must not abort the sweep: with TWO pumps parked past the
// bound, EVERY one must be checked and logged individually — the old code
// returned on the first timeout, abandoning the remaining channels
// (possibly the very pump mid-onCatalog the purge must not race).
func TestCloseAllAndWaitLogsEveryStuckPump(t *testing.T) {
	var buf bytes.Buffer
	h := NewHub(nil, Options{Log: log.New(&buf, "", 0)}, "hub", "v")
	leave := make(chan struct{})
	t.Cleanup(func() { close(leave) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	park := func(id int64) {
		t.Helper()
		server, client := wsPair(t)
		c := NewConn(server, Options{})
		inside := make(chan struct{})
		c.On(TStatus, func(*Conn, Frame) { close(inside); <-leave })
		go c.Serve(ctx)
		h.mu.Lock()
		h.entries[id] = &entry{conn: c, info: PeerInfo{PeerID: id}}
		h.mu.Unlock()
		data, err := Encode(&Status{T: TStatus, PeerID: id})
		if err != nil {
			t.Fatal(err)
		}
		wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
		defer wcancel()
		if err := client.Write(wctx, websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
		<-inside
	}
	park(11)
	park(12)

	start := time.Now()
	h.CloseAllAndWait("test")
	el := time.Since(start)
	if n := strings.Count(buf.String(), "did not quiesce"); n != 2 {
		t.Errorf("stuck-pump log lines = %d, want 2 (the sweep must not stop at the first timeout):\n%s", n, buf.String())
	}
	if el < quiesceWait {
		t.Errorf("returned after %v, before the quiesce bound %v", el, quiesceWait)
	}
	if el > 2*quiesceWait {
		t.Errorf("returned after %v: the shared deadline should make the second check return at once", el)
	}
}

// One stuck + one healthy pump: exactly the stuck one is reported. The
// healthy pump quiesces (force-teardown ≤ closeForceDelay) and must never
// be logged as stuck — not even when the deadline has already fired by the
// time the loop reaches it (Done is checked first, non-blocking).
func TestCloseAllAndWaitHealthyPumpNotReportedStuck(t *testing.T) {
	var buf bytes.Buffer
	h := NewHub(nil, Options{Log: log.New(&buf, "", 0)}, "hub", "v")
	leave := make(chan struct{})
	t.Cleanup(func() { close(leave) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Stuck: parked in a handler that never returns.
	server, client := wsPair(t)
	stuck := NewConn(server, Options{})
	inside := make(chan struct{})
	stuck.On(TStatus, func(*Conn, Frame) { close(inside); <-leave })
	go stuck.Serve(ctx)
	h.mu.Lock()
	h.entries[21] = &entry{conn: stuck, info: PeerInfo{PeerID: 21}}
	h.mu.Unlock()
	data, err := Encode(&Status{T: TStatus, PeerID: 21})
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
	defer wcancel()
	if err := client.Write(wctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	<-inside

	// Healthy: served, nothing parked — Close tears it down promptly.
	server2, _ := wsPair(t)
	ok := NewConn(server2, Options{})
	go ok.Serve(ctx)
	h.mu.Lock()
	h.entries[22] = &entry{conn: ok, info: PeerInfo{PeerID: 22}}
	h.mu.Unlock()

	h.CloseAllAndWait("test")
	if n := strings.Count(buf.String(), "did not quiesce"); n != 1 {
		t.Errorf("stuck-pump log lines = %d, want exactly 1 (the healthy pump quiesced):\n%s", n, buf.String())
	}
	select {
	case <-ok.Done():
	default:
		t.Error("healthy pump not quiesced when CloseAllAndWait returned")
	}
}

func scanDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/scan.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// Two entries of ONE frame resolving to the same canonical candidate must
// not both claim it: the DB-side uniquifier cannot see a name the frame
// itself just handed out (the upserts run later), so the second entry must
// walk to -2 — otherwise its upsert silently overwrites the first's row.
func TestStampGlobalIntraFrameUniquifier(t *testing.T) {
	d := scanDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := &materializer{db: d, logf: func(string, ...any) {}}
	models := []CatalogModel{
		{Name: "gamma", UpstreamModel: "g1"},
		{Name: "gamma", UpstreamModel: "g2"}, // same name, different row at the spoke
	}
	out, ok := m.stampGlobal(42, p.ID, models)
	if !ok {
		t.Fatal("healthy frame must report stamped")
	}
	if out[0].GlobalName != "hub/alice/gamma" {
		t.Fatalf("first entry GlobalName = %q, want hub/alice/gamma", out[0].GlobalName)
	}
	if out[1].GlobalName != "hub/alice/gamma-2" {
		t.Fatalf("second entry GlobalName = %q, want hub/alice/gamma-2 (intra-frame collision)", out[1].GlobalName)
	}
	if out[0].Owner != "alice" || out[1].Owner != "alice" {
		t.Errorf("stamped copy must carry the owner segment for the store's alias guard: %q/%q",
			out[0].Owner, out[1].Owner)
	}
	// The raw frame slice is untouched (the relay cache keeps the raw frame).
	if models[0].GlobalName != "" || models[1].GlobalName != "" {
		t.Error("stampGlobal must not mutate the caller's slice")
	}
}

// The happy stamp paths stay intact: owner → three segments, ownerless
// peer → two segments.
func TestStampGlobalOwnerShapes(t *testing.T) {
	d := scanDB(t)
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke2", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := &materializer{db: d, logf: func(string, ...any) {}}
	out, ok := m.stampGlobal(43, p.ID, []CatalogModel{{Name: "solo"}})
	if !ok {
		t.Fatal("healthy frame must report stamped")
	}
	if out[0].GlobalName != "hub/bob/solo" {
		t.Errorf("owned stamp = %q, want hub/bob/solo", out[0].GlobalName)
	}
}
