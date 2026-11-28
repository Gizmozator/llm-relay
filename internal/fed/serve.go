// The inbound tunnel: serving tunneled frames (plan 2026-11-22-relay-federation,
// task 3). Every ReqFrame is answered on its own goroutine (handlers run on
// the read pump and must never block it) against this relay's own /v1
// pipeline, with a proxy.FedServe identity injected:
//
//   - Hub, TargetPeer=0: serve as the requesting peer's OWNER user (the
//     hub meters the traffic against its own account, stamped
//     fed_direction='consumed' — counterparty = the hosting peer when
//     the resolved member is synthetic, NULL when hub hardware served;
//     the pipeline mirrors the served row for synthetic members). The
//     sharing gate (403) and the loop-guard member exclusion run
//     inside the pipeline off OriginPeer.
//   - Hub, TargetPeer=A: transit — forward to A with the requester's
//     hub-side identity stamped on FedUser, never back to the origin,
//     and pump A's answer frames on to the requester. A's channel slot is
//     held open for the duration, so transit respects A's in-flight cap
//     too. The hub meters transit from the pumped frames (consumed +
//     served pair, meterTransit) and gates it with the same fairness red
//     limit the proxy pipeline enforces (SetRedGate) — transit IS
//     consumption for A's hub-side owner.
//   - Spoke: local http(s) members only (LocalOnly: never re-forward to the
//     hub or another spoke), stored backend keys applied locally by the
//     normal proxy path, served rows stamped fed_direction='served' with
//     the hub-stamped FedUser.
//
// CancelFrame aborts the served request's context on either side; the hub
// forwards cancels along the transit path.
package fed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"llm-relay/internal/pricing"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// attachChannel wires the task-3 handlers onto a live channel. peer is the
// authenticated hub-side peer (nil on a spoke's channel to its hub); connID
// is the spoke's hub-connection row this channel rides (0 on a hub channel).
func (m *Manager) attachChannel(c *Conn, peer *store.Peer, connID int64) {
	c.On(TCatalog, func(c *Conn, f Frame) { m.onCatalog(c, peer, connID, f) })
	// Status frames flow hub→spoke ONLY: a peer that could push
	// status{victim} would flip another peer's materialized backend at the
	// hub, so hub-side channels register no handler and the pump ignores
	// the frame (unknown-to-this-channel types are dropped, not fatal).
	if peer == nil {
		c.On(TStatus, func(c *Conn, f Frame) { m.onStatus(c, connID, f) })
		// Notices flow hub→spoke ONLY (ticket #51): a peer channel
		// registers no handler, so a spoke trying to push a "hub set" at
		// the hub is dropped as unknown-to-this-channel (and the hub-side
		// store would ignore it anyway — the cache is conn-tagged).
		c.On(TNotices, func(c *Conn, f Frame) { m.onNotices(c, connID, f) })
	}
	c.On(TReq, func(c *Conn, f Frame) { m.onReq(c, peer, connID, f) })
	c.On(TCancel, func(c *Conn, f Frame) { m.onCancel(f) })
}

// ------------------------------------------------------------- catalog/status

func (m *Manager) onCatalog(c *Conn, peer *store.Peer, connID int64, f Frame) {
	cat, ok := f.(*Catalog)
	if !ok {
		return
	}
	// Role/channel re-check before touching the DB: a dying channel's pump
	// can dispatch a queued frame shortly after a Reload purged every
	// synthetic row (role transition) or a reconnect replaced the channel;
	// re-materializing from that stale frame would resurrect pruned rows on
	// an instance that no longer speaks this direction.
	switch {
	case peer != nil && m.currentRole() != store.FedRoleHub:
		m.opts.Log.Printf("fed: catalog from peer %d dropped: no longer hub", peer.ID)
		return
	case peer != nil && m.hub.connFor(peer.ID) != c:
		m.opts.Log.Printf("fed: catalog from peer %d dropped: channel replaced", peer.ID)
		return
	case peer == nil && m.currentRole() != store.FedRoleSpoke:
		m.opts.Log.Printf("fed: catalog from hub dropped: no longer spoke")
		return
	case peer == nil && c != m.spokeConnFor(connID):
		m.opts.Log.Printf("fed: catalog on replaced channel (conn %d) dropped", connID)
		return
	}
	if peer != nil {
		// Hub side: a spoke's own catalog. Keep it in memory (relay source
		// for the other spokes) and materialize the peer:// backend.
		m.cats.set(peer.ID, cat.Models)
		m.mat.peerBackend(peer.ID, peer.Name, cat)
		// Other spokes must see the new entries (and stale ones pruned).
		m.cats.changed()
		return
	}
	// Spoke side: a frame of one hub's merged catalog (origin-labeled),
	// namespaced with that connection's slug.
	m.mat.hubFrame(connID, m.spokeSlug(connID), cat)
}

func (m *Manager) onStatus(c *Conn, connID int64, f Frame) {
	st, ok := f.(*Status)
	if !ok {
		return
	}
	// Role/channel re-check before touching the DB — the same guard
	// onCatalog runs (scan-2 #40): a dying channel's pump can dispatch a
	// queued status frame shortly after a Reload purged every synthetic
	// row or a reconnect replaced the channel, and the flip would land on
	// rows (or a namespace) this instance no longer speaks.
	switch {
	case m.currentRole() != store.FedRoleSpoke:
		m.opts.Log.Printf("fed: status from hub dropped: no longer spoke")
		return
	case c != m.spokeConnFor(connID):
		m.opts.Log.Printf("fed: status on replaced channel (conn %d) dropped", connID)
		return
	}
	// Only spokes receive these (the hub is the broadcaster): a peer went
	// online/offline — flip its synthetic backend. Rows stay for id
	// stability. On a spoke the relayed peer rides THIS connection
	// (peer://c<conn>.<peer>), so the flip is connection-scoped.
	m.mat.connPeerOnline(connID, st.PeerID, st.Online)
}

// ------------------------------------------------------------- request serving

// servedWriter is an http.ResponseWriter that emits res/res_body/res_end
// frames: WriteHeader becomes the Res head, every Write becomes one (or
// more) ResBody chunk(s) at MaxBody granularity, and the handler returning
// is the ResEnd. Flush is a no-op — each Write already ships.
type servedWriter struct {
	id     string
	send   func(Frame) error
	header http.Header
	once   sync.Once
	bad    bool
}

func (w *servedWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *servedWriter) WriteHeader(code int) {
	w.once.Do(func() {
		if err := w.send(&Res{T: TRes, ID: w.id, Status: code,
			Headers: ResponseHeaders(w.header)}); err != nil {
			w.bad = true
		}
	})
}

func (w *servedWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.bad {
		return 0, ErrClosed
	}
	n := len(p)
	for len(p) > 0 {
		c := min(len(p), MaxBody)
		if err := w.send(&ResBody{T: TResBody, ID: w.id, Data: p[:c]}); err != nil {
			w.bad = true
			return 0, err
		}
		p = p[c:]
	}
	return n, nil
}

func (w *servedWriter) Flush() {}

// onReq handles a tunneled request on the receiving side. connID is the
// spoke's hub-connection row the request arrived on (0 on a hub channel).
func (m *Manager) onReq(c *Conn, peer *store.Peer, connID int64, f Frame) {
	req, ok := f.(*Req)
	if !ok {
		return
	}
	if len(req.Body) > MaxBody {
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID,
			Error: fmt.Sprintf("request body %d bytes over the %d cap", len(req.Body), MaxBody)})
		return
	}
	// OriginPeer is RECEIVER-derived, never sender-supplied: on a hub
	// channel the origin is ALWAYS the authenticated peer (a spoke must not
	// be able to claim another peer's id on the frame and inherit that
	// peer's sharing rights), and on a spoke channel the counterparty is
	// the hub → 0. Transit stamps the onward origin at the hub
	// (transitFrame), where it is trustworthy.
	var origin int64
	if peer != nil {
		origin = peer.ID
	}
	switch {
	case req.TargetPeer == 0:
		go m.serveFrame(c, peer, origin, connID, req)
	case peer != nil && req.TargetPeer == peer.ID:
		// Loop guard: never route a request back to where it came from.
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "loop guard: request returned to its origin"})
	case peer != nil:
		go m.transitFrame(peer.ID, origin, req)
	default:
		// A spoke never transits (it has no other spokes).
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "spoke cannot transit requests"})
	}
}

// serveFrame runs one tunneled request through the local /v1 pipeline and
// pumps the answer back as frames on c. connID is the spoke's hub-connection
// row the request arrived on (0 on a hub channel), stamped on the served row.
func (m *Manager) serveFrame(c *Conn, peer *store.Peer, origin int64, connID int64, req *Req) {
	handler := m.serveHandler()
	if handler == nil {
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "federation serving not wired"})
		return
	}
	// Only the model pipeline is exposed to the federation; the connect
	// endpoints and MCP live on the same mux but are not for tunneling.
	if !strings.HasPrefix(req.Path, "/v1/") {
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "path not served over the federation"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	// The channel dying aborts everything it was serving: a generation
	// must not keep burning an upstream into a socket that can no longer
	// deliver it. (Close also cancels every served ctx at shutdown.)
	watchStop := make(chan struct{})
	go func() {
		select {
		case <-c.Done():
			cancel()
		case <-watchStop:
		}
	}()
	if !m.registerServed(req.ID, cancel) {
		close(watchStop)
		cancel()
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "federation serving shutting down"})
		return
	}
	defer func() {
		close(watchStop)
		m.unregisterServed(req.ID)
		cancel()
	}()

	fs := &proxy.FedServe{OriginPeer: origin}
	if peer != nil {
		// Hub side: meter against the peer's owner user with a synthetic
		// key (usage_log.api_key_id has no FK); the row is the peer's
		// account CONSUMING capacity — fed_peer_id = the hosting peer
		// when the resolved member is synthetic, NULL when hub hardware
		// served (the hub has no peer row for itself; see proxy.fedOf).
		owner, err := store.UserByID(m.db, peer.OwnerUserID)
		if err != nil {
			m.opts.Log.Printf("fed: peer %d owner lookup: %v", peer.ID, err)
			_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "peer owner unavailable"})
			return
		}
		fs.User = owner
		fs.Key = &store.APIKey{ID: 0, Name: "federation"}
		fs.FedDirection = proxy.FedConsumed
	} else {
		// Spoke side: the federation user identity meters this box's
		// SERVED rows; the hub-stamped consumer name rides the frame
		// (fed_user) so the spoke can say who it served without ever
		// seeing a spoke-local username from anyone else. Local engines
		// only.
		fs.User = &store.User{ID: 0, Username: "federation", PriceMultiplier: 1}
		fs.Key = &store.APIKey{ID: 0, Name: "federation"}
		fs.LocalOnly = true
		fs.FedDirection = proxy.FedServed
		fs.FedUser = req.FedUser
		fs.FedConnID = connID
	}

	// The query string rides its own frame field: re-attach it so handlers
	// that read r.URL.Query() see what the original client sent. The gates
	// above key off Path alone, so routing is unaffected.
	target := "http://federation" + req.Path
	if req.Query != "" {
		target += "?" + req.Query
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, target,
		bytes.NewReader(req.Body))
	if err != nil {
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: "bad request: " + err.Error()})
		return
	}
	// Peer-supplied headers go through the receiver-side filter (see
	// WireRequestHeader): they are applied verbatim otherwise, and a
	// malicious peer could smuggle framing or inject credentials into the
	// local pipeline with them.
	httpReq.Header = WireRequestHeader(req.Headers)
	if httpReq.Header.Get("Content-Type") == "" && len(req.Body) > 0 {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq = httpReq.WithContext(proxy.WithFedServe(httpReq.Context(), fs))
	// A recorded request needs a RemoteAddr-shaped value; the recorder only
	// stores it, so a fixed federation marker is honest and leak-free.
	httpReq.RemoteAddr = "federation:0"

	w := &servedWriter{id: req.ID, send: c.Send}
	defer func() {
		if r := recover(); r != nil {
			m.opts.Log.Printf("fed: served request %s panicked: %v", req.ID, r)
			_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID, Error: fmt.Sprintf("internal error: %v", r)})
			return
		}
		// Handler returned without a head: mirror net/http's 204 rule so the
		// requester sees a real response instead of a bare ResEnd (ticket
		// #39; once-guarded, no-op when the handler wrote anything).
		w.WriteHeader(http.StatusNoContent)
		_ = c.Send(&ResEnd{T: TResEnd, ID: req.ID})
	}()
	handler.ServeHTTP(w, httpReq)
}

// rewriteWireName replaces the JSON "model" field of a forwarded body.
// Other fields ride verbatim (raw values, re-marshaled): engines only
// consume the JSON semantically, byte stability is not part of the wire
// contract. Returns the original body on any parse or marshal failure.
func rewriteWireName(body []byte, name string) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	if _, ok := obj["model"]; !ok {
		return body
	}
	mb, err := json.Marshal(name)
	if err != nil {
		return body
	}
	obj["model"] = mb
	nb, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return nb
}

// transitFrame forwards a spoke→spoke request onward (hub side): the frame
// keeps its id, gains the requester's hub-side identity (FedUser), and the
// answer frames are pumped back to the requesting channel. A's in-flight
// slot is held by OpenRequest, so transit respects the target's cap.
//
// Transit bypasses the proxy pipeline, so the hub meters it here from the
// frames it pumps: a consumed row (A's account spent B's capacity) and a
// served row (B served A), both with the token counts parsed out of the
// response — the same counts B meters on its own served row.
func (m *Manager) transitFrame(fromPeer, origin int64, req *Req) {
	// Defense in depth (scan-2 #41): transitFrame runs on its own
	// goroutine — outside dispatch's recover — and parses peer data. Every
	// parse on these paths is panic-free by construction, but a panic must
	// not take the process: answer the requester with an honest error and
	// unwind whatever was already registered/held.
	var release func() // the target's in-flight slot, once OpenRequest holds it
	defer func() {
		if r := recover(); r != nil {
			m.opts.Log.Printf("fed: transit %s panicked: %v\n%s", req.ID, r, debug.Stack())
			m.unregisterTransit(req.ID)
			if release != nil {
				release()
			}
			_ = m.hub.Send(fromPeer, &ResEnd{T: TResEnd, ID: req.ID,
				Error: fmt.Sprintf("internal error: %v", r)})
		}
	}()
	if origin == req.TargetPeer {
		_ = m.hub.Send(fromPeer, &ResEnd{T: TResEnd, ID: req.ID,
			Error: "loop guard: request returned to its origin"})
		return
	}
	// Register BEFORE any DB read: a Cancel dispatched on the requester's
	// pump while this goroutine sits in the red-limit/owner/ResolveTarget
	// reads (each can wait the full busy_timeout on a contended lock) must
	// find the route — takeTransit missing means onCancel silently drops
	// the cancel and the target generates into a gone requester. The route
	// flag covers the pre-forward arrival (the target drops a Cancel for a
	// request it has not seen); the re-check after the Send re-forwards it
	// in order. Unregister on every early refusal below: nothing is in
	// flight then.
	route := m.registerTransit(req.ID, req.TargetPeer)
	// Fairness red limit (ticket #26 review): transit IS consumption —
	// meterTransit charges the consumed row to exactly this account (the
	// origin peer's hub-side owner), so the hub's own limit must gate it
	// too or spoke→spoke traffic would bypass the gate the hub enforces on
	// its own /v1. Blocked → the standard error-frame refusal (same idiom
	// as the loop guard / OpenRequest failures) and NO metering, matching
	// handle()'s 429-writes-no-row behavior. A failed owner lookup fails
	// open (same rule as the attribution below).
	m.mu.Lock()
	gate := m.redGate
	m.mu.Unlock()
	if gate != nil {
		if p, err := store.PeerByID(m.db, fromPeer); err != nil {
			m.opts.Log.Printf("fed: transit red-limit owner lookup peer %d: %v", fromPeer, err)
		} else if p.OwnerUserID > 0 {
			if retry, blocked := gate(p.OwnerUserID); blocked {
				m.unregisterTransit(req.ID)
				_ = m.hub.Send(fromPeer, &ResEnd{T: TResEnd, ID: req.ID,
					Error: fmt.Sprintf("fairness red limit reached: retry in %d s", int(retry.Seconds()))})
				return
			}
		}
	}
	ch, rel, err := m.hub.OpenRequest(req.TargetPeer, req.ID)
	if err != nil {
		m.unregisterTransit(req.ID)
		_ = m.hub.Send(fromPeer, &ResEnd{T: TResEnd, ID: req.ID, Error: err.Error()})
		return
	}
	release = rel
	fwd := *req
	// The target derives the origin from the channel it arrives on (the
	// hub), so OriginPeer on the wire is decorative — cleared, not
	// trusted. Attribution rides FedUser instead: the origin peer's owner
	// name, which only the hub can stamp.
	//
	// Clear the spoke-supplied FedUser FIRST. fwd is a copy of the inbound
	// frame, so if peerOwnerName fails (peer row deleted, transient DB
	// error) leaving the field set would forward the requesting spoke's own
	// string verbatim to the target — which stamps it as the consumer it
	// bills/audits (serveFrame's spoke branch: fs.FedUser = req.FedUser).
	// That lets a spoke forge the identity it is metered under. Clearing
	// first means a failed lookup transits with an empty (honest "unknown")
	// attribution rather than a forged one; we do not fail the request
	// closed so a transient lookup blip cannot deny legitimate transit.
	fwd.OriginPeer = 0
	fwd.FedUser = ""
	if name, err := m.peerOwnerName(fromPeer); err == nil {
		fwd.FedUser = name
	} else {
		m.opts.Log.Printf("fed: transit attribution peer %d: %v", fromPeer, err)
	}
	// From the target's view this is a serve-here request: the routing
	// hop is over (and a spoke would reject a non-zero TargetPeer — it has
	// nobody to transit to).
	fwd.TargetPeer = 0
	// Hub-side global naming, transit mirror of the proxy's upstreamFor:
	// the requester addressed the row by its GLOBAL name (the one string
	// every box agrees on), but the target spoke serves it under its own
	// catalog name — the alias the hub carries on its materialized row.
	// Rewrite the last hop's body so the origin resolves it local-first.
	// Fails open: an unparseable body or unresolvable name rides unchanged
	// and the target's own 404 stays honest.
	var peek struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(req.Body, &peek) == nil && peek.Model != "" {
		if tgt, err := store.ResolveTarget(m.db, peek.Model); err == nil && tgt.Kind == store.TargetModel &&
			tgt.Model != nil && tgt.Model.Alias != "" && tgt.Backend != nil {
			if _, _, syn := store.SyntheticBaseURL(tgt.Backend.BaseURL); syn {
				fwd.Body = rewriteWireName(req.Body, tgt.Model.Alias)
			}
		}
	}
	mt := &transitMeter{start: time.Now(), path: req.Path, reqBody: req.Body}
	if err := m.hub.Send(req.TargetPeer, &fwd); err != nil {
		m.unregisterTransit(req.ID)
		release()
		_ = m.hub.Send(fromPeer, &ResEnd{T: TResEnd, ID: req.ID, Error: err.Error()})
		return
	}
	if route.canceled.Load() {
		// A Cancel arrived while the reads above were still running (or it
		// raced the Send): the target dropped it — the request had not
		// arrived yet — so forward it now. The fed channel is ordered: this
		// Cancel lands behind the request frame and the target unwinds the
		// stream exactly as it would for a mid-stream cancel.
		_ = m.hub.Send(req.TargetPeer, &Cancel{T: TCancel, ID: req.ID})
	}
	from := m.hub.connFor(fromPeer)
	// ch was opened on the TARGET's Conn, and a request channel receives no
	// sentinel when its Conn dies (OpenRequest contract: consumers watch
	// Done). If the target's channel drops mid-stream nothing can ever
	// arrive on ch again — without this handle the pump blocks forever and
	// leaks the goroutine, the target's in-flight slot and the transit
	// registration. Captured ONCE: a later reconnect swaps the Conn, and
	// the death that matters is the one on the channel that owns ch.
	targetDone := m.hub.connDone(req.TargetPeer)
	// Captured ONCE for exactly the same reason (scan-2 #43): a requester
	// reconnect swaps a fresh open channel into the registry, and a
	// per-iteration re-resolve would watch the NEW channel — the death
	// branch would stop firing and the target would keep generating into
	// nobody until its own timeout. And taken from the SAME Conn as `from`
	// (ocr #48-low7): a second registry lookup could land on a reconnect
	// that slipped in between the two, pairing the dying `from` with the
	// NEW channel's open Done — the death branch would then never fire and
	// the pump would park until the target's own timeout.
	var fromDone <-chan struct{}
	if from != nil {
		fromDone = from.Done()
	} else {
		fromDone = m.hub.connDone(fromPeer) // requester already gone: already closed
	}
	go m.pumpTransit(from, fromPeer, req, ch, targetDone, fromDone, mt, release)
}

// pumpTransit is the transit answer pump (see transitFrame): it copies the
// target's frames back to the requester until the stream ends, a channel
// dies, or a Send proves the requester gone. Split out of the goroutine so
// its panic guard is testable; the deferred cleanup (unregister + release)
// runs on every exit, panic included.
func (m *Manager) pumpTransit(from *Conn, fromPeer int64, req *Req, ch <-chan Frame,
	targetDone, fromDone <-chan struct{}, mt *transitMeter, release func()) {
	defer func() {
		m.unregisterTransit(req.ID)
		release()
	}()
	// Same defense in depth as transitFrame's (#41): the pump parses peer
	// frames off ch; a panic must end THIS stream honestly, not the
	// process. Runs before the cleanup defer above (LIFO).
	defer func() {
		if r := recover(); r != nil {
			m.opts.Log.Printf("fed: transit pump %s panicked: %v\n%s", req.ID, r, debug.Stack())
			if from != nil && !from.Closed() {
				_ = from.Send(&ResEnd{T: TResEnd, ID: req.ID,
					Error: fmt.Sprintf("internal error: %v", r)})
			}
			_ = m.hub.Send(req.TargetPeer, &Cancel{T: TCancel, ID: req.ID})
		}
	}()
	for {
		select {
		case f := <-ch:
			switch fr := f.(type) {
			case *Res:
				mt.status = fr.Status
				mt.stream = strings.Contains(headersFrom(fr.Headers).Get("Content-Type"), "text/event-stream")
			case *ResBody:
				mt.feed(fr.Data)
			case *ResEnd:
				if fr.Error == "" {
					m.meterTransit(fromPeer, req.TargetPeer, mt)
				}
			}
			_, done := f.(*ResEnd)
			if from == nil || from.Closed() || from.Send(f) != nil {
				// The requester vanished mid-stream: stop the target
				// from generating into the void (a clean ResEnd means
				// the answer was complete, nothing to abort).
				if !done {
					_ = m.hub.Send(req.TargetPeer, &Cancel{T: TCancel, ID: req.ID})
				}
				return
			}
			if done {
				return
			}
		case <-fromDone:
			// The requester died mid-flight: tell the target to stop.
			_ = m.hub.Send(req.TargetPeer, &Cancel{T: TCancel, ID: req.ID})
			return
		case <-targetDone:
			// The target died mid-flight: ch is dead, so close the
			// requester's stream with an error instead of hanging it
			// (and release the slot via the deferred cleanup).
			if from != nil && !from.Closed() {
				_ = from.Send(&ResEnd{T: TResEnd, ID: req.ID,
					Error: "federation: target peer channel lost"})
			}
			return
		}
	}
}

// transitMeter captures what the hub needs to meter one transit request:
// the response head (status, stream-ness) and a tail-capped copy of the
// body (usage payloads ride the END of both JSON bodies and SSE streams,
// so keeping the tail is enough and a long stream stays bounded).
type transitMeter struct {
	start   time.Time
	path    string
	reqBody []byte
	status  int
	stream  bool
	tail    tailWindow
}

const transitMeterCap = 512 << 10

func (mt *transitMeter) feed(p []byte) { mt.tail.feed(p) }

// tailWindow keeps the last transitMeterCap bytes of a stream. The window
// SLIDES: usage payloads ride the END of the body, so the last cap bytes
// are what matters. (An early return once the window was full would freeze
// it at the FIRST cap bytes — responses over the cap then never carry their
// usage tail and go unmetered.)
//
// Growth is amortized O(1) per byte: the buffer fills linearly to the cap,
// then writes into a fixed ring — every chunk byte is copied exactly once
// and only the final read linearizes. The previous shape (append, then
// re-slice the window into a fresh cap-sized array on every overflow)
// reallocated and re-copied the whole 512 KiB window for every chunk past
// the cap: O(chunks×cap) churn on every spoke→spoke stream.
type tailWindow struct {
	buf  []byte // grows to cap, then stays exactly cap bytes (the ring)
	pos  int    // next ring write offset (meaningful once full)
	full bool
}

func (w *tailWindow) feed(p []byte) {
	for len(p) > 0 {
		if !w.full {
			if len(w.buf) < transitMeterCap {
				n := min(len(p), transitMeterCap-len(w.buf))
				w.buf = append(w.buf, p[:n]...)
				p = p[n:]
				continue
			}
			w.buf = w.buf[:transitMeterCap]
			w.full = true
			w.pos = 0
		}
		if len(p) >= transitMeterCap {
			// A chunk bigger than the window: only its tail matters.
			copy(w.buf, p[len(p)-transitMeterCap:])
			w.pos = 0
			return
		}
		n := copy(w.buf[w.pos:], p)
		if n < len(p) {
			copy(w.buf, p[n:])
		}
		w.pos = (w.pos + len(p)) % transitMeterCap
		return
	}
}

// bytes linearizes the window into a fresh slice (the one full copy per
// request, done once at metering time).
func (w *tailWindow) bytes() []byte {
	if !w.full {
		return w.buf
	}
	out := make([]byte, transitMeterCap)
	n := copy(out, w.buf[w.pos:])
	copy(out[n:], w.buf[:w.pos])
	return out
}

// meterTransit writes the hub's double-entry pair for one completed
// spoke→spoke request: consumed (origin peer's owner account, counterparty
// = target host) and served (target's owner, counterparty = target host —
// the uniform host stamp — fed_user = origin owner name, what the target's
// own served row will carry). Costs
// are nominal (no user multiplier): the fairness ledger compares capacity,
// not billed money.
func (m *Manager) meterTransit(fromPeer, targetPeer int64, mt *transitMeter) {
	endpoint := fedEndpointFor(mt.path)
	if endpoint == "" {
		return // not a metered endpoint (defensive: serveFrame gates /v1/*)
	}
	var tok pricing.Tokens
	var ok bool
	if mt.stream {
		tok, ok = proxy.StreamUsage(endpoint, mt.tail.bytes())
	} else {
		tok, ok = proxy.ExtractUsage(endpoint, mt.tail.bytes())
	}
	if !ok {
		m.opts.Log.Printf("fed: transit %s: no usage in response, no ledger rows", mt.path)
		return
	}
	var in struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(mt.reqBody, &in); err != nil || in.Model == "" {
		m.opts.Log.Printf("fed: transit %s: request model name unreadable, no ledger rows", mt.path)
		return
	}
	mdl, err := store.FedPeerModel(m.db, targetPeer, in.Model)
	if err != nil || mdl == nil {
		m.opts.Log.Printf("fed: transit %s: no materialized row for %q on peer %d: %v",
			mt.path, in.Model, targetPeer, err)
		return
	}
	fromP, err := store.PeerByID(m.db, fromPeer)
	if err != nil {
		m.opts.Log.Printf("fed: transit origin peer %d: %v", fromPeer, err)
		return
	}
	toP, err := store.PeerByID(m.db, targetPeer)
	if err != nil {
		m.opts.Log.Printf("fed: transit target peer %d: %v", targetPeer, err)
		return
	}
	fromU, err := store.UserByID(m.db, fromP.OwnerUserID)
	if err != nil {
		m.opts.Log.Printf("fed: transit origin owner: %v", err)
		return
	}
	toU, err := store.UserByID(m.db, toP.OwnerUserID)
	if err != nil {
		m.opts.Log.Printf("fed: transit target owner: %v", err)
		return
	}
	costs := pricing.Compute(mdl, tok)
	base := store.UsageEvent{
		TS:            time.Now().UTC().Format(time.RFC3339),
		KeyID:         0, // synthetic federation key (no FK)
		ClientIP:      "federation:0",
		Endpoint:      endpoint,
		ModelID:       mdl.ID,
		ModelRequ:     in.Model,
		ModelUpstream: mdl.UpstreamModel,
		Prompt:        tok.Prompt,
		Completion:    tok.Completion,
		Cached:        tok.Cached,
		CacheWrite:    tok.CacheWrite,
		CostIn:        costs.In,
		CostOut:       costs.Out,
		CostCache:     costs.Cache,
		CostWrite:     costs.Write,
		CostTotal:     costs.Total,
		Streamed:      mt.stream,
		Status:        mt.status,
		LatencyMS:     time.Since(mt.start).Milliseconds(),
	}
	consumed := base
	consumed.UserID = fromU.ID
	consumed.FedDirection = proxy.FedConsumed
	consumed.FedPeerID = &targetPeer
	served := base
	served.UserID = toU.ID
	served.FedDirection = proxy.FedServed
	served.FedPeerID = &targetPeer // uniform: a served row names the HOST it credits
	served.FedUser = fromU.Username
	if err := store.InsertUsage(m.db, &consumed); err != nil {
		m.opts.Log.Printf("fed: transit consumed row: %v", err)
	}
	if err := store.InsertUsage(m.db, &served); err != nil {
		m.opts.Log.Printf("fed: transit served row: %v", err)
	}
}

// fedEndpointFor maps a served path to the usage_log endpoint name
// (mirrors the proxy's own endpoint constants; "" = not metered).
func fedEndpointFor(path string) string {
	// Strip the query string AND any fragment before matching: the serve
	// gate is HasPrefix "/v1/" (serveFrame), so a sender-controlled path
	// like "/v1/chat/completions?x=1" or "...#frag" IS served (the mux
	// routes on the path and parks the rest in Fragment) — an exact match
	// here would return "" and meterTransit would silently skip the
	// fairness rows that served traffic must produce. Match the gate's
	// semantics: cut at the first delimiter of either kind.
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	switch path {
	case "/v1/chat/completions":
		return proxy.EpChat
	case "/v1/completions":
		return proxy.EpCompletions
	case "/v1/messages":
		return proxy.EpMessages
	case "/v1/embeddings":
		return proxy.EpEmbeddings
	}
	return ""
}

// transitRoute is one in-flight hub transit: the target a Cancel must
// follow, plus a flag saying a Cancel already arrived. A Cancel can land
// while transitFrame is still in its DB reads — the target drops a Cancel
// for a request it has not seen yet, so the flag lets transitFrame
// re-forward after the Send: the fed channel is ordered, the re-forward
// lands behind the request frame and the target unwinds it normally.
type transitRoute struct {
	target   int64
	canceled atomic.Bool
}

func (m *Manager) onCancel(f Frame) {
	cancel, ok := f.(*Cancel)
	if !ok {
		return
	}
	if fn := m.takeServed(cancel.ID); fn != nil {
		fn()
		return
	}
	// Transit cancel (hub side): forward along the path the request took,
	// and mark the route so a cancel that outran the forward is re-sent
	// once the request is on the wire (see transitRoute).
	if route := m.takeTransit(cancel.ID); route != nil {
		route.canceled.Store(true)
		_ = m.hub.Send(route.target, &Cancel{T: TCancel, ID: cancel.ID})
	}
}

// ------------------------------------------------------------- registries

// registerServed tracks a served request's cancel and counts it on the
// shutdown WaitGroup. It returns false once Close has begun shutdown: the
// caller must refuse the request rather than start work nobody will wait
// for (and adding to the WaitGroup during Close's Wait would be misuse).
func (m *Manager) registerServed(id string, cancel context.CancelFunc) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.servedShutdown {
		return false
	}
	m.served[id] = cancel
	m.servedWg.Add(1)
	return true
}

func (m *Manager) unregisterServed(id string) {
	m.mu.Lock()
	delete(m.served, id)
	m.mu.Unlock()
	m.servedWg.Done()
}

func (m *Manager) takeServed(id string) context.CancelFunc {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.served[id]
}

func (m *Manager) registerTransit(id string, target int64) *transitRoute {
	r := &transitRoute{target: target}
	m.mu.Lock()
	m.transit[id] = r
	m.mu.Unlock()
	return r
}

func (m *Manager) unregisterTransit(id string) {
	m.mu.Lock()
	delete(m.transit, id)
	m.mu.Unlock()
}

func (m *Manager) takeTransit(id string) *transitRoute {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transit[id]
}

// compile-time proof that the frame writer satisfies the ResponseWriter
// contract the proxy relies on (Header/Write/WriteHeader + optional Flusher).
var (
	_ http.ResponseWriter = (*servedWriter)(nil)
	_ http.Flusher        = (*servedWriter)(nil)
)
