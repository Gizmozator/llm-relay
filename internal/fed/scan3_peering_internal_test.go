// Scan-3 hardening round (ticket #138), peering: the endpoint probe's
// IPv6 parse and the pre-authentication handshake bound.
package fed

import (
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// [scan-3 low] ProbePeerEndpoint must handle a bracketed IPv6 literal with
// no explicit port: the brackets have to come off before JoinHostPort
// re-brackets, or the probe dials the undialable [[::1]]:443 and reports
// ServerName "[::1]".
func TestProbePeerEndpointBracketedIPv6NoPort(t *testing.T) {
	var gotAddr, gotServerName string
	orig := peerProbeDial
	peerProbeDial = func(_, addr string, cfg *tls.Config) (net.Conn, error) {
		gotAddr, gotServerName = addr, cfg.ServerName
		return nil, errors.New("probe intercepted")
	}
	defer func() { peerProbeDial = orig }()
	if err := ProbePeerEndpoint("https://[2001:db8::1]"); err == nil {
		t.Fatal("expected the intercepted probe error")
	}
	if want := "[2001:db8::1]:443"; gotAddr != want {
		t.Fatalf("probe dialed %q, want %q", gotAddr, want)
	}
	if gotServerName != "2001:db8::1" {
		t.Fatalf("ServerName %q, want the bare IPv6 literal", gotServerName)
	}
}

// [scan-3 low] matchPeerLink runs N+1 DB reads on a socket whose proof has
// not verified yet, and ServePeerLink applied no concurrency bound before
// it — an unauthenticated host could multiply connections into proportional
// SQLite reads. The handshake semaphore bounds concurrent in-flight
// handshakes; beyond it the listener sheds with 503.
func TestServePeerLinkBoundsConcurrentHandshakes(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cap(mgr.peerHSem); i++ {
		mgr.peerHSem <- struct{}{} // every handshake slot occupied
	}
	req := httptest.NewRequest(http.MethodGet, "/federation/v1/peer-connect", nil)
	req.TLS = &tls.ConnectionState{} // direct TLS: pass the cheap gates
	rec := httptest.NewRecorder()
	mgr.ServePeerLink(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("handshake over the bound answered %d, want 503", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "busy") {
		t.Fatalf("503 body %q should name the busy reason", body)
	}
}
