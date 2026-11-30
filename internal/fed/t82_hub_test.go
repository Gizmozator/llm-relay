// #82 (ocr round): the federation handshakes are the same seam class as the
// remote connector's — the spoke's hello.Version (and the peering hello /
// peer-ack identity fields) are remote-controlled and flow into the peers
// row, the connect logs and the admin pages. The hub side is pinned
// end-to-end here; the peering listener/dialer and the spoke dialer get a
// source pin (a full peering rig is heavy for a one-line wrap).
package fed_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
)

// assertBounded pins the sanitize contract on a stored value: single-line,
// capped (64 runes + marker), head intact.
func assertBounded(t *testing.T, what, v string) {
	t.Helper()
	if strings.ContainsAny(v, "\r\n") {
		t.Errorf("%s is multi-line: %q", what, v)
	}
	if n := len([]rune(v)); n > 65 {
		t.Errorf("%s is %d runes, want <= 65 (64 + marker)", what, n)
	}
	if !strings.HasPrefix(v, "9.9.9FAKE forged line") {
		t.Errorf("%s lost its head: %q", what, v)
	}
}

func TestHubHelloVersionSanitized(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	p, tok := hub.enroll("spoke-a")
	hub.serveConnect()

	c, err := wsDial(t, wsURL(hub.srv), tok, hub.client)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	hostile := "9.9.9\r\nFAKE forged line " + strings.Repeat("A", 2048)
	ctx, cancel := context.WithTimeout(context.Background(), fedWaitTimeout)
	defer cancel()
	raw, err := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: "spoke", Version: hostile})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	if _, _, err := c.Read(ctx); err != nil { // hello_ack
		t.Fatalf("hello_ack: %v", err)
	}

	// Sink 1: the peers row (TouchPeer at the handshake; the admin
	// Federation page reads it).
	poll(t, "peer version stamped", func() bool {
		var v string
		if err := hub.db.QueryRow(`SELECT version FROM peers WHERE id=?`, p.ID).Scan(&v); err != nil {
			return false
		}
		return v != ""
	})
	var stored string
	if err := hub.db.QueryRow(`SELECT version FROM peers WHERE id=?`, p.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	assertBounded(t, "peers.version", stored)

	// Sink 2: the live registry entry (PeerInfo → admin page).
	seen := false
	for _, pi := range hub.mgr.Peers() {
		if pi.PeerID == p.ID {
			seen = true
			assertBounded(t, "PeerInfo.Version", pi.Version)
		}
	}
	if !seen {
		t.Error("peer never appeared in mgr.Peers()")
	}

	// Sink 3: the hub log — the CR/LF must not have forged a line.
	if hub.logs.has("\nFAKE") {
		t.Error("CRLF in hello.Version forged a hub log line")
	}
}

// The peering listener/dialer and the spoke dialer must wrap every
// remote-controlled identity field in SanitizeVersion before it reaches a
// store row or a log line. Source pin: removing or bypassing a wrap fails
// here even though standing up a full peering rig for a one-line wrap is
// disproportionate.
func TestFedHandshakeSeamsSanitize(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"peering.go", "SanitizeVersion(hello.FedName), SanitizeVersion(hello.Version)"},
		{"peering.go", "SanitizeVersion(ack.Version), SanitizeVersion(ack.FedName)"},
		{"dialer.go", "SanitizeVersion(ack.Name), SanitizeVersion(ack.Version), SanitizeVersion(ack.FedName)"},
	} {
		src, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		if !strings.Contains(string(src), tc.want) {
			t.Errorf("%s lost its sanitize seam %q", tc.file, tc.want)
		}
	}
}
