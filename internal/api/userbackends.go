// Self-service backends (ticket #35): user-owned backend registration behind
// the user_backends admin toggle. The whole surface is gated per request —
// off (the default) every route answers exactly like a route that does not
// exist, so disabling the feature is byte-identical to not having it.
//
// Trust model: the toggle is meant for spoke / standalone deployments — one
// user's home box or a small group of colleagues, people the operator
// already trusts. On a hub it stays off: user capacity arrives through
// federation (spokes connect as peer backends, owned via peers.owner_user_id),
// so hub users never need to register backends directly. There is no
// role-based enforcement — it is a plain operator choice, documented.
//
// Ownership is the fairness unit (ledger rule 2): a created backend's owner
// is auto-assigned to the caller, so user hardware earns red-limit quota
// with no extra code. Materialized peer://hub:// rows are never user-owned
// or listable here (the store guards enforce it), and remote:// rows can only
// arrive in a user's list when an admin assigned one (#19) — creating and
// managing remote backends stays admin-only.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// defaultUserBackendsMax is the per-user backend cap when USER_BACKENDS_MAX
// is unset (struct-literal Server builds and a zero config both land here).
const defaultUserBackendsMax = 5

// settingBool reads a "0"/"1" settings row under a caller ctx (#274).
// Absent or unreadable = false: both user_backends flags are opt-in, and a
// DB hiccup must not silently expose the surface (the opposite polarity of
// version_warn, whose default is on — there failing open keeps a warning
// visible; here it would open a feature).
func settingBool(ctx context.Context, db *sql.DB, key string) bool {
	v, err := store.GetSettingContext(ctx, db, key)
	switch {
	case err == nil:
		return v == "1"
	case errors.Is(err, store.ErrNotFound):
		return false
	default:
		log.Printf("relay: setting %s read failed: %v (keeping default off)", key, err)
		return false
	}
}

// The two flag readers mint the request-bound ctx here, at the innermost
// owner of the store read (#274): every caller is a request handler, and
// under a pool wedge the gate must answer at hotReadTimeout — through
// settingBool's documented fail-closed polarity — instead of parking on
// conn acquisition. See hotReadTimeout's comment for the bound's rationale.
func (s *Server) userBackendsEnabled(r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	return settingBool(ctx, s.DB, "user_backends")
}

// userBackendsAllowPrivate reports whether the link-local/metadata block on
// user-supplied base_urls is relaxed (see checkUserBackendURL).
func (s *Server) userBackendsAllowPrivate(r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	return settingBool(ctx, s.DB, "user_backends_allow_private")
}

// userBackendsCap resolves the per-user backend cap: 0 (unset) takes the
// documented default 5, a negative value means unlimited.
func (s *Server) userBackendsCap() int {
	if s.UserBackendsMax == 0 {
		return defaultUserBackendsMax
	}
	return s.UserBackendsMax
}

// UserBackends gates the self-service surface on the user_backends setting.
// Off, the request is answered with http.NotFound — byte-for-byte what the
// SPA fallback already returns for an unknown /api/ path today — and this
// happens BEFORE auth on purpose: today an unauthenticated GET /api/backends
// gets that same plain 404, not a 401, so the disabled feature must not
// introduce one. On, the caller's Auth-wrapped handler takes over.
func (s *Server) UserBackends(next func(w http.ResponseWriter, r *http.Request, c *auth.Claims)) http.HandlerFunc {
	authed := s.Auth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.userBackendsEnabled(r) {
			http.NotFound(w, r)
			return
		}
		authed(w, r)
	}
}

// ---------------------------------------------------------------- SSRF guard

// ssrfBlockedNets: link-local v4 (which contains the cloud-metadata address
// 169.254.169.254 every major cloud answers on) and link-local v6. That is
// the documented default block — private ranges (RFC1918) and loopback are
// deliberately ALLOWED: the intended deployments are trusted (a home box or
// a small group), and the user's own engine usually IS on localhost or the
// LAN, so blocking those would break the feature's primary use case.
// user_backends_allow_private=true drops this check entirely: it relaxes
// exactly the link-local + cloud-metadata block, nothing else (private
// ranges were never blocked).
var ssrfBlockedNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{"169.254.0.0/16", "fe80::/10"} {
		if _, n, err := net.ParseCIDR(cidr); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

var errSSRFBlocked = errors.New("base_url resolves to a blocked address (link-local / cloud-metadata); an admin can allow it with user_backends_allow_private")

// checkUserBackendURL is the cheap defence-in-depth on a user-supplied URL:
// the relay fetches base_url server-side (probe, health, proxy), so a user
// could otherwise aim it at link-local or cloud-metadata targets. Resolve
// and check at write time: every IP the host resolves to must sit outside
// the blocked ranges; an unresolvable host is refused (nothing to check,
// and a later DNS answer could be anything). Residual risk: DNS rebinding
// between this check and the later fetch is NOT defended — this is a guard
// rail for trusted deployments, not a hard boundary (documented).
//
// The lookup runs under the request ctx with a hard 3 s cap (scan2 #19):
// net.LookupIP has no deadline, so a hung resolver (broken /etc/resolv.conf,
// a black-holed upstream) parked the admin request — and its slot in any
// client retry loop — indefinitely. A timeout is an honest "does not
// resolve": refuse the URL rather than accept an unchecked host.
func checkUserBackendURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("base_url must be a valid URL")
	}
	host := u.Hostname() // strips brackets and any %zone id
	if host == "" {
		return errors.New("base_url must include a host")
	}
	// Defence-in-depth twin of the shape gate (#227 C.112): a userinfo
	// credential would persist verbatim and echo into the admin views and the
	// audit trail. REJECT, never strip (matches the hub-dial rule #71); the
	// error names the field, never the value.
	if u.User != nil {
		return errors.New("base_url must not carry credentials (no user:pass@host)")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ipBlocked(ip) {
			return errSSRFBlocked
		}
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(dctx, host)
	if err != nil || len(addrs) == 0 {
		return errors.New("base_url host does not resolve")
	}
	for _, a := range addrs {
		if ipBlocked(a.IP) {
			return errSSRFBlocked
		}
	}
	return nil
}

func ipBlocked(ip net.IP) bool {
	for _, n := range ssrfBlockedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- handlers

// UserListBackends serves GET /api/backends: the caller's own backends only
// (admins keep the full view on /api/admin/backends), with the same live
// health verdict the admin page shows.
func (s *Server) UserListBackends(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	backends, err := store.ListBackendsByOwner(s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": s.backendViews(r.Context(), backends)})
}

// UserGetBackend serves GET /api/backends/{id} (own only; anything else is
// a 404 — no existence leak).
func (s *Server) UserGetBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	b, err := store.BackendOwnedBy(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, s.backendViews(r.Context(), []store.Backend{*b})[0])
}

// UserCreateBackend serves POST /api/backends: create a backend owned by the
// caller (owner auto-assigned — the fairness credit is the point). Body =
// {name, base_url, api_key}; owner_user_id is not accepted here (the owner
// IS the caller). Creation is rate-limited (per-user bucket riding the login
// tier's sizing) and capped per user (USER_BACKENDS_MAX).
func (s *Server) UserCreateBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	// The bucket first: a script hammering creation pays a 429 before any
	// decode, DB read or upstream validation. Keyed per user (the Auth
	// wrapper already bounded the socket-level flood; this bounds one
	// honest account's creation churn).
	if ok, wait := s.userBackendCreateLimiter().Allow("u:"+strconv.FormatInt(c.UserID, 10), time.Now()); !ok {
		w.Header().Set("Retry-After", retryAfter(wait))
		writeErr(w, http.StatusTooManyRequests, "too many backend creations, slow down")
		return
	}
	var in struct {
		Name    string `json:"name"`
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	if in.Name == "" || !urlRe.MatchString(in.BaseURL) {
		writeErr(w, http.StatusBadRequest, "name required and base_url must start with http:// or https://")
		return
	}
	// The same deep gate the admin door carries (#227 C.112): userinfo must
	// not ride through even when the SSRF resolver check is relaxed below.
	if err := checkBackendBaseURL(in.BaseURL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.userBackendsAllowPrivate(r) {
		if err := checkUserBackendURL(r.Context(), in.BaseURL); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if limit := s.userBackendsCap(); limit > 0 {
		n, err := store.CountBackendsByOwner(s.DB, c.UserID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "backend create failed")
			return
		}
		if n >= limit {
			writeErr(w, http.StatusBadRequest,
				fmt.Sprintf("backend limit reached: this account may own at most %d backends (USER_BACKENDS_MAX) — delete one or ask an admin", limit))
			return
		}
	}
	// The cap is enforced INSIDE the insert (single statement): the friendly
	// count above is only the fast path — concurrent burst POSTs would all
	// pass a separate count and every one of them would insert.
	b, err := store.CreateBackendWithOwnerCapped(s.DB, in.Name, in.BaseURL, in.APIKey, c.UserID, s.userBackendsCap())
	switch {
	case errors.Is(err, store.ErrCapFull):
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("backend limit reached: this account may own at most %d backends (USER_BACKENDS_MAX) — delete one or ask an admin", s.userBackendsCap()))
		return
	case errors.Is(err, store.ErrExists):
		writeErr(w, http.StatusConflict, "backend name taken")
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "backend create failed")
		return
	}
	s.audit(c, "backend.create", b.Name, b.BaseURL)
	writeJSON(w, http.StatusCreated, b)
}

// UserUpdateBackend serves PATCH /api/backends/{id} (own only): the user-
// writable field set is name, base_url, api_key, enabled. owner_user_id and
// draining are admin-only and REFUSED when mentioned (a client that believes
// it set draining must hear "no", not have the field silently dropped).
func (s *Server) UserUpdateBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Name    *string `json:"name"`
		BaseURL *string `json:"base_url"`
		APIKey  *string `json:"api_key"`
		Enabled *bool   `json:"enabled"`
		// Admin-only fields, detected by presence: a raw message is nil
		// exactly when the key is absent from the body.
		OwnerUserID json.RawMessage `json:"owner_user_id"`
		Draining    json.RawMessage `json:"draining"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.OwnerUserID != nil || in.Draining != nil {
		writeErr(w, http.StatusBadRequest, "owner_user_id and draining are admin-only fields")
		return
	}
	// Read the row through the owner guard first: a foreign id is a 404
	// before any validation noise, and the current base_url is needed to
	// tell a round-trip echo from a real change (an admin-assigned remote://
	// row echoes base_url = remote://<id> when the client edits another
	// field — the echo must pass, a real change must not, same rule as the
	// admin PATCH).
	cur, err := store.BackendOwnedBy(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if in.BaseURL != nil {
		trimmed := strings.TrimSpace(*in.BaseURL)
		if _, isRemote := store.RemoteBackendID(cur.BaseURL); isRemote {
			if trimmed != cur.BaseURL {
				writeErr(w, http.StatusBadRequest,
					"remote backends are addressed by their connect token, not a base_url")
				return
			}
			in.BaseURL = nil // identical echo: drop it, urlRe must not see remote://
		} else {
			if !urlRe.MatchString(trimmed) {
				writeErr(w, http.StatusBadRequest, "base_url must start with http:// or https://")
				return
			}
			if err := checkBackendBaseURL(trimmed); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if trimmed != cur.BaseURL && !s.userBackendsAllowPrivate(r) {
				if err := checkUserBackendURL(r.Context(), trimmed); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
			}
			in.BaseURL = &trimmed
		}
	}
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			writeErr(w, http.StatusBadRequest, "name cannot be empty")
			return
		}
		in.Name = &trimmed
	}
	// Catalog guard (mirrors the delete's 409): a row whose models the
	// shared public catalog serves must not be switched off or repointed
	// behind everyone's back — disabling takes the shared models offline and
	// a real base_url change reroutes everyone's traffic (and prompts) to a
	// new upstream, with none of the friction the delete imposes. Name and
	// api_key edits stay allowed: they neither hide nor reroute the models.
	// Both fields are compared against the CURRENT row so a full-object
	// PATCH round-trip passes: an enabled:false ECHO on an already-disabled
	// row (reachable — the admin path has no catalog guard, so
	// "disabled + catalog models" exists) is not a disable any more than an
	// echoed base_url is a repoint (ocr round).
	if cur.ModelCount > 0 && ((in.Enabled != nil && !*in.Enabled && cur.Enabled) ||
		(in.BaseURL != nil && strings.TrimRight(*in.BaseURL, "/") != cur.BaseURL)) {
		writeErr(w, http.StatusConflict,
			"backend still has catalog models; remove them first (or ask an admin)")
		return
	}
	b, err := store.UpdateBackendOwned(s.DB, id, c.UserID, in.Name, in.BaseURL, in.APIKey, in.Enabled)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "backend name taken")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "backend update failed")
		return
	}
	s.catalogChanged()
	var changed []string
	if in.Name != nil {
		changed = append(changed, "name="+*in.Name)
	}
	if in.BaseURL != nil {
		changed = append(changed, "base_url="+*in.BaseURL)
	}
	if in.APIKey != nil {
		changed = append(changed, "api_key") // the fact only, never the key
	}
	if in.Enabled != nil {
		changed = append(changed, fmt.Sprintf("enabled=%v", *in.Enabled))
	}
	s.audit(c, "backend.update", b.Name, strings.Join(changed, " "))
	writeJSON(w, http.StatusOK, b)
}

// UserDeleteBackend serves DELETE /api/backends/{id} (own only). Catalog
// models on the backend block the delete with 409 (the companion user-model
// surface will give owners a way to remove them; until then an admin does).
func (s *Server) UserDeleteBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	name := fmt.Sprintf("#%d", id)
	if b, err := store.BackendOwnedBy(s.DB, id, c.UserID); err == nil {
		name = b.Name
	}
	err = store.DeleteBackendOwned(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "backend not found")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "backend delete failed")
	default:
		s.audit(c, "backend.delete", name, "")
		s.catalogChanged()
		w.WriteHeader(http.StatusNoContent)
	}
}

// UserProbeBackend serves POST /api/backends/{id}/probe (own only): the
// user-facing sync entry — the shared admin probe flow runs against the
// caller's backend (discovery proposes; nothing is auto-added).
func (s *Server) UserProbeBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := store.BackendOwnedBy(s.DB, id, c.UserID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "backend not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.serveProbeBackend(w, r, id)
}

// UserAddBackendModels serves POST /api/backends/{id}/models (own only):
// bulk-adds discovered ids for the caller's backend through the shared
// admin flow.
func (s *Server) UserAddBackendModels(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := store.BackendOwnedBy(s.DB, id, c.UserID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "backend not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.serveAddBackendModels(w, r, id, c)
}
