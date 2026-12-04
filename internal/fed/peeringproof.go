// Peering handshake crypto (ticket #46): mutual proof-of-possession of the
// swapped link tokens, with the tokens NEVER on the wire.
//
// Why HMAC over a hash (and not, say, bcrypt like the peer tokens): the
// verifier must be able to CHECK the proof, and it stores only the SHA-256
// digest of the token it minted. So the digest doubles as the HMAC key:
//
//	prover   (holds the verbatim partner token T):  key = sha256hex(T)
//	verifier (holds its own mint's digest):         key = own_hash
//	proof    = HMAC-SHA256(key, session-binding || nonce)
//
// Both sides derive the same key for the same token without the plaintext
// ever leaving its minting side after the out-of-band swap — hashed-at-rest
// storage and proof-of-possession compose exactly.
//
// Channel binding: session-binding is
// tls.ConnectionState.ExportKeyingMaterial("exf:llm-relay:peering-v1", nil, 32)
// — the RFC 5705 exporter value, identical on both ends of the TLS session
// and unguessable without the session keys. Properties this buys:
//
//   - A rogue-cert MITM (a CA-signed cert for another name, or even a
//     stolen CA) terminating its own TLS sessions sees two independent
//     exporter values. It can neither COMPUTE a proof (no token) nor
//     RELAY one across sessions (the proof is bound to the session it was
//     made in) — the classic channel-binding argument.
//   - Captured transcripts are worthless: no replay (fresh nonce per
//     handshake), no offline guess (the HMAC key is the secret's digest;
//     an hp- token carries 160 bits of entropy, so guessing is out).
//   - No exporter (plain TCP, or a TLS-terminating proxy in front of the
//     relay) → the handshake REFUSES with a distinct reason. Peering
//     requires direct TLS at the relay; a passthrough LB is fine, a
//     TLS-terminating one is not (it would sit inside the binding).
//
// Peering is CA-cert-only by policy (no pins): the dial side verifies the
// partner's public CA chain at save time and on every dial, so the TLS
// layer already authenticates the peer; the proof adds proof-of-possession
// of the link secret ON TOP of TLS, which is what makes certificate pins
// redundant here (they stay for spoke↔hub federation, where self-signed
// endpoints are the norm).
package fed

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
)

// peerProofExporterLabel is the RFC 5705 exporter label. Both sides must
// use the identical label/context/length; bumping it on a protocol change
// invalidates old transcripts (that is the point).
const peerProofExporterLabel = "exf:llm-relay:peering-v1"

// ErrNoExporter means the connection carries no key-material exporter
// (plain TCP, or TLS < 1.3 without extended master secret). The peering
// handshake refuses it: an unbound proof is no proof at all.
var ErrNoExporter = errors.New("peering: no TLS key-material exporter (direct TLS required)")

// peerProofKey derives the HMAC key for a token: its SHA-256 hex digest —
// exactly what the minting side stores, so the verifier needs no plaintext.
func peerProofKey(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return []byte(hex.EncodeToString(sum[:]))
}

// peerProofMAC computes hex HMAC-SHA256(key, bind || nonce).
func peerProofMAC(key, bind []byte, nonce string) string {
	m := hmac.New(sha256.New, key)
	m.Write(bind)
	m.Write([]byte(nonce))
	return hex.EncodeToString(m.Sum(nil))
}

// peerProofVerify constant-time-checks one proof.
func peerProofVerify(proof string, key, bind []byte, nonce string) bool {
	want := peerProofMAC(key, bind, nonce)
	return hmac.Equal([]byte(proof), []byte(want))
}

// sessionBinding reads the RFC 5705 exporter value that both ends of the
// TLS session derive identically. cs == nil (no TLS) or an unavailable
// exporter → ErrNoExporter (the handshake refuses, distinctly logged).
func sessionBinding(cs *tls.ConnectionState) ([]byte, error) {
	// HandshakeComplete first: ExportKeyingMaterial panics on a zero or
	// mid-handshake state (nil master secret), and an incomplete handshake
	// has no binding to speak of.
	if cs == nil || !cs.HandshakeComplete {
		return nil, ErrNoExporter
	}
	bind, err := cs.ExportKeyingMaterial(peerProofExporterLabel, nil, 32)
	if err != nil {
		// Keep the cause (scan-3 #138): "TLS 1.2 without extended master
		// secret" and any future exporter failure must not collapse into
		// the bare sentinel — the peering feature's contract is distinct
		// reasons in the log. %w preserves errors.Is(ErrNoExporter).
		return nil, fmt.Errorf("%w: %w", ErrNoExporter, err)
	}
	return bind, nil
}

// newPeerNonce mints a fresh 256-bit hex nonce for one handshake direction.
// Fresh per handshake, per direction: replaying any earlier handshake's
// proof fails the nonce it was bound to.
func newPeerNonce() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
