// Admin API for hub↔hub peering links (ticket #46): list/create/edit/
// rotate/delete links, the share-list editor, and live status. Peering is
// hub-role-only config (the store refuses links without role=hub + a fed
// name); every mutation reconciles the live dialer set and kicks affected
// channels so revocations land now, not at the next sweep.
//
// Secrets: each side mints its own hp- token at create; the plaintext
// leaves this layer exactly once (create/rotate responses). The partner's
// token is entered by the operator out of band and never echoed back —
// reads report peer_token_set only.
package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/fed"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
)

// PeerConnectLimit is the pre-upgrade per-source-IP gate on the peering
// listener (#46 M5). The peering handshake is unauthenticated until the
// first frame proves the link secret, so the WS upgrade itself must not be
// free: every silent upgrade (Accept completes, then readPeerHello blocks for
// the full HelloTimeout holding a shed slot) would otherwise be an
// unauthenticated, shed-saturating cost. This reuses the machine-channel
// connect tier (tier 1b) — the same bucket class as /federation/v1/connect
// and /remote/v1/connect, sized for connectors that reconnect rarely. A
// healthy partner holds ONE long-lived channel, so it never drains its bucket;
// only a flood of failing/silent upgrades does.
//
// Residual (documented, per review): an attacker spraying many source IPs
// (botnet/spoofed) is bounded only by the shared shed, and the pre-proof
// budget is still HelloTimeout — the proof cannot be checked before the
// upgrade because the link identity arrives in the first frame, after Accept.
func (s *Server) PeerConnectLimit(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := ratelimit.SourceIP(r, s.TrustProxy)
		if ok, wait := s.connectLimiter().Allow(key, time.Now()); !ok {
			w.Header().Set("Retry-After", retryAfter(wait))
			writeErr(w, http.StatusTooManyRequests, "too many peering connect attempts, try again later")
			return
		}
		next.ServeHTTP(w, r)
	}
}

// peerLinkView is one link as the UI sees it: the stored row plus the live
// channel state (the row's state field is the persisted truth; connected
// says whether a channel is up THIS second).
type peerLinkView struct {
	store.PeerLink
	Connected bool `json:"connected"`
}

func (s *Server) peerLinkView(l store.PeerLink) peerLinkView {
	v := peerLinkView{PeerLink: l}
	if s.Fed != nil {
		v.Connected, _, _ = s.Fed.PeerLinkStatus(l.ID)
	}
	return v
}

// peerLinkErr maps store validation failures to the wire: ErrPeerLinkConfig
// is a 400 with the operator-facing reason, ErrNotFound a 404.
func peerLinkErr(w http.ResponseWriter, err error, what string) bool {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "peering link not found")
	case errors.Is(err, store.ErrPeerLinkConfig):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid peering link config: "))
	default:
		writeErr(w, http.StatusInternalServerError, what)
	}
	return false
}

// probePeerURL runs the save-time CA check. A certificate-rule violation
// (self-signed, hostname mismatch, expired) is a hard refusal — that
// endpoint will NEVER pass the dialer's verification, and pins are not a
// peering escape hatch. Everything else (DNS, refused, timeout) is
// transient: the caller reports it as a warning and the dialer retries.
func probePeerURL(raw string) (hard error, soft error) {
	if err := fed.ProbePeerEndpoint(raw); err != nil {
		if fed.IsPeerCertError(err) {
			return err, nil
		}
		return nil, err
	}
	return nil, nil
}

// AdminListPeerLinks serves GET /api/admin/peering/links.
func (s *Server) AdminListPeerLinks(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	links, err := store.ListPeerLinks(r.Context(), s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peering link list failed")
		return
	}
	out := make([]peerLinkView, 0, len(links))
	for _, l := range links {
		out = append(out, s.peerLinkView(l))
	}
	writeJSON(w, http.StatusOK, out)
}

// AdminCreatePeerLink serves POST /api/admin/peering/links
// {name, partner_url, direction, peer_token?}. The response carries this
// side's minted token ONCE. A pin field is refused outright: peering runs
// on public CA certs only, there is no pin to configure.
func (s *Server) AdminCreatePeerLink(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Name       string  `json:"name"`
		PartnerURL string  `json:"partner_url"`
		Direction  string  `json:"direction"`
		PeerToken  *string `json:"peer_token"`
		Pin        *string `json:"pin"`
		HubPin     *string `json:"hub_pin"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Pin != nil || in.HubPin != nil {
		writeErr(w, http.StatusBadRequest, "peering links do not support certificate pinning: the partner endpoint must present a publicly CA-valid certificate")
		return
	}
	// Save-time CA probe: refuse to store an endpoint that can never pass
	// the dialer's verification (see probePeerURL for the hard/soft split).
	// A soft failure (DNS/refused/timeout) is NOT a refusal — the endpoint
	// may be briefly down — but it is reported as a warning so a typo'd host
	// does not look identical to a temporarily unreachable one. An EMPTY
	// url skips the probe entirely (#90): there is nothing to probe, and the
	// store decides whether empty is legal for the direction (listener yes,
	// dialer no) — probing "" would only add a bogus "not reachable" warning.
	var hard, soft error
	if strings.TrimSpace(in.PartnerURL) != "" {
		hard, soft = probePeerURL(in.PartnerURL)
		if hard != nil {
			writeErr(w, http.StatusBadRequest, hard.Error())
			return
		}
	}
	tok := ""
	if in.PeerToken != nil {
		tok = *in.PeerToken
	}
	link, plain, err := store.CreatePeerLink(s.DB, in.Name, in.PartnerURL, tok, in.Direction)
	if err != nil {
		peerLinkErr(w, err, "peering link create failed")
		return
	}
	reloadErr := s.reloadFedErr()
	s.audit(c, "peering.create", link.Name,
		fmt.Sprintf("partner_url=%s direction=%s", link.PartnerURL, link.Direction))
	body := map[string]any{
		"link": s.peerLinkView(*link),
		// Shown once: the minted token the operator hands to the partner.
		"peer_token": plain,
	}
	var warns []string
	if soft != nil {
		warns = append(warns, "saved, but the endpoint was not reachable for the TLS probe ("+soft.Error()+") — the dialer will retry")
	}
	if reloadErr != nil {
		warns = append(warns, "saved, but the live reload failed — the link dials after the next reconcile or restart")
	}
	if len(warns) > 0 {
		body["warning"] = strings.Join(warns, "; ")
	}
	writeJSON(w, http.StatusCreated, body)
}

// AdminUpdatePeerLink serves PATCH /api/admin/peering/links/{id}: partial
// edit (name, partner_url, direction, enabled, peer_token to swap the
// partner's secret). Any change that alters the handshake identity or the
// dial set kicks the live channel: unilateral revocation must land now
// (the partner's side then falls to offline; re-enabling needs the token
// to match again).
func (s *Server) AdminUpdatePeerLink(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Name       *string `json:"name"`
		PartnerURL *string `json:"partner_url"`
		Direction  *string `json:"direction"`
		PeerToken  *string `json:"peer_token"`
		Enabled    *bool   `json:"enabled"`
		Pin        *string `json:"pin"`
		HubPin     *string `json:"hub_pin"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Pin != nil || in.HubPin != nil {
		writeErr(w, http.StatusBadRequest, "peering links do not support certificate pinning: the partner endpoint must present a publicly CA-valid certificate")
		return
	}
	var softErr error
	// #90: an empty partner_url on a PATCH is the listener's "not known yet"
	// state — nothing to probe; the store decides legality per direction.
	if in.PartnerURL != nil && strings.TrimSpace(*in.PartnerURL) != "" {
		hard, soft := probePeerURL(*in.PartnerURL)
		if hard != nil {
			writeErr(w, http.StatusBadRequest, hard.Error())
			return
		}
		softErr = soft
	}
	link, err := store.UpdatePeerLink(s.DB, id, store.PeerLinkPatch{
		Name: in.Name, PartnerURL: in.PartnerURL, Direction: in.Direction,
		PeerToken: in.PeerToken, Enabled: in.Enabled,
	})
	if err != nil {
		peerLinkErr(w, err, "peering link update failed")
		return
	}
	s.audit(c, "peering.update", link.Name,
		fmt.Sprintf("partner_url=%s direction=%s enabled=%v", link.PartnerURL, link.Direction, link.Enabled))
	// The channel carries the OLD identity (URL/direction/token) or a
	// revoked grant (disabled): drop it now. Stop the dialer FIRST (before
	// the reconcile): if the reconcile fails, an orphan dialer would keep
	// redialing the OLD url/token and re-materialize rows the change is
	// meant to retire — the same window ConnStop closes on the spoke side.
	if s.Fed != nil {
		s.Fed.PeerLinkStop(id)
		s.Fed.KickPeerLink(id, "link config changed")
	}
	// Soft probe failure on an edited URL: not a refusal (the endpoint may be
	// briefly down), but the operator gets a signal — a standard Warning
	// header (the PATCH body stays the plain view the client expects) plus a
	// loud server log, so a typo'd host is distinguishable from a down one.
	// Emitted BEFORE the reload check: the 500 below must not swallow the
	// more actionable diagnostic — the log line is the channel that survives
	// the failed reload anyway (#135).
	if softErr != nil {
		w.Header().Set("Warning", `299 - "peering endpoint not reachable for the TLS probe: `+softErr.Error()+`; the dialer will retry"`)
		log.Printf("api: peering link %d edited but TLS probe soft-failed: %v", id, softErr)
	}
	if err := s.reloadFedErr(); err != nil {
		writeErr(w, http.StatusInternalServerError, "saved but live reload failed")
		return
	}
	writeJSON(w, http.StatusOK, s.peerLinkView(*link))
}

// AdminRotatePeerLinkToken serves POST /api/admin/peering/links/{id}/rotate:
// a fresh mint-once token for the PARTNER to adopt (this side's own_hash
// changes, so every proof the partner presents with the old token fails —
// rotation is a revocation of the old secret and kicks the live channel).
func (s *Server) AdminRotatePeerLinkToken(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	plain, err := store.RotatePeerLinkToken(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peering link not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "peering link rotate failed")
		return
	}
	name := ""
	if l, err := store.PeerLinkByID(r.Context(), s.DB, id); err == nil {
		name = l.Name
	}
	s.audit(c, "peering.rotate", name, "token rotated (old token revoked)")
	if s.Fed != nil {
		s.Fed.KickPeerLink(id, "token rotated")
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer_token": plain})
}

// peerLinkPurgeSlug mirrors the materializer's name resolution
// (fed.serve.go's peerLinkPartner → store.PeerLinkPartnerName): the partner
// fed_name, else the LINK name, with PeerLinkSlug's own "partner" bucket
// only when neither survives sanitizing. Purging only link.PartnerName hits
// the fallback bucket while the rows live under the link-name slug whenever
// the handshake never persisted a usable fed name — the deleted partner's
// materialized models/groups would stay routable after the delete (#135).
func peerLinkPurgeSlug(link *store.PeerLink) string {
	name := link.PartnerName
	if name == "" {
		name = link.Name
	}
	return store.PeerLinkSlug(name)
}

// AdminDeletePeerLink serves DELETE /api/admin/peering/links/{id}: the row
// goes, the live channel is kicked NOW (before the reconcile, so a failed
// reconcile cannot leave an orphan dialer re-materializing purged rows),
// and everything this link materialized is purged — nothing will re-push it.
func (s *Server) AdminDeletePeerLink(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	link, err := store.PeerLinkByID(r.Context(), s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peering link not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := store.DeletePeerLink(s.DB, id); err != nil {
		// A link deleted concurrently (double-click, two admins) answers
		// 404 like the rotate handler, not a 500 (#135).
		peerLinkErr(w, err, "peering link delete failed")
		return
	}
	s.audit(c, "peering.delete", link.Name, fmt.Sprintf("partner_url=%s", link.PartnerURL))
	// Stop the dialer NOW (before the reconcile and the purge): a failed
	// reconcile must not leave an orphan dialer redialing the deleted link
	// and re-materializing rows the purge below deletes.
	if s.Fed != nil {
		s.Fed.PeerLinkStop(id)
		s.Fed.KickPeerLink(id, "link deleted")
	}
	reloadErr := s.reloadFedErr()
	// Purge materialized rows + relay cache even when the reconcile failed:
	// the rows are orphaned either way (the link row is gone). The partner
	// slug must be computed from the row read above — the groups were
	// materialized under <partnerSlug>/ and the row is already deleted
	// here (same pre-read-slug pattern as the conn teardown).
	if s.Fed != nil {
		s.Fed.PeerLinkRemoved(id, peerLinkPurgeSlug(link))
	}
	if reloadErr != nil {
		writeErr(w, http.StatusInternalServerError, "deleted but live reload failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// AdminPeerLinkStatus serves GET /api/admin/peering/links/{id}/status: the
// row plus the live channel's partner identity (for the page's status line).
func (s *Server) AdminPeerLinkStatus(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	link, err := store.PeerLinkByID(r.Context(), s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peering link not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	v := s.peerLinkView(*link)
	out := map[string]any{"link": v}
	if s.Fed != nil {
		connected, partner, ver := s.Fed.PeerLinkStatus(id)
		out["connected"] = connected
		out["live_partner_name"] = partner
		out["live_partner_version"] = ver
	}
	writeJSON(w, http.StatusOK, out)
}

// AdminKickPeerLink serves POST /api/admin/peering/links/{id}/kick: drop
// the live channel (the partner's dialer reconnects immediately unless the
// link is disabled or the token was swapped).
func (s *Server) AdminKickPeerLink(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	link, err := store.PeerLinkByID(r.Context(), s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peering link not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if s.Fed != nil {
		s.Fed.KickPeerLink(id, "kicked by admin")
	}
	s.audit(c, "peering.kick", link.Name, "")
	writeJSON(w, http.StatusOK, s.peerLinkView(*link))
}

// AdminGetPeerLinkShare serves GET /api/admin/peering/links/{id}/share:
// the current share list (ids + resolved names) and the full candidate
// inventory (local models and local groups — the same local-only rule the
// save enforces, so the editor can never offer a row the save refuses).
func (s *Server) AdminGetPeerLinkShare(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := store.PeerLinkByID(r.Context(), s.DB, id); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "peering link not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	modelIDs, groupIDs, err := store.PeerLinkShare(r.Context(), s.DB, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "share list read failed")
		return
	}
	candModels, candGroups, err := store.PeerLinkShareCandidates(r.Context(), s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "share inventory read failed")
		return
	}
	// The shared rows with their names (the editor shows what is ON, not
	// just which ids).
	sharedModels, sharedGroups, err := store.PeerLinkSharedRows(r.Context(), s.DB, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "share list read failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"model_ids":        nzInts(modelIDs),
		"group_ids":        nzInts(groupIDs),
		"shared_models":    nzSlice(sharedModels),
		"shared_groups":    nzSlice(sharedGroups),
		"candidate_models": nzSlice(candModels),
		"candidate_groups": nzSlice(candGroups),
	})
}

// AdminSetPeerLinkShare serves PUT /api/admin/peering/links/{id}/share
// {model_ids, group_ids}: a wholesale replace of the link's share list,
// pushed to the partner immediately (no reconnect needed).
func (s *Server) AdminSetPeerLinkShare(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		ModelIDs *[]int64 `json:"model_ids"`
		GroupIDs *[]int64 `json:"group_ids"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Patch semantics: an omitted field keeps the stored half of the list
	// (the editor PUTs both halves anyway; a script editing one half must
	// not silently empty the other). The defaulting happens INSIDE the
	// store's transaction: reading here and writing there was a
	// read-modify-write across two transactions, so two concurrent partial
	// PUTs each merged a stale half and the last commit silently reverted
	// the other — invisible to both responses (#135).
	modelIDs, groupIDs, err := store.SetPeerLinkSharePatch(s.DB, id, in.ModelIDs, in.GroupIDs)
	if err != nil {
		peerLinkErr(w, err, "share list update failed")
		return
	}
	link, _ := store.PeerLinkByID(r.Context(), s.DB, id)
	name := ""
	if link != nil {
		name = link.Name
	}
	s.audit(c, "peering.share", name,
		fmt.Sprintf("models=%d groups=%d", len(modelIDs), len(groupIDs)))
	if s.Fed != nil {
		s.Fed.PeerLinkShareChanged(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"model_ids": nzInts(modelIDs), "group_ids": nzInts(groupIDs)})
}

func nzInts(v []int64) []int64 {
	if v == nil {
		return []int64{}
	}
	return v
}

func nzSlice[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}
