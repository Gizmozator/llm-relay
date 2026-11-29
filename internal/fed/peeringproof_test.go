// Peering handshake crypto tests (ticket #46): the proof verify/reject
// matrix — right token verifies, wrong token / wrong nonce / foreign
// session reject, no-exporter refuses — and the frame round-trip.
package fed

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"testing"
	"time"
)

// testTLSPair stands up a real TLS session and hands both ends'
// ConnectionStates to the test. The cert is self-signed ON PURPOSE: this
// test proves the EXPORTER property (both ends derive the same binding),
// not the dial-time CA policy — peering's CA-only rule is exercised at the
// dial/probe layer, not here.
func testTLSPair(t *testing.T) (*tls.Conn, *tls.Conn) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "peering-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	srv, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	type res struct {
		c   *tls.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := srv.Accept()
		if err != nil {
			ch <- res{nil, err}
			return
		}
		tc := c.(*tls.Conn)
		ch <- res{tc, tc.Handshake()}
	}()
	cli, err := tls.Dial("tcp", srv.Addr().String(), &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Handshake(); err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() { cli.Close(); r.c.Close() })
	return cli, r.c
}

func TestPeerProofMatrix(t *testing.T) {
	cli, srv := testTLSPair(t)
	csCli := cli.ConnectionState()
	csSrv := srv.ConnectionState()
	bindA, err := sessionBinding(&csCli)
	if err != nil {
		t.Fatalf("client exporter: %v", err)
	}
	bindB, err := sessionBinding(&csSrv)
	if err != nil {
		t.Fatalf("server exporter: %v", err)
	}
	if string(bindA) != string(bindB) {
		t.Fatal("exporter values disagree across the session")
	}
	bind := bindA

	// The scenario: side B holds the verbatim token, side A holds its
	// digest (the minting side stores only the hash).
	token := "hp-" + hex.EncodeToString(make([]byte, 20))
	keyVer := peerProofKey(token) // what the verifier stores (own_hash)
	keyPrv := peerProofKey(token) // what the prover derives from the verbatim copy

	nonce, err := newPeerNonce()
	if err != nil {
		t.Fatal(err)
	}
	proof := peerProofMAC(keyPrv, bind, nonce)

	// ✅ right token, right session, right nonce.
	if !peerProofVerify(proof, keyVer, bind, nonce) {
		t.Fatal("valid proof rejected")
	}
	// ✗ wrong token (partner stored the wrong swap).
	if peerProofVerify(proof, peerProofKey("hp-wrong"), bind, nonce) {
		t.Fatal("proof under a foreign key accepted")
	}
	// ✗ tampered nonce (replay with a freshened nonce).
	if peerProofVerify(proof, keyVer, bind, nonce+"00") {
		t.Fatal("proof accepted under a different nonce")
	}
	other, _ := newPeerNonce()
	if peerProofVerify(proof, keyVer, bind, other) {
		t.Fatal("proof accepted under a fresh nonce (replay)")
	}
	// ✗ foreign session (MITM relaying a captured proof over its own TLS):
	// same token, same nonce, different binding. A fabricated TLS1.3 state
	// has no real exporter, so the honest stand-in for "another session's
	// binding" is simply a different binding value.
	fakeBind := make([]byte, len(bind))
	copy(fakeBind, bind)
	fakeBind[0] ^= 0xff
	if peerProofVerify(proof, keyVer, fakeBind, nonce) {
		t.Fatal("proof relayed into a foreign session accepted")
	}
	// ✗ proof format garbage.
	if peerProofVerify("deadbeef", keyVer, bind, nonce) {
		t.Fatal("garbage proof accepted")
	}
}

func TestSessionBindingNoExporter(t *testing.T) {
	if _, err := sessionBinding(nil); err == nil {
		t.Fatal("nil ConnectionState must refuse (plain TCP)")
	}
	// A zero ConnectionState (no TLS 1.3, no extended master secret) has
	// no exporter: the handshake must refuse rather than bind to nothing.
	if _, err := sessionBinding(&tls.ConnectionState{}); err == nil {
		t.Fatal("exporter-less ConnectionState must refuse")
	}
}

func TestPeerHelloFrameRoundTrip(t *testing.T) {
	h := &PeerHello{T: TPeerHello, Proto: Protocol, Name: "relay-a", Version: "1.2.3",
		FedName: "relay-a", Nonce: "aa", Proof: "bb"}
	data, err := Encode(h)
	if err != nil {
		t.Fatal(err)
	}
	typ, id, err := Peek(data)
	if err != nil || typ != TPeerHello || id != "" {
		t.Fatalf("peek = %q/%q/%v", typ, id, err)
	}
	f, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	back, ok := f.(*PeerHello)
	if !ok || *back != *h {
		t.Fatalf("round trip = %+v ok=%v", f, ok)
	}
	// A frame whose payload t disagrees with its type is refused (the
	// codec-wide #39 rule applies to the new types too).
	if _, err := decodeWith(TPeerHello, []byte(`{"t":"peer_hello_ack","proto":1}`)); err == nil {
		t.Fatal("t-mismatched frame accepted")
	}
	// Unknown-to-old peers: the read pump ignores unregistered types; the
	// new pair must decode cleanly so NEW peers accept each other.
	if _, err := Decode([]byte(`{"t":"peer_hello","proto":1,"nonce":"n","proof":"p"}`)); err != nil {
		t.Fatal(err)
	}
}
