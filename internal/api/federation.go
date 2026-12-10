// Federation HTTP surface (plan 2026-11-22-relay-federation, task 1):
// peer self-service + admin management, the federation settings pair, and
// the server-token middleware guarding /federation/*. The WS channel itself
// is task 2; FederationPing is a stub so the auth matrix is testable now.
package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"llm-relay/internal/auth"
	"llm-relay/internal/fed"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
	"llm-relay/internal/version"
)

// PeerAuth wraps a /federation/* handler requiring a valid server token
// (Bearer, same shape as the relay's sk- keys). Type scoping is structural:
// server tokens live in peers, API keys in api_keys — neither table can
// satisfy the other's lookup, so a client key can never enroll a peer and a
// server token can never proxy models. The peer rides to the handler as the
// third argument (the Claims pattern), not in the request context.
func (s *Server) PeerAuth(next func(w http.ResponseWriter, r *http.Request, p *store.Peer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Tier 1 (ticket #18): pre-auth per-source-IP bucket, shared with
		// /remote/v1/connect. Every attempt costs a hash + DB lookup
		// before the 401, so token guessing must not be free.
		//
		// #74: a successful auth used to Reset this bucket, which made the
		// bound per-valid-token instead of per-IP — one honest token used
		// once per 5 s kept the whole address's credits full while an
		// unlimited stream of failed lookups ran beside it (and any user
		// can mint their own fed- token). The IP bucket is now refilled by
		// time only, the way the peering gate (PeerConnectLimit) has always
		// been refilled. Honest reconnects still fit: a healthy peer holds
		// ONE long-lived channel and its dialer backs off (first retry
		// jittered 0.5–1 s, ladder capped at 60 s), so one peer draws well
		// under 0.2/s sustained. What the per-IP key does mean is that N
		// peers behind one address (NAT, one lab host) draw N credits at
		// once — a startup fan-out past the burst gets 429 + Retry-After and
		// those dialers simply back off and land a second or two later. No
		// peer is locked out; a drained address is waited out, which is what
		// Retry-After is for.
		key := ratelimit.SourceIP(r, s.TrustProxy)
		if ok, wait := s.connectLimiter().Allow(key, time.Now()); !ok {
			w.Header().Set("Retry-After", retryAfter(wait))
			writeErr(w, http.StatusTooManyRequests, "too many connect attempts, try again later")
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			writeErr(w, http.StatusUnauthorized, "authentication required")
			return
		}
		p, err := store.GetPeerByKeyHash(s.DB, auth.HashKey(tok))
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusUnauthorized, "invalid server token")
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "internal error")
		case !p.Enabled:
			// Known but disabled: distinct from "unknown" so an operator
			// debugging a disabled peer sees the real reason.
			writeErr(w, http.StatusForbidden, "peer disabled")
		default:
			next(w, r, p)
		}
	}
}

// FedController is the federation channel's control surface (implemented
// by *fed.Manager). The API layer talks to it through this interface only,
// so it stays free of the channel machinery.
type FedController interface {
	// Reload re-reads the federation settings and reconciles the spoke
	// dialer (start/stop); called after every successful settings PUT.
	// A non-nil error means the settings are stored but the live reconcile
	// failed (transient settings read, failed purge); the next PUT or a
	// restart retries it.
	Reload() error
	// ServeHub handles an authenticated connect request (role gate +
	// WS handshake + registry).
	ServeHub(w http.ResponseWriter, r *http.Request, p *store.Peer)
	// KickPeer drops a peer's live channel now (disable/rotate/delete
	// must not wait for the hub's revocation sweep).
	KickPeer(peerID int64, reason string)
	// CatalogChanged signals that this instance's shareable catalog may
	// have changed (model fed_visibility/enabled, backend-enabled, group
	// edits); the manager debounces and re-pushes to every live channel.
	CatalogChanged()
	// PeerRemoved tears down a deleted peer's materialized rows and
	// stops relaying its catalog (called after the peer row is deleted).
	PeerRemoved(peerID int64)
	// SyntheticOnline answers the health cache for a peer://hub://
	// backend: its health is the channel, there is nothing to probe.
	SyntheticOnline(b store.Backend) bool
	// Role reports the reconciled federation role ("hub"/"spoke"/
	// "standalone"); the stats endpoints shape their payload by it.
	Role() string
	// Online reports whether a peer's WS channel is live at this hub
	// (false on a standalone/spoke box — the registry is empty there).
	Online(peerID int64) bool
	// SpokeStatus reports the spoke's own channel: live? plus the hub's
	// hello_ack identity (empty when disconnected).
	SpokeStatus() (connected bool, hubName, hubVersion string)
	// ConnStatus reports ONE hub connection's spoke-side channel (ticket
	// #24: a spoke dials N hubs, each with its own live state).
	ConnStatus(connID int64) (connected bool, hubName, hubVersion string)
	// ConnRemoved drops a deleted hub connection's materialized rows and
	// its <slug>/-namespaced federated groups (the dialer is gone, so
	// nothing will re-materialize or re-prune them). The slug comes from
	// the caller because the connection row is already deleted.
	ConnRemoved(connID int64, slug string)
	// ConnStop stops one connection's live dialer now (the delete path
	// runs it before the reconcile so the purge cannot race a live re-push
	// even when the reconcile fails).
	ConnStop(connID int64)
	// VersionWarnings lists the version mismatches on live federation
	// channels (hub: its spokes; spoke: the hub), state relative to this
	// build. Empty when unwired or everything matches.
	VersionWarnings() []version.Warn
	// NoticesChanged signals that this hub's active notice set may have
	// moved (create/update/delete, expiry sweep); the manager debounces
	// and re-pushes the full set to every live spoke channel (ticket #51).
	// A spoke calling it is a role-check no-op: spoke notices never
	// travel up.
	NoticesChanged()
	// --- peering (ticket #46) ---
	// PeerLinkStatus reports one peering link's live channel: connected,
	// plus the partner's handshake identity (empty when disconnected).
	PeerLinkStatus(linkID int64) (connected bool, partnerName, partnerVersion string)
	// KickPeerLink drops a peering link's live channel now (config edit,
	// revoke — the revocation sweep is the backstop, not the mechanism).
	KickPeerLink(linkID int64, reason string)
	// PeerLinkStop stops a peering link's dialer goroutine now (delete/
	// update call it BEFORE the reconcile so a failed reconcile cannot
	// leave an orphan dialer redialing a deleted link's URL+token).
	PeerLinkStop(linkID int64)
	// PeerLinkShareChanged re-pushes a link's share list to its partner
	// immediately (the debounced catalog push only covers spokes).
	PeerLinkShareChanged(linkID int64)
	// PeerLinkRemoved drops a deleted link's materialized rows and its
	// partner-namespace federated groups (slug = PeerLinkSlug of the
	// partner name read BEFORE the link row was deleted) and stops
	// relaying its catalog to this hub's own spokes.
	PeerLinkRemoved(linkID int64, slug string)
	// PeerRTTSamples copies the hub's in-memory pong-RTT ring (ticket #54
	// link latency): samples at or after since, per peer id, oldest→newest.
	// Peers with no samples in the window are absent — a chart gap, never
	// a zero.
	PeerRTTSamples(since time.Time) map[int64][]fed.RTTSample
	// InflightLimit reports the effective per-channel in-flight cap (the
	// RELAY_PEER_MAX_INFLIGHT override when set, fed.MaxInflight otherwise)
	// so the perf page reports the ceiling the channels actually run (#135).
	InflightLimit() int
}

// catalogChanged tells the federation manager the shareable catalog may
// have moved (nil-safe when federation is not wired; a no-op cost on a
// standalone relay — the debounced push finds no channels to push to).
func (s *Server) catalogChanged() {
	if s.Fed != nil {
		s.Fed.CatalogChanged()
	}
}

// kickPeer drops the peer's live federation channel if one exists
// (nil-safe when the federation manager is not wired).
func (s *Server) kickPeer(id int64, reason string) {
	if s.Fed != nil {
		s.Fed.KickPeer(id, reason)
	}
}

// peerRemoved is the delete-side companion of kickPeer: drop the live
// channel AND the peer's materialized rows (nil-safe, see kickPeer).
func (s *Server) peerRemoved(id int64) {
	if s.Fed != nil {
		s.Fed.PeerRemoved(id)
	}
}

// FederationConnect serves GET /federation/v1/connect (relay port) behind
// PeerAuth: the fed- token is already verified here; the Manager applies
// the role gate (404 unless role=hub) and runs the WS upgrade + hello
// handshake (task 2).
func (s *Server) FederationConnect(w http.ResponseWriter, r *http.Request, p *store.Peer) {
	if s.Fed == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	s.Fed.ServeHub(w, r, p)
}

// FederationPing is the task-1 token-path probe, kept alongside the WS
// channel: a cheap way to verify a fed- token works without opening a
// channel (the connect endpoint cannot answer a plain GET).
func (s *Server) FederationPing(w http.ResponseWriter, r *http.Request, p *store.Peer) {
	writeJSON(w, http.StatusOK, map[string]any{
		"pong": true, "peer_id": p.ID, "peer_name": p.Name,
	})
}

// ---------------------------------------------------------------- self-service

// The peer shape both list endpoints return is store.Peer directly: the key
// hash never leaves the store; the raw token appears only in create/rotate
// responses.
// writePeerList stamps each row's version_state (this build vs the peer's
// last reported version, plan 2026-11-25-version-awareness) and writes the
// list envelope. "older" drives the small Federation-page note.
func (s *Server) writePeerList(w http.ResponseWriter, peers []store.Peer) {
	for i := range peers {
		peers[i].VersionState = version.State(s.Version, peers[i].Version)
	}
	writeJSON(w, http.StatusOK, map[string]any{"peers": peers})
}

// ListPeers serves GET /api/peers: the caller's own servers.
func (s *Server) ListPeers(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	peers, err := store.ListPeersByOwner(s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.writePeerList(w, peers)
}

// CreatePeer serves POST /api/peers {name}: mint a server token, show the
// raw string exactly once (the create response is the only place it exists).
func (s *Server) CreatePeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeErr(w, http.StatusBadRequest, "peer name required")
		return
	}
	// Same bound as every other user-supplied federation name (#135):
	// store.CreatePeer inserts verbatim, so uncapped a caller parks a
	// ~1 MiB name in the row, in the audit detail and in every list.
	if utf8.RuneCountInString(in.Name) > store.FedNameMaxLen {
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("peer name must be at most %d characters", store.FedNameMaxLen))
		return
	}
	p, plain, err := store.CreatePeer(s.DB, in.Name, c.UserID)
	if errors.Is(err, store.ErrInvalid) {
		// #136: the store re-validates the name (trim/cap) as the contract;
		// answer 400 for it, not the generic 500 below.
		writeErr(w, http.StatusBadRequest, "invalid peer name")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peer create failed")
		return
	}
	s.audit(c, "peer.create", p.Name, "owner="+s.actorName(c))
	writeJSON(w, http.StatusCreated, map[string]any{"peer": p, "token": plain})
}

// ownPeer resolves a peer for a self-service call: another user's peer is
// reported as ErrNotFound — indistinguishable from a missing one (404, no
// existence leak, the RevokeKey pattern). Genuine store errors pass
// through so handlers can answer 500 instead of a misleading 404.
func (s *Server) ownPeer(id int64, c *auth.Claims) (*store.Peer, error) {
	p, err := store.PeerByID(s.DB, id)
	if err != nil {
		return nil, err
	}
	if p.OwnerUserID != c.UserID {
		return nil, store.ErrNotFound
	}
	return p, nil
}

// RotateMyPeer serves POST /api/peers/{id}/rotate (own only): the old token
// dies with the hash swap; the new raw token rides this response only.
func (s *Server) RotateMyPeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := s.ownPeer(id, c); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "peer not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	plain, err := store.RotatePeer(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		// Concurrent delete between the ownership read and the rotate:
		// the peer is gone, not the caller's server error (#135).
		writeErr(w, http.StatusNotFound, "peer not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peer rotate failed")
		return
	}
	s.audit(c, "peer.rotate", fmt.Sprintf("#%d", id), "own server")
	// The old token is dead: the live channel rides it, so it dies too.
	// A spoke reconnects with the new token once its config is updated.
	s.kickPeer(id, "rotated")
	writeJSON(w, http.StatusOK, map[string]any{"token": plain})
}

// DeleteMyPeer serves DELETE /api/peers/{id} (own only).
func (s *Server) DeleteMyPeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := s.ownPeer(id, c); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "peer not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := store.DeletePeer(s.DB, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Concurrent delete (see RotateMyPeer): the other handler already
			// audited and tore down, so no second audit line here — but the
			// idempotent teardown runs again so a half-finished concurrent
			// delete cannot leave a live channel or orphan rows (#135).
			s.kickPeer(id, "deleted")
			s.peerRemoved(id)
			writeErr(w, http.StatusNotFound, "peer not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "peer delete failed")
		return
	}
	s.audit(c, "peer.delete", fmt.Sprintf("#%d", id), "own server")
	s.kickPeer(id, "deleted")
	s.peerRemoved(id)
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- admin

// AdminListPeers serves GET /api/admin/peers: every peer, owner name and
// shared-model count included (Servers page data), plus the live-channel
// flag stamped from the hub registry.
func (s *Server) AdminListPeers(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	peers, err := store.ListPeers(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	for i := range peers {
		if s.Fed != nil {
			peers[i].Online = s.Fed.Online(peers[i].ID)
		}
	}
	s.writePeerList(w, peers)
}

// AdminRotatePeer serves POST /api/admin/peers/{id}/rotate: admins may
// rotate any peer (the Servers page's break-glass path).
func (s *Server) AdminRotatePeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	plain, err := store.RotatePeer(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peer not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peer rotate failed")
		return
	}
	s.audit(c, "peer.rotate", fmt.Sprintf("#%d", id), "admin")
	s.kickPeer(id, "rotated")
	writeJSON(w, http.StatusOK, map[string]any{"token": plain})
}

// AdminUpdatePeer serves PATCH /api/admin/peers/{id} {enabled}: disable is
// the incident lever — it drops the peer's live federation channel at
// once (kick), not at the next revocation sweep.
func (s *Server) AdminUpdatePeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &in); err != nil || in.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled required")
		return
	}
	// Read the row FIRST (#66): the echo read used to sit AFTER the commit,
	// so a failing read (a concurrent delete landing in between) answered
	// 500 after the change had already taken effect — and returned before
	// s.audit, leaving the landed change unaudited. Reading first gives the
	// clean 404 before anything mutates and puts the row in hand for the
	// audit line, matching the file's audit-after-commit convention
	// (rotate, delete).
	p, err := store.PeerByID(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peer not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	err = store.SetPeerEnabled(s.DB, id, *in.Enabled)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peer not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peer update failed")
		return
	}
	if !*in.Enabled {
		s.kickPeer(id, "disabled")
	}
	s.audit(c, "peer.update", p.Name, fmt.Sprintf("enabled=%v", *in.Enabled))
	p.Enabled = *in.Enabled
	writeJSON(w, http.StatusOK, p)
}

// AdminDeletePeer serves DELETE /api/admin/peers/{id}.
func (s *Server) AdminDeletePeer(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	err = store.DeletePeer(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peer not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peer delete failed")
		return
	}
	s.audit(c, "peer.delete", fmt.Sprintf("#%d", id), "admin")
	s.kickPeer(id, "deleted")
	s.peerRemoved(id)
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- settings

// fedSettingsView renders the settings response shape shared by the GET and
// the PUT (the contract's "same shape"). The stored token NEVER appears in
// it — only hub_token_set (#24 ruling: the primary connection's token is a
// create-once credential; the PUT response used to serialize the whole
// settings struct and leak the plaintext the operator had just written).
func (s *Server) fedSettingsView(f store.FederationSettings) map[string]any {
	resp := map[string]any{"role": f.Role, "hub_url": f.HubURL, "hub_token_set": f.HubToken != "",
		"hub_pin": f.HubPin, "fed_name": f.FedName,
		// Version awareness (plan 2026-11-25-version-awareness): this
		// build's stamp plus every live-channel mismatch (both directions,
		// spokes + remote backends) so the Federation page can annotate
		// versions without a second round-trip.
		"version": s.Version, "version_warnings": s.versionWarnings()}
	if f.Role == store.FedRoleSpoke {
		connected, hubName, hubVersion := false, "", ""
		if s.Fed != nil {
			connected, hubName, hubVersion = s.Fed.SpokeStatus()
		}
		spoke := map[string]any{
			"connected": connected, "hub_name": hubName, "hub_version": hubVersion,
			// Ticket #30: the exact set this spoke publishes to its hubs —
			// one name per shared model AND per shared group (a group is
			// one merged entry; its members are not named) — plus the
			// publish validation's actionable lines for everything held
			// back (duplicate shared names, mixed-price groups, groups
			// with no Share=all member). Computed on every read, so the
			// Federation page re-checks continuously and shows the same
			// truth the catalog push enforces, live channels or not. On a
			// failed publish-report query BOTH fields
			// are OMITTED (unknown ≠ empty): an empty list would read as
			// "shares nothing, all clean" — the client must render the
			// state as unavailable instead.
		}
		if rep, err := store.SpokePublishReport(s.DB, s.healthStatus().CachedOnline); err == nil {
			names := make([]string, 0, len(rep.Models))
			for _, m := range rep.Models {
				names = append(names, m.Name)
			}
			spoke["publish_names"] = names
			problems := rep.Problems
			if problems == nil {
				problems = []string{}
			}
			spoke["publish_problems"] = problems
		} else {
			// The names are the payload this field exists for; a broken
			// publish-report query degrades to "omitted" with the failure
			// in the log, never a 500 on the settings read.
			log.Printf("federation: spoke publish report: %v (publish view omitted)", err)
		}
		resp["spoke"] = spoke
	}
	return resp
}

// AdminGetFederation serves GET /api/admin/federation. hub_token is NOT
// echoed — the response carries hub_token_set only (fedSettingsView). The
// legacy single-hub form used to return the stored token ("the admin pasted
// it"), but since #24 the primary connection's token is a hub-minted secret
// shown exactly once at create; echoing it here would defeat that discipline
// for the auto-migrated first connection. The spoke form round-trips an
// empty token (the connection list owns the credential), so nothing needs
// the plaintext back. For a spoke the response carries a "spoke" object with
// the live channel state (connected? + the hub's hello_ack identity) so the
// Federation page can show connection status without a second round-trip.
func (s *Server) AdminGetFederation(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	f, err := store.GetFederationSettings(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, s.fedSettingsView(f))
}

// FedRole serves GET /api/federation/role (session auth, any user): the
// reconciled role plus the hub's federation name (ticket #22) — the hub-only
// UI surface (the setup guide, the topbar name chip) gates on it without
// needing the admin settings payload. fed_name is the stored name while the
// role is hub and "" otherwise (it is cleared off-hub by the store, and the
// read is skipped when the role cannot carry one). This is a hot per-user
// path (the sidebar refetches it on every navigation), so it reads ONLY the
// one setting key it needs — not the whole settings block, which would burn
// five queries and materialize the hub_token this handler must never see.
func (s *Server) FedRole(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	role := store.FedRoleStandalone
	if s.Fed != nil {
		role = s.Fed.Role()
	}
	resp := map[string]any{"role": role, "fed_name": ""}
	if role == store.FedRoleHub {
		name, err := store.GetSetting(s.DB, store.SettingFedName)
		switch {
		case err == nil:
			resp["fed_name"] = name
		case errors.Is(err, store.ErrNotFound):
			// No name set yet — the common case, not a failure.
		default:
			// The name is a decoration; the role is the payload this
			// endpoint exists for. Degrade to "no name" rather than
			// failing the gate, but say so in the log.
			log.Printf("federation: name read failed: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// AdminPutFederation serves PUT /api/admin/federation {role, hub_url,
// hub_token} — full replacement (PUT convention, cf. settings). Validation
// lives in the store; ErrFedConfig is the 400 signal.
func (s *Server) AdminPutFederation(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in store.FederationSettings
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := store.PutFederationSettings(s.DB, in); err != nil {
		if errors.Is(err, store.ErrFedConfig) {
			// The wrapper text is a fixed validation phrase (no internal
			// detail), safe to surface verbatim.
			writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid federation config: "))
			return
		}
		writeErr(w, http.StatusInternalServerError, "federation settings update failed")
		return
	}
	// Live-safe role change: the Manager reconciles the spoke dialer
	// with the stored config (spoke→standalone drops the channel,
	// standalone→spoke starts it; hub acceptance is role-checked per
	// request, so nothing else needs to happen). The settings write is
	// COMMITTED before the reconcile runs, so it is audited and answered
	// regardless of the reconcile outcome — a committed change must never
	// sit unaudited behind a 500 (same rule as the connection create):
	// the degraded reconcile rides the response as a warning.
	reloadErr := s.reloadFedErr()
	// Audit BEFORE the re-read: the write has committed, so the trail must
	// carry it even if the echo read then fails (the fedredlimit.go
	// pattern — a landed change never goes unaudited). The token never
	// enters the trail (ticket #22: role, hub address and the federation
	// name are what the admin changed). But the trail records the EFFECTIVE
	// persisted state, not the raw body: the store trims fed_name and drops
	// it for every non-hub role (the UI keeps the name input filled while
	// the role select moves off hub, and the PUT echoes it back), and
	// hub_url is normalized (trim, trailing slash) and only persisted for
	// the spoke role (hub/standalone delete the connection list and ignore
	// the field). Auditing the raw body would claim a fed_name that was
	// just cleared and a hub_url never stored.
	audited := in
	audited.FedName = strings.TrimSpace(audited.FedName)
	if audited.Role != store.FedRoleHub {
		audited.FedName = ""
	}
	audited.HubURL = strings.TrimRight(strings.TrimSpace(audited.HubURL), "/")
	if audited.Role != store.FedRoleSpoke {
		audited.HubURL = ""
	}
	s.audit(c, "federation.update", "instance",
		fmt.Sprintf("role=%s hub_url=%q fed_name=%q", audited.Role, audited.HubURL, audited.FedName))
	f, err := store.GetFederationSettings(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The shared view, not the raw struct: the PUT response used to serialize
	// store.FederationSettings wholesale and echo the token the operator had
	// just written (#24 audit).
	view := s.fedSettingsView(f)
	if reloadErr != nil {
		view["warning"] = "settings saved, but the live reload failed — the dialer reconciles at the next save or restart"
	}
	writeJSON(w, http.StatusOK, view)
}

// ------------------------------------------------------------- hub connections
//
// The spoke's dial-in LIST (ticket #24). The legacy single-hub PUT above still
// works (it upserts the PRIMARY connection), but a spoke with more than one
// hub is managed through these endpoints. The fed- token is a secret this
// relay mints nothing of but stores as entered: it is NEVER returned by any
// endpoint — not even on create (#110) — and every read reports only
// token_set. All four endpoints are admin-only and audited; the audit detail
// never carries the token.

// hubConnView is one connection row plus its live channel state, so the
// Federation page renders the whole status table from one request.
type hubConnView struct {
	store.HubConnection
	Connected  bool   `json:"connected"`
	HubVersion string `json:"hub_version"`
}

// connView reads one connection and stamps its live channel state (nil-safe
// when the federation manager is not wired).
func (s *Server) connView(c store.HubConnection) hubConnView {
	v := hubConnView{HubConnection: c}
	if s.Fed != nil {
		// The live handshake's version (empty when disconnected). The hub's
		// NAME rides the row (the dialer persists hello_ack), so the stored
		// HubName is the one that survives a disconnect and is shown here.
		v.Connected, _, v.HubVersion = s.Fed.ConnStatus(c.ID)
	}
	return v
}

// reloadFedErr reconciles the dialer set and returns the failure without
// writing anything: the write is committed before the reconcile runs, so
// every caller audits the committed change first and then reports a
// degraded reconcile beside its own payload (create's warning field) or as
// a distinct status (PATCH/DELETE) — never as a 500 that hides the write.
func (s *Server) reloadFedErr() error {
	if s.Fed == nil {
		return nil
	}
	return s.Fed.Reload()
}

// AdminListHubConnections serves GET /api/admin/federation/connections: every
// connection with its live channel state. Tokens are never included.
func (s *Server) AdminListHubConnections(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	conns, err := store.ListHubConnections(r.Context(), s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]hubConnView, 0, len(conns))
	for _, conn := range conns {
		out = append(out, s.connView(conn))
	}
	writeJSON(w, http.StatusOK, out)
}

// AdminCreateHubConnection serves POST /api/admin/federation/connections
// {label, hub_url, fed_token, hub_pin?, enabled?}. The response carries the
// created row only — the token is NOT echoed back (#110): the spoke already
// holds the secret it just pasted in (it was minted on the hub), so returning
// it is needless exposure. Every read reports token_set only.
func (s *Server) AdminCreateHubConnection(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Label    string `json:"label"`
		HubURL   string `json:"hub_url"`
		FedToken string `json:"fed_token"`
		HubPin   string `json:"hub_pin"`
		Enabled  *bool  `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	conn, err := store.CreateHubConnection(s.DB, in.Label, in.HubURL, in.FedToken, in.HubPin, enabled)
	if err != nil {
		if errors.Is(err, store.ErrFedConfig) {
			writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid federation config: "))
			return
		}
		writeErr(w, http.StatusInternalServerError, "connection create failed")
		return
	}
	// Reconcile AFTER the row is committed — and deliver the response even
	// when the reconcile fails: the create is real and committed, so a reload
	// failure is a degraded status reported beside the payload, never a 500
	// that makes the operator delete+recreate a row that already saved.
	reloadErr := s.reloadFedErr()
	s.audit(c, "hubconn.create", conn.Label, fmt.Sprintf("hub_url=%s slug=%s enabled=%v", conn.HubURL, conn.Slug, conn.Enabled))
	// The token is deliberately absent (#110): the spoke already holds the
	// secret it pasted in, so echoing it back on create is needless exposure.
	body := map[string]any{
		"connection": s.connView(*conn),
	}
	if reloadErr != nil {
		body["warning"] = "saved, but the live reload failed — the connection dials after the next reconcile or restart"
	}
	writeJSON(w, http.StatusCreated, body)
}

// AdminUpdateHubConnection serves PATCH /api/admin/federation/connections/{id}:
// a partial edit (label, hub_url, hub_pin, enabled, and fed_token to replace
// the stored token). The stored token is never echoed, so a client that wants
// to keep it simply omits the field.
func (s *Server) AdminUpdateHubConnection(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Label    *string `json:"label"`
		HubURL   *string `json:"hub_url"`
		FedToken *string `json:"fed_token"`
		HubPin   *string `json:"hub_pin"`
		Enabled  *bool   `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	conn, err := store.UpdateHubConnection(s.DB, id, store.HubConnectionPatch{
		Label: in.Label, HubURL: in.HubURL, FedToken: in.FedToken, HubPin: in.HubPin, Enabled: in.Enabled,
	})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "connection not found")
		return
	}
	if errors.Is(err, store.ErrFedConfig) {
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid federation config: "))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "connection update failed")
		return
	}
	// The row is committed: audit BEFORE the reconcile outcome is reported,
	// so a failed reload can never leave the committed change unaudited.
	s.audit(c, "hubconn.update", conn.Label, fmt.Sprintf("hub_url=%s slug=%s enabled=%v", conn.HubURL, conn.Slug, conn.Enabled))
	if err := s.reloadFedErr(); err != nil {
		writeErr(w, http.StatusInternalServerError, "saved but live reload failed")
		return
	}
	writeJSON(w, http.StatusOK, s.connView(*conn))
}

// AdminDeleteHubConnection serves DELETE /api/admin/federation/connections/{id}:
// the row goes, its live channel is stopped by the reconcile, and everything
// that relay materialized from THAT hub is deleted (nothing will re-push it).
func (s *Server) AdminDeleteHubConnection(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	conn, err := store.HubConnectionByID(r.Context(), s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "connection not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := store.DeleteHubConnection(s.DB, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Concurrent delete: the row is gone, but this handler must not
			// 500 past it — and the teardown still belongs here (idempotent):
			// a half-finished concurrent delete must not leave the dialer
			// running or the materialized rows routable (#135). The other
			// handler audited the delete, so no second audit line.
			if s.Fed != nil {
				s.Fed.ConnStop(id)
				s.Fed.ConnRemoved(id, conn.Slug)
			}
			writeErr(w, http.StatusNotFound, "connection not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "connection delete failed")
		return
	}
	// Stop the live dialer NOW, not only through the reconcile below: if the
	// reconcile fails, the orphan would keep dialing a deleted connection —
	// and re-materialize rows the purge has already deleted.
	if s.Fed != nil {
		s.Fed.ConnStop(id)
	}
	reloadErr := s.reloadFedErr()
	// Purge the materialized rows even when the reconcile failed: the rows
	// are orphaned either way (the connection row is gone) and nothing will
	// re-push them, so leaving them routable-but-dead until a restart is the
	// worse failure. The dialer stop above holds on both paths, so the purge
	// never races a live re-push even when the reconcile failed.
	if s.Fed != nil {
		s.Fed.ConnRemoved(id, conn.Slug)
	}
	// The delete is committed and the purge has run: audit regardless of
	// the reconcile outcome (a committed change must never sit unaudited).
	// The 204 carries no body to degrade onto, so the failed reconcile
	// stays a distinct 500 — the operator learns the live state lags while
	// the trail still records the delete.
	s.audit(c, "hubconn.delete", conn.Label, fmt.Sprintf("hub_url=%s", conn.HubURL))
	if reloadErr != nil {
		writeErr(w, http.StatusInternalServerError, "saved but live reload failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fedWindow resolves the stats window from the query string:
//
//	all=1         → the retained ledger, no lower bound and no reset
//	week=YYYY-Www → that ISO calendar week (UTC), [Mon 00:00, next Mon 00:00)
//	month=YYYY-MM → that UTC calendar month, [first day, first day of next)
//	days=N        → rolling last-N-days window (default 30), open upper bound
//
// Precedence: all > week > month > days. ts is UTC RFC3339 text, so the
// lexicographic bounds are exact; the response echoes both so the caller
// can label the window it got.
//
// Every bound here is UTC-anchored, and that is deliberate (anchor "utc",
// #154): the ledger is reconciled across boxes and read for audit, so it
// must not move with the viewer's clock. The Usage page anchors the same
// "last 30 days" on the viewer's local days (anchor "local") — see
// usageFilter. The two windows are NOT the same interval; each payload
// states its own anchor and resolved bounds so no reader has to guess.
func fedWindow(r *http.Request) (since, until string, err error) {
	if r.URL.Query().Get("all") == "1" {
		// All-time: the retained ledger (usage retention purges old rows,
		// so "all time" honestly means "everything still stored").
		return store.FedRedAllSince, "", nil
	}
	if wk := r.URL.Query().Get("week"); wk != "" {
		start, perr := store.ISOWeekStart(wk)
		if perr != nil {
			return "", "", errors.New("week must be YYYY-Www (ISO week)")
		}
		return start.Format(time.RFC3339), start.AddDate(0, 0, 7).Format(time.RFC3339), nil
	}
	if m := r.URL.Query().Get("month"); m != "" {
		t, perr := time.Parse("2006-01", m)
		if perr != nil {
			return "", "", errors.New("month must be YYYY-MM")
		}
		return t.Format(time.RFC3339), t.AddDate(0, 1, 0).Format(time.RFC3339), nil
	}
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			return "", "", errors.New("days must be 1..365")
		}
		days = n
	}
	return time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339), "", nil
}

// AdminFedStats serves GET /api/admin/federation/stats?days=N|month=YYYY-MM
// — the fairness ledger, role-dependent:
//
//	hub:   {"role":"hub","anchor":"utc","since":…,"until":…,"users":[FedUserTotal…],
//	       "peers":[FedPeerTotal…],"local_only":[FedLocalOnlyEntry…],
//	       "own":[FedOwnUsageEntry…],"local":[FedServerOwnedEntry…],
//	       "spend":[FedSpendEntry…],"spend_truncated":bool}
//	       (the fairness ledger: cross-peer flows and hub-local traffic on
//	       another account's hardware, double-entered as the host's served
//	       and the spender's consumed; local_only names the accounts whose
//	       window usage is attributable to nobody else — self-use or
//	       ownerless backends only — present on the Usage page, absent from
//	       the ledger by design, so the UI can say "nothing to attribute"
//	       instead of showing a blank. until is "" for rolling windows.
//	       own is the display-only Own column (ticket #29 as "Local",
//	       renamed #56): each account's self-use on hardware they own — the
//	       set the ledger deliberately excludes — NEVER folded into
//	       served/consumed/net. local is the display-only Local column
//	       (#56): each account's consumption on the relay's own
//	       server-owned backends — free inside the family, so the ledger
//	       never books it — display-only as well. spend is the Total column
//	       (#146): each account's ACTUAL spend in the window, produced by the
//	       Usage page's own aggregation (store.FedUserSpend → SummarizeUsage),
//	       so the fairness table ties out with the Usage page without anyone
//	       opening a second page — Net is a fairness score, this is the money.
//	       spend_truncated says the store's bucket cap bit (more spending
//	       accounts than the cap): spend is then EMPTY and the panel marks the
//	       column unavailable — a display-only column never fails the ledger.)
//	spoke: {"role":"spoke","anchor":"utc","since":…,"until":…,"users":[FedUserTotal…],
//	       "local_only":[FedLocalOnlyEntry…],"served_by_source":[FedSourceTotals…],
//	       "served_by_source_truncated":bool,
//	       "consumed":[FedConsumedEntry…],"own":[FedOwnUsageEntry…],
//	       "local":[FedServerOwnedEntry…],"spend":[FedSpendEntry…],
//	       "spend_truncated":bool}
//	       (the spoke's own fairness ledger (plan 2026-11-25-spoke-fairness):
//	       per local user served/consumed — local cross-user traffic, their
//	       hub-model spending as consumed, incoming hub traffic credited to
//	       their owned backends — plus the Federation virtual account (user_id
//	       -1) mirroring this box's hub-side owner account. The two box-level
//	       panels stay: what this box served to which hub-stamped identity,
//	       and what local users spent on federated models. served_by_source
//	       lists at most the store's bucket cap of hub identities (fed_user is
//	       hub-supplied, so nothing local bounds its cardinality — #185), and
//	       served_by_source_truncated says the cap bit: the rows shown are each
//	       complete, the LIST is not, and the panel says so instead of letting a
//	       short list read as "everyone we served". own is the
//	       display-only Own column: each account's usage on this box's own
//	       (non-synthetic) engines. local is the display-only Local column
//	       (#56): each account's consumption on the hub's server-owned
//	       (family-free) capacity — the rows the ledger exempts.)
//	other: {"role":"standalone"}
//
// Cancellation (#187): every read above runs on r.Context(), so a viewer
// who navigates away stops the aggregate and gives its pooled connection
// back instead of finishing ~12 passes for a page that is gone. A cancelled
// read is an error like any other and the handler answers with the generic
// 500 — which a disconnected client never reads. Nothing here needs to tell
// context.Canceled from a real failure: each read returns before the next
// one starts, so a cancelled read can never render a half-filled ledger,
// and the reader who went away has nothing to be told.
func (s *Server) AdminFedStats(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	since, until, err := fedWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	role := store.FedRoleStandalone
	if s.Fed != nil {
		role = s.Fed.Role()
	}
	switch role {
	case store.FedRoleHub:
		users, local, err := store.FedLedger(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		peers, err := store.FedPeerTotals(r.Context(), s.DB, since, until)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Own column (ticket #29 as "Local", renamed #56): display-only
		// context beside the ledger, never folded into served/consumed/net.
		ownUsage, err := store.FedOwnUsageHub(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Local column (#56): consumption on the relay's own server-owned
		// backends — the rows the ledger exempts — display-only as well.
		serverLocal, err := store.FedServerOwnedUsageHub(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Total column (#146): each account's ACTUAL spend in the window —
		// the Usage page's own aggregation, so the fairness table is
		// self-sufficient and Net can never be misread as the money. The
		// column is display-only, so the bucket cap degrades it (empty list +
		// spend_truncated) instead of failing the ledger with a 500.
		spend, spendTruncated, err := store.FedUserSpend(r.Context(), s.DB, since, until, 0, true)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"role": role, "anchor": anchorUTC, "since": since, "until": until, "users": users,
			"peers": peers, "local_only": local, "own": ownUsage, "local": serverLocal,
			"spend": spend, "spend_truncated": spendTruncated,
		})
	case store.FedRoleSpoke:
		// The spoke's own fairness ledger (plan 2026-11-25-spoke-fairness):
		// per local user served/consumed (local cross-user traffic, their
		// spending on hub-hosted models as consumed, incoming hub traffic
		// credited to their owned backends) plus the Federation virtual
		// account — the mirror of this box's hub-side owner account. The
		// two box-level panels stay: served_by_source (who on the hub we
		// served) and consumed (the raw federated-model slice per user).
		users, local, err := store.FedLedger(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Ticket #23: label the hub-side virtual account with the hub's
		// federation name when it has reported one (hello_ack fed_name,
		// persisted by the dialer); plain "Federation" otherwise. The
		// store keeps its constant — this is a display relabel only.
		if name := store.GetHubFedName(r.Context(), s.DB); name != "" {
			for i := range users {
				if users[i].UserID == store.FedVirtualUserID {
					users[i].User = store.FedVirtualUser + " - " + name
				}
			}
		}
		served, servedTruncated, err := store.FedServedBySource(r.Context(), s.DB, since, until, "")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		consumed, err := store.FedConsumedSlice(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Own column (#29/#56): each account's usage on this box's own
		// engines — display-only, never folded into served/consumed/net.
		ownUsage, err := store.FedOwnUsageSpoke(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Local column (#56): each account's consumption on the hub's
		// server-owned (family-free) capacity — display-only as well.
		serverLocal, err := store.FedServerOwnedUsageSpoke(r.Context(), s.DB, since, until, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Total column (#146): the Usage page's own per-account figure.
		// Display-only, so the bucket cap degrades it rather than 500ing.
		spend, spendTruncated, err := store.FedUserSpend(r.Context(), s.DB, since, until, 0, true)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"role": role, "anchor": anchorUTC, "since": since, "until": until,
			"users": users, "local_only": local,
			"served_by_source": served, "served_by_source_truncated": servedTruncated,
			"consumed": consumed,
			"own":      ownUsage, "local": serverLocal, "spend": spend,
			"spend_truncated": spendTruncated,
		})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
	}
}

// FedStats serves GET /api/federation/stats?days=N|month=YYYY-MM — the
// caller's own fairness totals (session auth, always scoped to the caller).
// Both role payloads carry "currency" (the display currency, EUR default)
// so the personal page needs nothing admin-only, "own" — the caller's own
// Own column entry (#29/#56, display-only, same definition as the admin
// view's) — and "local" — their Local column entry (#56): consumption on
// server-owned capacity, display-only as well — and "spend", their Total
// column (#146): their actual spend in the window, the Usage page's own
// figure for them, so the fairness page never asks the reader to guess which
// of its numbers is the money:
//
//	hub:   {"role":"hub","anchor":"utc","since":…,"until":…,"totals":[FedUserTotal],"local_only":[…],
//	       "own":[…],"local":[…],"spend":[FedSpendEntry…],"spend_truncated":bool}
//	       — the caller's served/consumed entry: what their hosted models
//	       served to other accounts and what they spent on others'
//	       hardware, local and federated alike (empty when nothing is
//	       attributable to them; local_only then carries their own
//	       unattributable usage, so "no fairness activity" stays
//	       distinguishable from "no data at all"). own carries their
//	       self-use on hardware they own; local what they spent on the
//	       relay's own server-owned backends.
//	spoke: {"role":"spoke","anchor":"utc","since":…,"until":…,"totals":[one FedUserTotal],
//	       "local_only":[caller's entry or empty],"consumed":[caller's slice],
//	       "own":[caller's entry or empty],"local":[caller's entry or empty],
//	       "spend":[caller's entry or empty],"spend_truncated":bool} —
//	       the caller's own fairness entry (their owned backends serving others
//	       vs their spending, local cross-user and hub-model alike) plus the
//	       raw federated-model slice. Served rows to the hub belong to the box,
//	       not to a session user, so they only appear on the admin view. own
//	       carries their usage on this box's own engines; local their share of
//	       the hub's server-owned (family-free) capacity.
//	other: {"role":"standalone"}
//
// Cancellation follows the same contract as the admin view (#187): the
// reads run on r.Context() and a cancelled read is an ordinary error, so a
// personal page that was navigated away from stops rather than finishing
// its passes on a connection /v1 metering needs.
func (s *Server) FedStats(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	since, until, err := fedWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	role := store.FedRoleStandalone
	if s.Fed != nil {
		role = s.Fed.Role()
	}
	switch role {
	case store.FedRoleHub:
		totals, local, err := store.FedLedger(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		ownUsage, err := store.FedOwnUsageHub(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		serverLocal, err := store.FedServerOwnedUsageHub(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		cur, ok := s.currencySetting(r)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Total column (#146): the caller's actual spend — the Usage page's
		// own figure for them, scoped exactly like the rest of this payload.
		// Display-only, so the bucket cap degrades it rather than 500ing.
		spend, spendTruncated, err := store.FedUserSpend(r.Context(), s.DB, since, until, c.UserID, false)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"role": role, "anchor": anchorUTC, "since": since, "until": until, "totals": totals,
			"local_only": local, "own": ownUsage, "local": serverLocal,
			"spend": spend, "spend_truncated": spendTruncated, "currency": cur,
		})
	case store.FedRoleSpoke:
		// The caller's own fairness entry (scoped): their served (owned
		// backends serving other local accounts or the hub) and consumed
		// (local cross-user + their spending on hub-hosted models). The
		// Federation virtual account is box-level and stays on the admin
		// view. The consumed slice (raw federated-model spending) stays.
		totals, local, err := store.FedLedger(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		consumed, err := store.FedConsumedSlice(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		ownUsage, err := store.FedOwnUsageSpoke(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		serverLocal, err := store.FedServerOwnedUsageSpoke(r.Context(), s.DB, since, until, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		cur, ok := s.currencySetting(r)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Total column (#146): the caller's actual spend (Usage page figure).
		// Display-only, so the bucket cap degrades it rather than 500ing.
		spend, spendTruncated, err := store.FedUserSpend(r.Context(), s.DB, since, until, c.UserID, false)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"role": role, "anchor": anchorUTC, "since": since, "until": until,
			"totals": totals, "local_only": local, "consumed": consumed,
			"own": ownUsage, "local": serverLocal, "spend": spend,
			"spend_truncated": spendTruncated, "currency": cur,
		})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
	}
}
