// #82 e2e: a hostile hello.Version (CRLF injection + 2 KB) must land
// bounded and single-line in every sink — the connect log line, the audit
// row and the registry entry the admin page reads — while a normal version
// lands verbatim. The unit side (sanitizeVersion itself) is pinned in
// t82_internal_test.go; this proves the seam is actually on the path.
package remote_test

import (
	"bytes"
	"context"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// syncBuf is a mutex-guarded log sink: the default logger writes from the
// ServeConn goroutine while the test goroutine polls it (shared with #84).
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// sendHello writes one hello frame and consumes the ack.
func sendHello(t *testing.T, ws *websocket.Conn, version string) {
	t.Helper()
	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	frame, err := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: "rogue", Version: version})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(dctx, websocket.MessageText, frame); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	if _, _, err := ws.Read(dctx); err != nil { // hello_ack
		t.Fatalf("hello_ack: %v", err)
	}
}

func TestRemoteHelloVersionSanitized(t *testing.T) {
	reg, srv, b, token, d := rogueRegistry(t)

	prev := log.Writer()
	sink := &syncBuf{}
	log.SetOutput(sink)
	defer log.SetOutput(prev)

	hostile := "9.9.9\r\nFAKE forged line " + strings.Repeat("A", 2048)
	ws := dialRogue(t, srv, token)
	defer ws.CloseNow()
	sendHello(t, ws, hostile)
	waitFor(t, remoteWaitTimeout, "connect line logged",
		func() bool { return strings.Contains(sink.String(), "connected (client") })

	// Sink 1: the registry entry (admin page + VersionWarnings source).
	connected, _, ver, _ := reg.Connected(b.ID)
	if !connected {
		t.Fatal("hostile hello never registered")
	}
	if strings.ContainsAny(ver, "\r\n") {
		t.Errorf("stored version is multi-line: %q", ver)
	}
	if n := len([]rune(ver)); n > 65 {
		t.Errorf("stored version is %d runes, want <= 65 (64 + marker)", n)
	}
	if !strings.HasPrefix(ver, "9.9.9FAKE forged line") {
		t.Errorf("stored version lost its head: %q", ver)
	}

	// Sink 2: the log. The forged CR/LF must not have produced a second
	// line, and the connect line must be short (the 2 KB did not ride).
	logged := sink.String()
	lines := strings.Split(strings.TrimRight(logged, "\n"), "\n")
	var connectLine string
	hits := 0
	for _, ln := range lines {
		if strings.HasPrefix(ln, "FAKE") {
			t.Errorf("CRLF forged a log line: %q", ln)
		}
		if strings.Contains(ln, "connected (client") {
			hits++
			connectLine = ln
		}
	}
	if hits != 1 {
		t.Fatalf("connect line count = %d, want exactly 1 (log forging?)", hits)
	}
	if len(connectLine) > 300 {
		t.Errorf("connect line is %d bytes, want a short line: %q", len(connectLine), connectLine)
	}

	// Sink 3: the audit row (detail carries "version="+ver).
	entries, _, err := store.QueryAudit(context.Background(), d,
		store.AuditFilter{Q: "remote.backend.connect", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, en := range entries {
		if en.Action != "remote.backend.connect" {
			continue
		}
		found = true
		if strings.ContainsAny(en.Detail, "\r\n") {
			t.Errorf("audit detail is multi-line: %q", en.Detail)
		}
		if len(en.Detail) > 300 {
			t.Errorf("audit detail is %d bytes, want bounded: %q", len(en.Detail), en.Detail)
		}
	}
	if !found {
		t.Fatal("no remote.backend.connect audit row")
	}

	// A normal version lands verbatim — the sanitizer is a bound, not a
	// rewrite: reconnect with a clean hello (the new channel replaces the
	// hostile one).
	ws2 := dialRogue(t, srv, token)
	defer ws2.CloseNow()
	sendHello(t, ws2, "v1.2.3")
	waitFor(t, remoteWaitTimeout, "clean version stored", func() bool {
		_, _, v, _ := reg.Connected(b.ID)
		return v == "v1.2.3"
	})
}
