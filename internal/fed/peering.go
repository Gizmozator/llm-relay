// Hub↔hub peering channels (ticket #46): the symmetric, admin-configured
// link between two relays. This file owns the runtime half — the live-link
// registry, the dialer side (forever-retry per the stored direction), the
// listener side (accept only proven links), the kick/sweep revocation
// paths, and the CA-only dial-time verification probe.
//
// Direction is FIXED by the stored row: the CA-valid, publicly reachable
// endpoint is the listener; the other side always dials. A hub behind NAT
// can peer (it just takes the dialer role); listener downtime is covered
// by the dialer's forever-retry (same backoff shape as spoke↔hub).
//
// TLS policy: PUBLICLY CA-VALID CERTS ONLY. The dial side never pins,
// never skips verification, and has no opt-out — peering crosses public
// networks, and the CA chain plus the proof-of-possession handshake make
// pins redundant (pins stay for spoke↔hub federation, untouched). The
// save-time probe (ProbePeerEndpoint) fails setup loudly instead of
// backoff-looping on a self-signed/expired/mismatched certificate.
package fed

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/store"
	"llm-relay/internal/version"
)

// peerLinkState is one live peering channel's published state.
type peerLinkState struct {
	linkID      int64
	conn        *Conn
	partnerName string // partner's fed_name from its peer_hello
	version     string
}

// ---------------------------------------------------------------- probe

// peerProbeDial is the save-time CA verification seam (tests inject a
// trusting dialer; production always runs the real tls.Dial).
var peerProbeDial = func(network, addr string, cfg *tls.Config) (net.Conn, error) {
	// Bounded on both legs: the TCP connect AND the TLS handshake get a
	// deadline (tls.Dial alone leaves the handshake unbounded — a silent
	// listener would hang the admin request forever).
	conn, err := net.DialTimeout(network, addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(conn, cfg)
	if err := tc.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		conn.Close()
		return nil, err
	}
	if err := tc.Handshake(); err != nil {
		conn.Close()
		return nil, err
	}
	_ = tc.SetDeadline(time.Time{})
	return tc, nil
}

// ProbePeerEndpoint validates a partner URL's certificate chain UP FRONT
// (dial + verify + close): a self-signed, expired, or hostname-mismatched
// endpoint fails the save with a clear error instead of leaving the
// dialer backoff-looping forever. Default RootCAs only — the CA rule has
// no opt-out.
func ProbePeerEndpoint(rawURL string) error {
	hostPort := strings.TrimPrefix(strings.TrimPrefix(rawURL, "https://"), "http://")
	if i := strings.IndexByte(hostPort, '/'); i >= 0 {
		hostPort = hostPort[:i]
	}
	host := hostPort
	port := "443"
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		host, port = h, p
	} else if h := strings.TrimSuffix(hostPort, "/"); h != "" {
		// Strip brackets from a bracketed IPv6 literal that carries no
		// explicit port (scan-3 #138): JoinHostPort below re-brackets on
		// seeing a colon, so keeping them would dial the undialable
		// [[::1]]:443 and hand ServerName a value x509 can no longer
		// match as an IP.
		host = strings.Trim(h, "[]")
	}
	// An empty host would make JoinHostPort yield ":443" (or ":<port>"), and
	// Go resolves an empty host to LOOPBACK — the probe would then dial THIS
	// box's own port instead of failing. Refuse before dialing (the store's
	// validatePeerLinkURL is the write-door pair; this guards the probe
	// directly so a caller that skips validation still cannot hit loopback).
	if host == "" {
		return errors.New("peering probe: partner_url carries no hostname")
	}
	conn, err := peerProbeDial("tcp", net.JoinHostPort(host, port), &tls.Config{ServerName: host})
	if err != nil {
		return fmt.Errorf("peering TLS probe for %s: %w", hostPort, classifyPeerCertError(err))
	}
	_ = conn.Close()
	return nil
}

// classifyPeerCertError turns a chain-verification failure into the
// operator-facing reason (self-signed / expired / hostname mismatch) —
// the three ways a "looks fine in the browser" endpoint still fails the
// CA rule.
func classifyPeerCertError(err error) error {
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &unknown):
		return fmt.Errorf("certificate is not CA-valid (self-signed or unknown issuer): peering requires a public CA certificate — pins are not supported on peering links (%w)", err)
	case errors.As(err, &hostname):
		return fmt.Errorf("certificate hostname mismatch: %w", err)
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return fmt.Errorf("certificate is expired: %w", err)
	}
	return err
}

// IsPeerCertError reports whether a ProbePeerEndpoint failure is a
// certificate-rule violation (self-signed / hostname mismatch / expired) —
// the class the admin API refuses the save over. Any other probe failure
// (DNS, refused, timeout) is transient: the save stands and the dialer
// retries with backoff.
func IsPeerCertError(err error) bool {
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &unknown), errors.As(err, &hostname):
		return true
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return true
	}
	return false
}

// ---------------------------------------------------------------- registry

// loadPeerLinks returns the immutable live-link snapshot (lock-free reads,
// same pattern as the spoke registry).
func (m *Manager) loadPeerLinks() map[int64]*peerLinkState {
	if p := m.peerLinks.Load(); p != nil {
		return *p
	}
	return map[int64]*peerLinkState{}
}

func (m *Manager) mutatePeerLinks(fn func(map[int64]*peerLinkState)) {
	m.peerLinkMu.Lock()
	defer m.peerLinkMu.Unlock()
	cur := m.loadPeerLinks()
	next := make(map[int64]*peerLinkState, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	fn(next)
	m.peerLinks.Store(&next)
}

// setPeerLinkConn publishes linkID's channel. When it REPLACES a live
// one, the displaced conn is closed AFTER the registry write, off-lock
// (#234): dropped without Close it is an orphan — clearPeerLinkConn's
// identity check (which must keep a dying old channel from evicting the
// fresh one) makes it unreachable by its own death path, by kick, and by
// closePeerLinksAndWait, so a partner holding both sockets leaks a
// websocket + pumps per replacement. Close is safe here: it takes no
// registry lock (never deadlocks against the mutate) and the orphan's
// death path then hits the same identity check and no-ops, so the async
// close cannot evict the new entry either.
func (m *Manager) setPeerLinkConn(linkID int64, c *Conn, partnerName, ver string) {
	var old *Conn
	m.mutatePeerLinks(func(s map[int64]*peerLinkState) {
		if st, ok := s[linkID]; ok {
			old = st.conn
		}
		s[linkID] = &peerLinkState{linkID: linkID, conn: c, partnerName: partnerName, version: ver}
	})
	if old != nil && old != c {
		go old.Close(websocket.StatusNormalClosure, "superseded")
	}
}

// clearPeerLinkConn drops the entry only if it still names c (a replaced
// channel must not be evicted by the old one's exit).
func (m *Manager) clearPeerLinkConn(linkID int64, c *Conn) bool {
	removed := false
	m.mutatePeerLinks(func(s map[int64]*peerLinkState) {
		if st, ok := s[linkID]; ok && st.conn == c {
			delete(s, linkID)
			removed = true
		}
	})
	return removed
}

// PeerLinkOnline reports whether a link has a live channel.
func (m *Manager) PeerLinkOnline(linkID int64) bool {
	st := m.loadPeerLinks()[linkID]
	return st != nil && st.conn != nil && !st.conn.Closed()
}

// PeerLinkStatus reports one link's live channel + the partner identity
// its handshake carried (for the admin UI).
func (m *Manager) PeerLinkStatus(linkID int64) (connected bool, partnerName, partnerVersion string) {
	st := m.loadPeerLinks()[linkID]
	if st == nil || st.conn == nil || st.conn.Closed() {
		return false, "", ""
	}
	return true, st.partnerName, st.version
}

// peerLinkConn returns a link's live channel (nil when offline).
func (m *Manager) peerLinkConn(linkID int64) *Conn {
	st := m.loadPeerLinks()[linkID]
	if st == nil {
		return nil
	}
	return st.conn
}

// KickPeerLink drops a link's live channel (revoke/rotate/edit/delete on
// the admin endpoints route through here — unilateral revocation: the
// partner's channel dies too when its proof stops verifying, and its
// sweep catches any bypass ≤30 s later).
func (m *Manager) KickPeerLink(linkID int64, reason string) {
	if c := m.peerLinkConn(linkID); c != nil {
		go c.Close(websocket.StatusPolicyViolation, reason)
	}
}

// PeerLinkStop stops one link's dialer goroutine NOW (the peering mirror
// of ConnStop): pop it from the registry under m.mu and stop it outside the
// lock. The delete/update endpoints call this BEFORE the reconcile so a
// FAILED reconcile cannot leave an orphan dialer redialing a deleted link's
// URL+token (≈1 s backoff) and re-materializing rows PeerLinkRemoved just
// purged. KickPeerLink drops the live channel; this drops the redial loop
// that would bring it back.
func (m *Manager) PeerLinkStop(linkID int64) {
	m.mu.Lock()
	d, ok := m.peerDial[linkID]
	if ok {
		delete(m.peerDial, linkID)
	}
	m.mu.Unlock()
	if ok {
		d.stop() // outside m.mu — see Reload's locking rule
	}
}

// ownFedName is this box's federation slug for peering frames (#46): the
// hub's configured federation name (ticket #22 — required for link
// creation, so production frames always carry it). The instance name is
// the fallback label when no name is set; usernames never ride this field,
// and the serve side derives the metered identity from the local link row
// rather than trusting it.
func (m *Manager) ownFedName() string {
	if f, err := store.GetFederationSettings(m.db); err == nil && f.FedName != "" {
		return f.FedName
	}
	return m.opts.InstanceName
}

// closePeerLinksAndWait tears down every live peering channel and waits
// (bounded) for the registry to empty — the peering mirror of
// Hub.CloseAllAndWait: a pump mid-onPeerCatalog must have EXITED before
// the caller purges materialized rows or closes the store. The pumps' own
// death paths (state offline, backend disabled, relay cache drop) run as
// they unwind; the poll only bounds how long we wait for them.
func (m *Manager) closePeerLinksAndWait(reason string) {
	for _, st := range m.loadPeerLinks() {
		if st.conn != nil {
			go st.conn.Close(websocket.StatusPolicyViolation, reason)
		}
	}
	deadline := time.Now().Add(quiesceWait)
	for len(m.loadPeerLinks()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(m.loadPeerLinks()); n > 0 {
		m.opts.Log.Printf("fed peering: %d link channel(s) still live after %v (%s)", n, quiesceWait, reason)
	}
}

// peerLinkLiveness queues the Status broadcast that tells this hub's own
// spokes the relayed partner catalog went up/down (ticket #46). The
// negative id rides the shared event queue so link events deliver in
// registry order, exactly like spoke connect/die events.
func (m *Manager) peerLinkLiveness(linkID int64, online bool) {
	m.peerEvent(-linkID, online)
}

// ---------------------------------------------------------------- handshake

// peerHandshakeTimeout is the budget for one handshake frame read.
func (m *Manager) peerHandshakeTimeout() time.Duration { return m.opts.HelloTimeout }

// ServePeerLink is the /federation/v1/peer-connect body (listener side).
// There is no bearer token: the proof inside peer_hello IS the
// authenticator, bound to the TLS session. Order: role gate → TLS-binding
// availability → upgrade → peer_hello (proof vs every enabled link) →
// peer_hello_ack (our proof) → live channel.
func (m *Manager) ServePeerLink(w http.ResponseWriter, r *http.Request) {
	if m.currentRole() != store.FedRoleHub {
		// Not a hub: pretend the endpoint does not exist (same convention
		// as the spoke connect route).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
		return
	}
	// Channel binding needs the TLS state of THIS socket. A TLS-terminating
	// proxy (X-Forwarded-Proto) leaves r.TLS nil: the proof would bind to
	// nothing, so peering refuses it — a passthrough LB is fine, a
	// terminating one is not (it would sit inside the binding).
	if r.TLS == nil {
		m.opts.Log.Printf("fed peering: refusing connect on a non-TLS socket (TLS-terminating proxy? peering binds proofs to the TLS session)")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"peering requires direct TLS at the relay (channel binding)"}}`))
		return
	}
	// Bound concurrent handshakes (scan-3 #138): matchPeerLink runs one
	// ListPeerLinks read plus one own-hash read per enabled link on a
	// socket whose proof has not verified yet — the only DB work reachable
	// pre-authentication on this route. The semaphore caps the multiplication;
	// a flood finds a shed, not a queue (the dialer's backoff is the queue).
	select {
	case m.peerHSem <- struct{}{}:
		defer func() { <-m.peerHSem }()
	default:
		m.opts.Log.Printf("fed peering: handshake over the concurrent bound — shedding")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"peering listener busy"}}`))
		return
	}
	// InsecureSkipVerify: the client is a server (no browser Origin); the
	// proof-of-possession handshake is the authenticator.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		m.opts.Log.Printf("fed peering: accept: %v", err)
		return
	}
	if err := m.peerAccept(ws, r.TLS); err != nil {
		// Distinct reasons are the diagnosability contract: "no such link
		// on this side" (their token was never minted here / link gone)
		// vs "token proof failed" (known shape, wrong secret) vs the
		// transport reasons. The dialer logs the close reason it gets.
		m.opts.Log.Printf("fed peering: listener refused: %v", err)
		return
	}
}

// peerAccept runs the listener half of the handshake on a fresh socket and
// publishes the channel.
func (m *Manager) peerAccept(ws *websocket.Conn, cs *tls.ConnectionState) error {
	ws.SetReadLimit(ReadLimit)
	bind, err := sessionBinding(cs)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "no channel binding")
		return err
	}
	hello, err := readPeerHello(ws, m.peerHandshakeTimeout())
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
		return err
	}
	if hello.Proto != Protocol {
		_ = ws.Close(websocket.StatusProtocolError, "proto mismatch")
		return fmt.Errorf("proto mismatch: %d", hello.Proto)
	}
	link, err := m.matchPeerLink(hello, bind)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, err.Error())
		return err
	}
	// A link created before the token swap legally has peer_token = "" (the
	// bootstrap state). Presenting under sha256hex("") is a proof under a
	// PUBLIC key anyone can compute — not an auth bypass (the dialer verifies
	// our ack against ITS own_hash and rejects), but it makes a link that
	// can never complete look like a mysterious proof failure. Refuse with a
	// distinct, diagnosable reason instead.
	if tok, err := store.PeerLinkPeerToken(m.db, link.ID); err == nil && strings.TrimSpace(tok) == "" {
		_ = ws.Close(websocket.StatusPolicyViolation, "partner token not swapped in on this side")
		return fmt.Errorf("link %d has no partner token yet (present key unavailable)", link.ID)
	}
	// Our proof: possession of the token WE present (the partner's mint,
	// stored verbatim), keyed by its digest — the partner verifies against
	// the digest it holds as its own own_hash.
	presentKey, err := m.peerPresentKey(link.ID)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "link config unavailable")
		return fmt.Errorf("present key for link %d: %w", link.ID, err)
	}
	nonce, err := newPeerNonce()
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "nonce")
		return err
	}
	fedName := m.ownFedName()
	ack := &PeerHelloAck{T: TPeerHelloAck, Proto: Protocol, Name: m.opts.InstanceName,
		Version: m.opts.Version, FedName: fedName, Nonce: nonce,
		Proof: peerProofMAC(presentKey, bind, nonce)}
	wctx, cancel := context.WithTimeout(context.Background(), m.opts.WriteTimeout)
	defer cancel()
	data, err := Encode(ack)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "encode ack")
		return err
	}
	if err := ws.Write(wctx, websocket.MessageText, data); err != nil {
		// Every other post-Accept exit closes the socket; an ack-write
		// failure must not leave a hijacked connection with no reader.
		_ = ws.Close(websocket.StatusInternalError, "ack write failed")
		return fmt.Errorf("ack write: %w", err)
	}
	// The partner's identity strings are remote-controlled: sanitize at
	// this seam before the log line and before anything stores them
	// (TouchPeerLink, setPeerLinkConn → the peering page) — same rule as
	// the spoke hello (#82).
	partnerName, ver := SanitizeVersion(hello.FedName), SanitizeVersion(hello.Version)
	m.opts.Log.Printf("fed peering: link %q up (partner %q, version %s)", link.Name, partnerName, ver)
	m.attachPeerChannel(ws, link.ID, partnerName, ver)
	return nil
}

// matchPeerLink finds the link the incoming proof belongs to: every
// enabled link's own digest is a candidate HMAC key; the one whose MAC
// matches IS the link (constant-time per candidate). No link id travels on
// the wire — the proof identifies the link.
func (m *Manager) matchPeerLink(hello *PeerHello, bind []byte) (*store.PeerLink, error) {
	// #187: no request to hang a ctx on — this runs inside the handshake
	// accept path, before the peer is even authenticated, so there is no
	// reader who could navigate away. context.Background() is the honest
	// answer here, not a placeholder: the read is one indexed list of the
	// links this side has, and cancelling it would fail a handshake nobody
	// asked to cancel.
	links, err := store.ListPeerLinks(context.Background(), m.db)
	if err != nil {
		// This reason goes on the wire to an UNAUTHENTICATED peer (the proof
		// has not verified yet), so raw driver/SQL text must never ride it —
		// keep the detail in the log, send a generic reason.
		m.opts.Log.Printf("fed peering: link list read: %v", err)
		return nil, errors.New("link read failed on this side")
	}
	var enabled []*store.PeerLink
	for i := range links {
		if links[i].Enabled {
			enabled = append(enabled, &links[i])
		}
	}
	if len(enabled) == 0 {
		return nil, errors.New("no such link on this side (no enabled peering links)")
	}
	for _, l := range enabled {
		ownHash, err := store.PeerLinkOwnHash(m.db, l.ID)
		if err != nil {
			m.opts.Log.Printf("fed peering: own hash read link %d: %v", l.ID, err)
			continue
		}
		if peerProofVerify(hello.Proof, []byte(ownHash), bind, hello.Nonce) {
			return l, nil
		}
	}
	// The proof matched no enabled link: either the token was never minted
	// here (wrong swap / link deleted) or it is stale (rotated). Distinct
	// from the dialer-side "token proof failed" so each end names its own
	// failure honestly.
	return nil, errors.New("no such link on this side (proof matched no enabled link)")
}

// peerPresentKey derives the HMAC key for the token this side presents:
// the digest of the verbatim partner token we store.
func (m *Manager) peerPresentKey(linkID int64) ([]byte, error) {
	tok, err := store.PeerLinkPeerToken(m.db, linkID)
	if err != nil {
		return nil, err
	}
	return peerProofKey(tok), nil
}

// readPeerHello reads the first frame with a bounded budget (goroutine
// read so the timeout closes the socket properly, same shape as Hub.handshake).
func readPeerHello(ws *websocket.Conn, budget time.Duration) (*PeerHello, error) {
	type readRes struct {
		data []byte
		err  error
	}
	reads := make(chan readRes, 1)
	go func() {
		_, data, err := ws.Read(context.Background())
		reads <- readRes{data, err}
	}()
	select {
	case r := <-reads:
		if r.err != nil {
			return nil, errors.New("peer_hello not received")
		}
		f, err := Decode(r.data)
		if err != nil {
			return nil, err
		}
		h, ok := f.(*PeerHello)
		if !ok {
			return nil, errors.New("first frame is not peer_hello")
		}
		return h, nil
	case <-time.After(budget):
		go func() { _ = ws.Close(websocket.StatusPolicyViolation, "hello required") }()
		return nil, errors.New("peer_hello timeout")
	}
}

// attachPeerChannel wires the pumps onto a proven link channel and
// publishes it: state → connected, share push, materializer online, and
// the death path (state → offline, backend disabled, spokes told).
func (m *Manager) attachPeerChannel(ws *websocket.Conn, linkID int64, partnerName, ver string) {
	conn := m.publishPeerChannel(ws, linkID, partnerName, ver)
	go m.servePeerChannel(context.Background(), conn, linkID)
}

// publishPeerChannel wires the pumps onto a proven socket and publishes it
// (state → connected, registry, backend online, liveness broadcast, share
// push). Shared by the listener (attachPeerChannel) and the dialer
// (dialOnce) so both sides get identical bookkeeping; the caller then runs
// servePeerChannel (async on the listener, blocking on the dialer so its
// backoff loop resumes when the channel dies).
func (m *Manager) publishPeerChannel(ws *websocket.Conn, linkID int64, partnerName, ver string) *Conn {
	opts := m.opts
	if m.opts.PeerInflight > 0 {
		opts.InflightCap = m.opts.PeerInflight
	}
	// The Touch throttle doubles as the revocation sweep (≤30 s): a link
	// row that is gone or disabled closes the channel — revoke/disable
	// that bypassed the kick endpoints still lands here.
	var conn *Conn
	opts.Touch = func() {
		exists, enabled, err := store.PeerLinkAuthState(m.db, linkID)
		if err != nil {
			m.opts.Log.Printf("fed peering: revalidate link %d: %v", linkID, err)
			return
		}
		if !exists || !enabled {
			conn.Close(websocket.StatusPolicyViolation, "revoked")
			return
		}
		if err := store.TouchPeerLink(m.db, linkID, time.Now().UTC().Format(time.RFC3339), ver, partnerName); err != nil {
			m.opts.Log.Printf("fed peering: touch link %d: %v", linkID, err)
		}
	}
	conn = NewConn(ws, opts)
	m.attachPeerHandlers(conn, linkID)
	// Stamp the partner's identity NOW, at the proven handshake — not on
	// the throttled Touch (which may not fire for 30 s): the row must read
	// honest the moment the state says connected (the dialer side already
	// does this on hello_ack).
	if err := store.TouchPeerLink(m.db, linkID, time.Now().UTC().Format(time.RFC3339), ver, partnerName); err != nil {
		m.opts.Log.Printf("fed peering: stamp partner (link %d): %v", linkID, err)
	}
	if err := store.SetPeerLinkState(m.db, linkID, store.PeerLinkConnected); err != nil {
		m.opts.Log.Printf("fed peering: state connected (link %d): %v", linkID, err)
	}
	m.setPeerLinkConn(linkID, conn, partnerName, ver)
	m.mat.linkOnline(linkID)
	m.peerLinkLiveness(linkID, true)
	m.cats.peerLinkChanged(linkID)
	m.cats.changed() // re-advertise the merged view to our own spokes
	return conn
}

// servePeerChannel pumps the link until it dies (or ctx is cancelled by
// the dialer's stop), then runs the death path: state → offline, backend
// disabled, relay cache dropped, spokes told. clearPeerLinkConn only
// reports true for the channel that is still the published one — a
// replaced channel's exit must not undo the fresh one's state.
func (m *Manager) servePeerChannel(ctx context.Context, conn *Conn, linkID int64) {
	conn.Serve(ctx)
	if m.clearPeerLinkConn(linkID, conn) {
		if err := store.SetPeerLinkState(m.db, linkID, store.PeerLinkOffline); err != nil {
			m.opts.Log.Printf("fed peering: state offline (link %d): %v", linkID, err)
		}
		m.mat.linkOffline(linkID)
		m.cats.linkDied(linkID)
		m.peerLinkLiveness(linkID, false)
		m.cats.changed()
		m.opts.Log.Printf("fed peering: link %d channel died", linkID)
	}
}

// attachPeerHandlers wires the frame handlers a link channel speaks:
// catalog (the partner's share list), req (serve-here only — a peering
// link never transits), cancel. Status/Notices are spoke-direction frames
// and get NO handler here (a partner pushing them is dropped as
// unknown-to-this-channel noise).
func (m *Manager) attachPeerHandlers(c *Conn, linkID int64) {
	c.On(TCatalog, func(c *Conn, f Frame) { m.onPeerCatalog(c, linkID, f) })
	c.On(TReq, func(c *Conn, f Frame) { m.onPeerReq(c, linkID, f) })
	c.On(TCancel, func(c *Conn, f Frame) { m.onCancel(f) })
}

// ---------------------------------------------------------------- dialer

// errDialerLinkGone ends the dialer loop for a link whose row is gone or
// disabled (the pre-dial existence check). run() returns without a redial
// log because dialOnce cancels the context first.
var errDialerLinkGone = errors.New("link gone or disabled")

// peerDialer keeps one direction=dialer link up: dial, prove, serve, and
// on death backoff forever (same ladder as the spoke dialer). The
// direction is stored and never flips — if the listener side is down, the
// dialer's retry IS the availability mechanism.
type peerDialer struct {
	db               *sql.DB
	mgr              *Manager
	linkID           int64
	url              string
	token            string // the verbatim partner token we present
	opts             Options
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	partner          partnerInfo
	mu               sync.Mutex
	started, stopped bool
}

func newPeerDialer(db *sql.DB, l store.PeerLink, token string, opts Options, mgr *Manager) *peerDialer {
	ctx, cancel := context.WithCancel(context.Background())
	return &peerDialer{db: db, mgr: mgr, linkID: l.ID, url: l.PartnerURL, token: token,
		opts: opts, ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

func (d *peerDialer) sameLink(l store.PeerLink, token string) bool {
	return d.url == l.PartnerURL && d.token == token
}

func (d *peerDialer) start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started || d.stopped {
		return
	}
	d.started = true
	go d.run()
}

func (d *peerDialer) stop() {
	d.cancel()
	d.mu.Lock()
	d.stopped = true
	started := d.started
	d.mu.Unlock()
	if started {
		<-d.done
	}
}

func (d *peerDialer) run() {
	defer close(d.done)
	backoff := d.opts.BackoffMin
	for {
		started := time.Now()
		err := d.dialOnce()
		if d.ctx.Err() != nil {
			return
		}
		if time.Since(started) >= d.opts.StableAfter {
			backoff = d.opts.BackoffMin
		}
		sleep := jitter(backoff)
		d.opts.Log.Printf("fed peering: link %d down (%v); redial in %s", d.linkID, err, sleep.Round(time.Millisecond))
		select {
		case <-time.After(sleep):
		case <-d.ctx.Done():
			return
		}
		if backoff *= 2; backoff > d.opts.BackoffMax {
			backoff = d.opts.BackoffMax
		}
	}
}

func (d *peerDialer) dialOnce() error {
	// Consult the link row before EVERY dial (the reviewer's #46 M1): a
	// delete/disable that stopped the dialer through PeerLinkStop never
	// reaches a dialer whose stop() raced this loop, and a FAILED reconcile
	// leaves the reconcile unable to pop us. Re-reading the row here is the
	// backstop that ends the loop for a link that no longer wants a dialer.
	// (The Touch sweep is the ≤30 s net for a live channel; this is the net
	// for the backoff loop.)
	exists, enabled, err := store.PeerLinkAuthState(d.db, d.linkID)
	if err != nil {
		return fmt.Errorf("link state read: %w", err)
	}
	if !exists || !enabled {
		// Terminal: log the reason (an operator wants to know why a dialer
		// went quiet) then cancel so run() returns without a redial line.
		d.opts.Log.Printf("fed peering: link %d gone or disabled; dialer stopping", d.linkID)
		d.cancel() // terminal: run() sees ctx cancelled and returns
		return errDialerLinkGone
	}
	// Hard TLS rule (same spirit as https://-only federation): a stored
	// non-https URL must never be dialed in the clear.
	if !strings.HasPrefix(d.url, "https://") {
		return fmt.Errorf("partner_url %q is not https://: peering requires TLS", d.url)
	}
	url := strings.TrimSuffix(d.url, "/") + "/federation/v1/peer-connect"
	// Production: nil client = coder/websocket's default = NORMAL CA
	// VERIFICATION, always: no pin, no InsecureSkipVerify, no opt-out.
	dialOpts := &websocket.DialOptions{HTTPClient: d.opts.PeerDialClient}
	dctx, dcancel := context.WithTimeout(d.ctx, d.opts.DialTimeout)
	ws, resp, err := websocket.Dial(dctx, url, dialOpts)
	dcancel()
	if err != nil {
		return fmt.Errorf("dial %s: %w", url, err)
	}
	ws.SetReadLimit(ReadLimit)
	if err := d.handshake(ws, resp); err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "handshake failed")
		return err
	}
	// Verified: publish + serve (same bookkeeping as the listener side —
	// one code path for both). The partner's identity came in the ack.
	conn := d.mgr.publishPeerChannel(ws, d.linkID, d.partner.name, d.partner.version)
	// Blocking: the backoff loop resumes the moment the channel dies;
	// stop() cancels d.ctx, which tears the pumps down (Serve returns).
	d.mgr.servePeerChannel(d.ctx, conn, d.linkID)
	return fmt.Errorf("link channel ended")
}

// handshake runs the dialer half: our proof (possession of the partner's
// token we hold verbatim), then verify THEIR proof against the digest of
// OUR mint (the hash we store). Both must verify before the link is usable.
func (d *peerDialer) handshake(ws *websocket.Conn, resp *http.Response) error {
	if resp == nil || resp.TLS == nil {
		return ErrNoExporter
	}
	bind, err := sessionBinding(resp.TLS)
	if err != nil {
		return err
	}
	presentKey := peerProofKey(d.token)
	nonce, err := newPeerNonce()
	if err != nil {
		return err
	}
	fedName := d.mgr.ownFedName()
	hello := &PeerHello{T: TPeerHello, Proto: Protocol, Name: d.opts.InstanceName,
		Version: d.opts.Version, FedName: fedName, Nonce: nonce,
		Proof: peerProofMAC(presentKey, bind, nonce)}
	data, err := Encode(hello)
	if err != nil {
		return err
	}
	wctx, wcancel := context.WithTimeout(d.ctx, d.opts.WriteTimeout)
	defer wcancel()
	if err := ws.Write(wctx, websocket.MessageText, data); err != nil {
		return fmt.Errorf("send peer_hello: %w", err)
	}
	rctx, rcancel := context.WithTimeout(d.ctx, d.opts.HelloTimeout)
	defer rcancel()
	_, raw, err := ws.Read(rctx)
	if err != nil {
		return fmt.Errorf("peer_hello_ack: %w", err)
	}
	f, err := Decode(raw)
	if err != nil {
		return err
	}
	ack, ok := f.(*PeerHelloAck)
	if !ok {
		return errors.New("expected peer_hello_ack")
	}
	if ack.Proto != Protocol {
		return fmt.Errorf("partner proto mismatch: %d", ack.Proto)
	}
	// Verify the partner's proof against OUR mint's digest: the partner
	// proves possession of the token WE minted (it stores it verbatim).
	ownHash, err := store.PeerLinkOwnHash(d.db, d.linkID)
	if err != nil {
		return fmt.Errorf("own hash: %w", err)
	}
	if !peerProofVerify(ack.Proof, []byte(ownHash), bind, ack.Nonce) {
		// Distinct dialer-side reason: the link exists on both ends, but
		// the partner's proof does not verify against our mint — the
		// partner holds a wrong/stale copy of OUR token.
		return errors.New("token proof failed (partner proof did not verify against our mint)")
	}
	// The partner's ack identity is remote-controlled (the proof verifies
	// the token, not these strings): sanitize once for every sink below —
	// the partner row, the version-warning logs and d.partner (#82).
	ver, partnerName := SanitizeVersion(ack.Version), SanitizeVersion(ack.FedName)
	d.partner = partnerInfo{name: partnerName, version: ver}
	if err := store.TouchPeerLink(d.db, d.linkID, time.Now().UTC().Format(time.RFC3339), ver, partnerName); err != nil {
		d.opts.Log.Printf("fed peering: touch link %d: %v", d.linkID, err)
	}
	switch st := version.State(d.opts.Version, ver); st {
	case version.Newer:
		d.opts.Log.Printf("VERSION WARNING: peering partner %q runs %s, newer than this server (%s) - update this relay", partnerName, ver, d.opts.Version)
	case version.Older:
		d.opts.Log.Printf("fed peering: partner %q runs %s, older than this server (%s)", partnerName, ver, d.opts.Version)
	}
	return nil
}

type partnerInfo struct {
	name    string
	version string
}
