// Hub side (plan 2026-11-22-relay-federation, task 2): accept spoke
// upgrades, run the hello handshake, keep one live Conn per peer. A new
// connection for the same peer REPLACES the old one (spoke restarts must
// not wait out a pong timeout on the dead socket). The registry is the
// seam task 3 builds on: Send routes frames to an online peer, Online
// gates routing decisions.
package fed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/store"
	"llm-relay/internal/version"
)

// ErrNotOnline is returned by Send for a peer with no live channel.
var ErrNotOnline = errors.New("fed peer not online")

// PeerInfo describes one live channel (Servers page / task 3 routing).
type PeerInfo struct {
	PeerID      int64     `json:"peer_id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	ConnectedAt time.Time `json:"connected_at"`
}

// entry pairs a live Conn with its hello-reported identity.
type entry struct {
	conn *Conn
	info PeerInfo
}

// Hub owns the live peer registry. It is always constructible; whether
// connections are *accepted* is a role decision made per request (the
// connect route 404s unless role=hub), so a role flip needs no restart.
type Hub struct {
	db      *sql.DB
	opts    Options
	name    string // instance name + version echoed in hello_ack
	version string

	mu      sync.Mutex
	entries map[int64]*entry

	// rtts is the link-latency ring per peer id (ticket #54): fed by each
	// live channel's pong hook, read by the perf endpoint. Survives
	// reconnects (a gap while offline is the honest chart gap); bounded by
	// the store's own caps.
	rtts *rttStore

	// Hooks into the Manager (task 3): onEvent fires when a peer's live
	// channel appears or disappears; attach wires the catalog/tunnel
	// handlers onto a freshly registered Conn. Both are set once at
	// construction (SetHooks), never mutated concurrently.
	onEvent func(peerID int64, online bool)
	attach  func(c *Conn, peer *store.Peer)
}

// SetHooks installs the Manager's registry hooks (see Hub fields).
func (h *Hub) SetHooks(onEvent func(int64, bool), attach func(*Conn, *store.Peer)) {
	h.onEvent, h.attach = onEvent, attach
}

func NewHub(db *sql.DB, opts Options, name, version string) *Hub {
	// Same defaulting contract as NewManager: a zero Options must not
	// mean nil Log or a zero HelloTimeout that rejects every peer.
	return &Hub{db: db, opts: opts.withDefaults(), name: name, version: version,
		entries: map[int64]*entry{}, rtts: newRTTStore()}
}

// VersionWarnings lists the live peers whose reported version differs
// from this hub's (state older = the spoke needs the update, newer = this
// hub does). Unparseable versions (dev builds, bare shas) are skipped —
// they carry no ordering, so flagging them would be a guess.
func (h *Hub) VersionWarnings() []version.Warn {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []version.Warn{}
	for _, e := range h.entries {
		st := version.State(h.version, e.info.Version)
		if st != version.Older && st != version.Newer {
			continue
		}
		out = append(out, version.Warn{
			Name: e.info.Name, Kind: "spoke", Version: e.info.Version, State: st,
		})
	}
	return out
}

// Online reports whether the peer currently holds a live channel.
func (h *Hub) Online(peerID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.entries[peerID]
	return ok && !e.conn.Closed()
}

// Peers lists the live channels.
func (h *Hub) Peers() []PeerInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]PeerInfo, 0, len(h.entries))
	for _, e := range h.entries {
		if !e.conn.Closed() {
			out = append(out, e.info)
		}
	}
	return out
}

// Send queues a frame to an online peer; ErrNotOnline when it has no
// channel (task 3's tunnel turns that into a routing miss).
func (h *Hub) Send(peerID int64, f Frame) error {
	h.mu.Lock()
	e, ok := h.entries[peerID]
	h.mu.Unlock()
	if !ok || e.conn.Closed() {
		return ErrNotOnline
	}
	return e.conn.Send(f)
}

// OpenRequest registers a request id on a peer's channel (task 3's tunnel
// and transit): frames answering that id route back to the returned
// channel. ErrNotOnline when the peer has no live channel.
func (h *Hub) OpenRequest(peerID int64, id string) (<-chan Frame, func(), error) {
	h.mu.Lock()
	e, ok := h.entries[peerID]
	h.mu.Unlock()
	if !ok || e.conn.Closed() {
		return nil, nil, ErrNotOnline
	}
	return e.conn.OpenRequest(id)
}

// connFor returns a peer's live Conn (nil when offline).
func (h *Hub) connFor(peerID int64) *Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if e, ok := h.entries[peerID]; ok && !e.conn.Closed() {
		return e.conn
	}
	return nil
}

// connDone returns the peer channel's death signal; an already-closed
// channel when the peer is not registered (callers select on it unconditionally).
func (h *Hub) connDone(peerID int64) <-chan struct{} {
	if c := h.connFor(peerID); c != nil {
		return c.Done()
	}
	ch := make(chan struct{})
	close(ch)
	return ch
}

// Kick closes the peer's live channel with 1008 + reason (async: the
// close handshake is bounded but never the caller's problem). Used by the
// peer mutation endpoints — disable, rotate, delete all kill the live
// channel immediately, not at the next sweep. A spoke that survives on a
// rotated token reconnects with the new one if its config was updated.
func (h *Hub) Kick(peerID int64, reason string) {
	h.mu.Lock()
	e, ok := h.entries[peerID]
	h.mu.Unlock()
	if ok {
		go e.conn.Close(websocket.StatusPolicyViolation, reason)
	}
}

// CloseAll closes every live channel (role moved away from hub, process
// shutdown). Async per connection, like Kick.
func (h *Hub) CloseAll(reason string) {
	h.mu.Lock()
	entries := make([]*entry, 0, len(h.entries))
	for _, e := range h.entries {
		entries = append(entries, e)
	}
	h.mu.Unlock()
	for _, e := range entries {
		go e.conn.Close(websocket.StatusPolicyViolation, reason)
	}
}

// quiesceWait bounds CloseAllAndWait: Conn.Close force-tears the read pump's
// socket down within closeForceDelay, so Done lands shortly after even
// against a peer that never answers the close handshake. The extra margin
// covers a handler the pump was dispatching when Close landed (a catalog
// materialization is a handful of bounded DB writes) — and "bounded" means
// the DSN's busy_timeout: ONE contended statement can wait the full 5000 ms
// (#35: a 2 s margin declared a healthy mid-materialization pump stuck, and
// Reload's purge then raced the very writes the quiesce exists to prove
// finished). The margin must therefore EXCEED busy_timeout, not just
// "a handful" of uncontended writes; a lock held longer than busy_timeout
// per statement is a wedged box, not something Reload should absorb.
const quiesceWait = closeForceDelay + 6*time.Second

// CloseAllAndWait closes every live channel and waits — bounded — for each
// read pump to EXIT before returning. Reload's role transition needs this
// stronger guarantee than CloseAll: a catalog frame already past onCatalog's
// guards runs on its pump's goroutine, and only pump exit proves no
// materialization can still land after the purge that follows — otherwise a
// stale frame resurrects the just-purged rows and the role transition is
// marked done on top of them. Close marks the channel closed synchronously
// (so connFor-based guards reject anything dispatched after this point);
// Done proves the in-flight dispatch finished. A pump stuck past the bound
// is logged and left behind INDIVIDUALLY — the loop continues over every
// remaining channel (once the shared deadline has fired, later checks
// return at once), because one stuck pump must not hide the check on the
// pump mid-onCatalog the purge must not race. Reload must not be held
// hostage, but it must also not stop looking early.
func (h *Hub) CloseAllAndWait(reason string) {
	h.mu.Lock()
	conns := make([]*Conn, 0, len(h.entries))
	for _, e := range h.entries {
		conns = append(conns, e.conn)
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.Close(websocket.StatusPolicyViolation, reason)
	}
	// Absolute deadline; a FRESH timer per wait (time.After fires once —
	// one consumed tick would strand every later channel forever). Once
	// the deadline has passed, time.Until ≤ 0 fires immediately, so later
	// checks return at once without extending the bound.
	deadline := time.Now().Add(quiesceWait)
	for _, c := range conns {
		// Done first, non-blocking: a channel that already quiesced must
		// never be reported stuck, even after the deadline has fired
		// (select would otherwise pick between two ready cases at random).
		select {
		case <-c.Done():
			continue
		default:
		}
		budget := time.Until(deadline)
		select {
		case <-c.Done():
		case <-time.After(budget):
			// Report the budget THIS channel was actually given (scan-3
			// #138): the deadline is absolute and shared, so once one stuck
			// pump has consumed it every later check fires after ~0 ns —
			// logging quiesceWait there would claim N phantom 7s stalls
			// instead of the one real one.
			if budget > time.Second {
				h.opts.Log.Printf("fed: CloseAllAndWait: a channel did not quiesce within %v — left behind, continuing", budget.Round(time.Millisecond))
			} else {
				h.opts.Log.Printf("fed: CloseAllAndWait: a channel did not quiesce — no wait budget was left for it (the bound was already spent by an earlier channel) — left behind, continuing")
			}
		}
	}
}

// ServeConn is the /federation/v1/connect body, reached behind PeerAuth
// (the peer is authenticated already). Order: role gate → WS upgrade →
// hello within HelloTimeout → version check → hello_ack → registry.
func (h *Hub) ServeConn(w http.ResponseWriter, r *http.Request, peer *store.Peer) {
	f, err := store.GetFederationSettings(h.db)
	if err != nil {
		// A settings read failure is a server problem, not a missing
		// endpoint: answer 500 (distinctly logged) so the spoke retries a
		// transient SQLITE_BUSY instead of backing off a phantom route.
		h.opts.Log.Printf("fed: connect role gate: settings read: %v", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"federation settings unavailable"}}`))
		return
	}
	if f.Role != store.FedRoleHub {
		// Not a hub right now: pretend the endpoint does not exist
		// (standalone/spoke must not advertise a federation surface).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
		return
	}
	// InsecureSkipVerify: the client is a server, not a browser — it
	// sends no Origin header. The fed- bearer token is the authenticator
	// (PeerAuth already checked it); cross-site WS hijacking does not
	// apply to a non-cookie auth surface.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		h.opts.Log.Printf("fed: accept peer %d: %v", peer.ID, err)
		return
	}
	// Bound the socket BEFORE the handshake read: NewConn's own
	// SetReadLimit only lands after the handshake, so without this an
	// oversized hello is buffered in full (#71).
	ws.SetReadLimit(ReadLimit)
	ver, err := h.handshake(ws, peer, f.FedName)
	if err != nil {
		h.opts.Log.Printf("fed: handshake peer %d: %v", peer.ID, err)
		return
	}
	// Version awareness (plan 2026-11-25-version-awareness): a spoke newer
	// than this hub means THIS server is the old one — an operator-visible
	// error line (the dashboard mirrors it as the red banner). A spoke
	// older than the hub is only a Federation-page note, so it logs as a
	// plain info line.
	switch st := version.State(h.version, ver); st {
	case version.Newer:
		h.opts.Log.Printf("VERSION WARNING: spoke %q runs %s, newer than this server (%s) - update this relay", peer.Name, ver, h.version)
	case version.Older:
		h.opts.Log.Printf("fed: spoke %q runs %s, older than this server (%s)", peer.Name, ver, h.version)
	}
	// Per-connection opts: Touch is this peer's bookkeeping closure, so
	// h.opts itself is never mutated (concurrent connects share it). It
	// doubles as the revocation sweep: at most once per TouchThrottle it
	// revalidates the peer row — gone, disabled, or owner disabled closes
	// the channel with "revoked". That catches revocations that did not
	// come through the kick endpoints (e.g. a user disabled via the
	// admin users API). Touch only runs from the read pump, which starts
	// after conn is assigned.
	opts := h.opts
	var conn *Conn
	opts.Touch = func() {
		exists, enabled, ownerDis, err := store.PeerAuthState(h.db, peer.ID)
		if err != nil {
			h.opts.Log.Printf("fed: revalidate peer %d: %v", peer.ID, err)
			return // transient DB error: keep the channel, retry next sweep
		}
		if !exists || !enabled || ownerDis {
			conn.Close(websocket.StatusPolicyViolation, "revoked")
			return
		}
		if err := store.TouchPeer(h.db, peer.ID, time.Now().UTC().Format(time.RFC3339), ver); err != nil {
			h.opts.Log.Printf("fed: touch peer %d: %v", peer.ID, err)
		}
	}
	// Link latency (ticket #54): every pong this channel's read pump matches
	// to one of our pings lands a sample in the hub's ring for this peer.
	opts.RTT = func(d time.Duration) { h.rtts.record(peer.ID, time.Now().UTC(), d) }
	conn = NewConn(ws, opts)
	e := &entry{conn: conn, info: PeerInfo{
		PeerID: peer.ID, Name: peer.Name, Version: ver,
		ConnectedAt: time.Now(),
	}}
	if h.attach != nil {
		h.attach(conn, peer)
	}
	h.register(e)
	// Post-register role re-check: the role gate ran before the upgrade, but
	// a PUT /federation landing during the handshake must not leave a live
	// channel on a relay that is no longer a hub. Reload's CloseAll may race
	// with this registration (entry not yet present), so self-close here.
	// A failed settings read KEEPS the channel — same contract as the Touch
	// sweep: a transient SQLITE_BUSY must not disconnect a healthy peer,
	// and a real transition CloseAll's the channel anyway.
	if f2, err := store.GetFederationSettings(h.db); err != nil {
		h.opts.Log.Printf("fed: post-register role check peer %d: %v", peer.ID, err)
	} else if f2.Role != store.FedRoleHub {
		h.unregister(peer.ID, conn)
		conn.Close(websocket.StatusPolicyViolation, "role changed")
		return
	}
	// The handler may return while the channel lives: Accept hijacked the
	// connection, so net/http will not close it on handler exit, and the
	// pumps run on their own context (never r.Context(), which dies with
	// the request).
	go func() {
		conn.Serve(context.Background())
		h.unregister(peer.ID, conn)
	}()
}

// handshake reads+validates hello and replies hello_ack, using raw socket
// reads: the Conn pumps only start afterwards, so exactly one frame is
// consumed here. It returns the spoke's reported version, sanitized at this
// seam (#82). fedName is the hub's federation name from the settings the
// role gate already read (ticket #23; empty when unset — the field is then
// omitted).
//
// The hello read runs on its own goroutine rather than a context timeout:
// cancelling a pending websocket.Read tears the socket down without a
// close frame, and the contract is a proper 1008 close on timeout.
func (h *Hub) handshake(ws *websocket.Conn, peer *store.Peer, fedName string) (string, error) {
	type readRes struct {
		data []byte
		err  error
	}
	reads := make(chan readRes, 1)
	go func() {
		_, data, err := ws.Read(context.Background())
		reads <- readRes{data, err}
	}()
	var data []byte
	select {
	case r := <-reads:
		if r.err != nil {
			_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
			// Keep the cause (scan-3 #138): r.err distinguishes a transport
			// failure, a read-limit kill (the oversized-hello case #71 the
			// SetReadLimit above guards) and a plain disconnect — every
			// other handshake failure below preserves its cause too, and
			// ServeConn only logs this string, so nothing depends on the
			// bare constant.
			return "", fmt.Errorf("hello not received: %w", r.err)
		}
		data = r.data
	case <-time.After(h.opts.HelloTimeout):
		// Close unblocks the pending read (after its internal handshake
		// wait), so it goes from a goroutine.
		go func() { _ = ws.Close(websocket.StatusPolicyViolation, "hello required") }()
		return "", errors.New("hello timeout")
	}
	f, err := Decode(data)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
		return "", err
	}
	hello, ok := f.(*Hello)
	if !ok {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
		return "", errors.New("first frame is not hello")
	}
	if hello.Proto != Protocol {
		_ = ws.Close(websocket.StatusProtocolError, "proto mismatch")
		return "", errors.New("proto mismatch")
	}
	ack, err := Encode(&HelloAck{T: THelloAck, Proto: Protocol,
		Name: h.name, Version: h.version, FedName: fedName,
		// #151: echo the hub-side identity this spoke's token maps to, so the
		// spoke can recognise its own owner in the fed_user stamp of a served
		// row and keep that traffic out of its fairness ledger. The peer row
		// is resolved by token auth before the upgrade and its owner is part
		// of that lookup (a disabled owner's token is already dead), so this
		// is a local read of a value the hub already meters against — nothing
		// the spoke sent is echoed back.
		PeerOwner: peer.OwnerName})
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "encode ack")
		return "", err
	}
	wctx, wcancel := context.WithTimeout(context.Background(), h.opts.WriteTimeout)
	defer wcancel()
	if err := ws.Write(wctx, websocket.MessageText, ack); err != nil {
		// The socket is hijacked — net/http will not close it on handler
		// exit, so an abandoned handshake must close it explicitly.
		_ = ws.Close(websocket.StatusInternalError, "ack write failed")
		return "", err
	}
	// The spoke's reported version is remote-controlled: sanitize at this
	// seam so every sink — the peers row, the connect/version-warning logs,
	// PeerInfo (admin page) and the version.State compare — sees one
	// bounded, single-line value (#82, mirroring the remote side).
	// Version bookkeeping starts here; the Conn's throttled Touch keeps
	// last_seen fresh while the channel lives.
	ver := SanitizeVersion(hello.Version)
	if err := store.TouchPeer(h.db, peer.ID, time.Now().UTC().Format(time.RFC3339), ver); err != nil {
		h.opts.Log.Printf("fed: touch peer %d: %v", peer.ID, err)
	}
	return ver, nil
}

// register installs e, replacing (and closing) any previous channel for
// the same peer: a spoke restart takes over immediately instead of
// leaving the hub waiting for the dead socket's pong timeout.
//
// The liveness event fires UNDER h.mu so online/offline events deliver in
// registry order (an old channel's exit must not mark a freshly replaced
// peer offline behind the new registration's back). The handler contract
// is therefore: cheap, no Hub re-entry, no manager-lock inversion — see
// Manager.peerEvent.
func (h *Hub) register(e *entry) {
	h.mu.Lock()
	old := h.entries[e.info.PeerID]
	h.entries[e.info.PeerID] = e
	if h.onEvent != nil {
		h.onEvent(e.info.PeerID, true)
	}
	h.mu.Unlock()
	if old != nil && old.conn != e.conn {
		go old.conn.Close(websocket.StatusPolicyViolation, "replaced")
	}
}

// unregister drops the peer only if the entry is still this conn — a
// replacement must not be evicted by the old channel's exit. The liveness
// event fires only on a real removal (and, like register, under h.mu for
// delivery order): a replaced peer stays online, and the old channel's
// exit must not mark it offline.
func (h *Hub) unregister(peerID int64, c *Conn) {
	h.mu.Lock()
	e, ok := h.entries[peerID]
	removed := ok && e.conn == c
	if removed {
		delete(h.entries, peerID)
		if h.onEvent != nil {
			h.onEvent(peerID, false)
		}
	}
	h.mu.Unlock()
}
