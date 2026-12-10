// Admin API: users, backends + discovery, model catalog, settings.
package api

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-relay/internal/admission"
	"llm-relay/internal/auth"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// ---------------------------------------------------------------- users

func (s *Server) AdminListUsers(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	users, err := store.ListUsers(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) AdminCreateUser(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		Role        string `json:"role"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || len(in.Password) < minPassBytes {
		writeErr(w, http.StatusBadRequest, errCreateUserFormPassShort)
		return
	}
	if len(in.Password) > maxPassBytes {
		writeErr(w, http.StatusBadRequest, errPasswordTooLong)
		return
	}
	// The shared username gate (#83 cap, #135 reserved actors) — the same
	// rules the signup applies, now also guarding the #134 rename paths.
	// An account named "system" or "user#7" would forge machine-channel /
	// vanished-account actors in the append-only trail.
	if _, bad := validateUsername(in.Username); bad != "" {
		writeErr(w, http.StatusBadRequest, bad)
		return
	}
	// display_name is the sibling free-text field on this request (#83
	// ocr round): trim + cap it here too, or one admin POST still parks
	// a megabyte row (decode caps the body at 1 MiB).
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if len(in.DisplayName) > maxDisplayNameBytes {
		writeErr(w, http.StatusBadRequest, errDisplayNameTooLong)
		return
	}
	if in.Role != "admin" && in.Role != "user" {
		in.Role = "user"
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	user, err := store.CreateUser(s.DB, in.Username, in.DisplayName, hash, in.Role)
	if errors.Is(err, store.ErrExists) {
		writeErr(w, http.StatusConflict, "username taken")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "user create failed")
		return
	}
	// Audit BEFORE the re-read: the account is committed the moment
	// CreateUser returns, and a committed change must never sit unaudited
	// behind a 500 (same rule as AdminUpdateUser) — the created user
	// carries everything the trail needs (role, name).
	s.audit(c, "user.create", user.Username, "role="+user.Role)
	// Re-read so the response carries the DB defaults (price_multiplier=1).
	user, err = store.UserByID(s.DB, user.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "user create failed")
		return
	}
	writeJSON(w, http.StatusCreated, user)
}

func (s *Server) AdminUpdateUser(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Password        *string  `json:"password"`
		Disabled        *bool    `json:"disabled"`
		Role            *string  `json:"role"`
		DisplayName     *string  `json:"display_name"`
		PriceMultiplier *float64 `json:"price_multiplier"`
		// Username renames the account (#134) — the admin lever over ANY
		// user for what /api/me does to one's own account. The #83 note
		// that this handler had no username field is superseded: rename is
		// now a supported writer, guarded by the same validateUsername
		// gate create uses and collision-checked against login semantics
		// (409 on a taken name). The original name lands in
		// previous_username (admin-visible only); sessions and API keys
		// are untouched.
		Username *string `json:"username"`
		// FedRedLimit is the per-user fairness red-limit override
		// (ticket #26), same tri-state as owner_user_id on backends:
		// absent = unchanged; negative (e.g. -1) = clear the override and
		// inherit the global limit; ≥ 0 = the maximum red for this account,
		// in the global unit.
		FedRedLimit *float64 `json:"fed_red_limit"`
		// FedRedExempt is the explicit exempt switch for the same override
		// (ticket #58): true stores the negative sentinel (the account is
		// never cut off, whatever the global limit), false clears back to
		// inherit. Exempt is an explicit flag rather than a fed_red_limit
		// value because the documented meaning of a negative fed_red_limit
		// is "clear to inherit" (api-contract): repurposing -1 would
		// silently turn every old clear call into an unlimited grant —
		// the worst possible inversion. Mutually exclusive with
		// fed_red_limit in the same PATCH.
		FedRedExempt *bool `json:"fed_red_exempt"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.PriceMultiplier != nil && (*in.PriceMultiplier <= 0 || *in.PriceMultiplier > 1000) {
		writeErr(w, http.StatusBadRequest, "price_multiplier must be greater than 0 and at most 1000")
		return
	}
	if in.FedRedLimit != nil && *in.FedRedLimit >= 0 && *in.FedRedLimit > 1e12 {
		writeErr(w, http.StatusBadRequest, "fed_red_limit must be at most 1e12 (negative clears the override)")
		return
	}
	// Exempt and an explicit limit are contradictory instructions in one
	// PATCH (#58); refuse rather than pick a winner by field order.
	if in.FedRedExempt != nil && *in.FedRedExempt && in.FedRedLimit != nil {
		writeErr(w, http.StatusBadRequest, "fed_red_exempt and fed_red_limit are mutually exclusive")
		return
	}
	// An admin must not lock themselves out.
	if id == c.UserID && ((in.Disabled != nil && *in.Disabled) || (in.Role != nil && *in.Role != "admin")) {
		writeErr(w, http.StatusBadRequest, "you cannot disable or demote your own account")
		return
	}
	// The "never zero enabled admins" rule lives inside store.UpdateUser's
	// transaction: counting here would race a concurrent demote of the only
	// other admin (both checks pass, both edits land, no admin is left).
	var hash *string
	if in.Password != nil {
		if len(*in.Password) < minPassBytes {
			writeErr(w, http.StatusBadRequest, errPasswordTooShort)
			return
		}
		if len(*in.Password) > maxPassBytes {
			writeErr(w, http.StatusBadRequest, errPasswordTooLong)
			return
		}
		h, err := auth.HashPassword(*in.Password)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		hash = &h
	}
	if in.Role != nil && *in.Role != "admin" && *in.Role != "user" {
		writeErr(w, http.StatusBadRequest, "role must be admin or user")
		return
	}
	// display_name gets the same trim + cap as the other writers (#83
	// ocr round): this PATCH passed it through untrimmed and uncapped, so
	// an admin edit could park a megabyte value in the row.
	if in.DisplayName != nil {
		trimmed := strings.TrimSpace(*in.DisplayName)
		if len(trimmed) > maxDisplayNameBytes {
			writeErr(w, http.StatusBadRequest, errDisplayNameTooLong)
			return
		}
		in.DisplayName = &trimmed
	}
	// The rename (#134) gets the same trim + cap + reserved-actor gate as
	// create; resolved here so a bad name fails the whole PATCH before
	// anything lands.
	if in.Username != nil {
		name, bad := validateUsername(*in.Username)
		if bad != "" {
			writeErr(w, http.StatusBadRequest, bad)
			return
		}
		in.Username = &name
	}
	// The rename rides the SAME store tx as every other field (review
	// #134): a collision answers 409 and the last-admin guard answers 400
	// with NOTHING landed — no rename-then-later-guard partial. The `before`
	// read only exists to name the old username in the audit entry; a
	// rename to the account's current name stays a silent no-op.
	var before *store.User
	if in.Username != nil {
		var berr error
		before, berr = store.UserByID(s.DB, id)
		if berr != nil {
			if errors.Is(berr, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "user not found")
			} else {
				writeErr(w, http.StatusInternalServerError, "user update failed")
			}
			return
		}
	}
	user, err := store.UpdateUserWithUsername(s.DB, id, in.Username, hash, in.Disabled, in.Role, in.DisplayName, in.PriceMultiplier)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "user not found")
		return
	case errors.Is(err, store.ErrExists):
		writeErr(w, http.StatusConflict, "username taken")
		return
	case errors.Is(err, store.ErrLastAdmin):
		writeErr(w, http.StatusBadRequest, "this is the last enabled admin account")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "user update failed")
		return
	}
	if before != nil && before.Username != user.Username {
		// Actor = the admin acting; target = the account's NEW name;
		// the detail names both halves of the move.
		s.audit(c, "user.rename", user.Username, before.Username+" → "+user.Username)
	}
	// Audit detail: which fields actually moved (never the password
	// itself). Built before the override write so the failure path below
	// can still record what DID land (review #4).
	var changed []string
	if in.Password != nil {
		changed = append(changed, "password")
	}
	if in.Disabled != nil {
		changed = append(changed, fmt.Sprintf("disabled=%v", *in.Disabled))
	}
	if in.Role != nil {
		changed = append(changed, "role="+*in.Role)
	}
	if in.DisplayName != nil {
		changed = append(changed, "display_name")
	}
	if in.PriceMultiplier != nil {
		changed = append(changed, fmt.Sprintf("price_multiplier=%g", *in.PriceMultiplier))
	}
	// The red-limit override (ticket #26) rides its own single-column write
	// (see the tri-state note on the input struct): UpdateUser's signature
	// stays at its current width and the override is one idempotent scalar.
	// If this write fails after the others landed, the response says failed
	// and the admin retries — but the landed edits are audited FIRST: a
	// committed password/role/disable change must never sit unaudited just
	// because a later field in the same PATCH failed (review #4).
	//
	// The column holds three states (#58): NULL = inherit, ≥ 0 = explicit
	// limit, the negative sentinel = exempt (FedRedCheck treats any
	// negative effective limit as off). fed_red_exempt=true writes the
	// sentinel; fed_red_exempt=false behaves exactly like a negative
	// fed_red_limit (clear to inherit), so both spellings of "inherit"
	// land in the same place.
	if in.FedRedLimit != nil || in.FedRedExempt != nil {
		exempt := in.FedRedExempt != nil && *in.FedRedExempt
		var lim *float64
		switch {
		case exempt:
			off := store.FedRedOff
			lim = &off
		case in.FedRedLimit != nil && *in.FedRedLimit >= 0:
			lim = in.FedRedLimit
		}
		if err := store.SetUserFedRedLimit(s.DB, id, lim); err != nil {
			s.audit(c, "user.update", user.Username,
				strings.Join(append(changed, "fed_red_limit=FAILED"), " "))
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "user not found")
			} else {
				writeErr(w, http.StatusInternalServerError, "user update failed")
			}
			return
		}
		// Audit wording names the STATE, never the raw sentinel: an audit
		// reader must see "exempt", not decode "-1" (#58).
		switch {
		case exempt:
			changed = append(changed, "fed_red_limit=exempt")
		case lim == nil:
			changed = append(changed, "fed_red_limit=inherit")
		default:
			changed = append(changed, fmt.Sprintf("fed_red_limit=%g", *lim))
		}
		if fresh, uerr := store.UserByID(s.DB, id); uerr != nil {
			// The override write committed; the re-read only failed. The
			// change landed, so audit it before the 500 (review #9's rule
			// applied to this path): the trail must never miss a commit.
			// `user` still holds the pre-override view (never nil here).
			s.audit(c, "user.update", user.Username, strings.Join(changed, " "))
			writeErr(w, http.StatusInternalServerError, "user update failed")
			return
		} else {
			user = fresh
		}
	}
	s.audit(c, "user.update", user.Username, strings.Join(changed, " "))
	writeJSON(w, http.StatusOK, user)
}

// AdminSignOutAll serves POST /api/admin/users/{id}/sign-out-all: bumps the
// account's token epoch so every dashboard JWT minted before now is dead
// (ticket #57). This is the force-logout lever — a stolen or forgotten
// session (remember-me tokens included) dies at the victim's next request
// without waiting for the token's exp. The target must sign in again; API
// keys are untouched (they authenticate /v1, not the dashboard). Allowed on
// the admin's own account: signing yourself out is a legitimate use.
func (s *Server) AdminSignOutAll(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if err := store.BumpUserTokenEpoch(s.DB, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "sign-out failed")
		return
	}
	// The epoch is committed; resolve the name for the trail (a re-read
	// failure must not hide the commit — audit with the id as the target).
	target := strconv.FormatInt(id, 10)
	if u, uerr := store.UserByID(s.DB, id); uerr == nil {
		target = u.Username
	}
	s.audit(c, "user.signout", target, "all dashboard sessions revoked")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// AdminDeleteUser serves DELETE /api/admin/users/{id}: permanent removal
// (the disable toggle stays the soft lever). Guards: nobody deletes their
// own account (same lockout logic as self-demote), and the store refuses
// deleting the last enabled admin or one who still owns federation
// servers. Keys die with the account; usage history survives.
func (s *Server) AdminDeleteUser(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if id == c.UserID {
		writeErr(w, http.StatusBadRequest, "you cannot delete your own account")
		return
	}
	name := fmt.Sprintf("#%d", id)
	if u, err := store.UserByID(s.DB, id); err == nil {
		name = u.Username
	}
	err = store.DeleteUser(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "user not found")
	case errors.Is(err, store.ErrLastAdmin):
		writeErr(w, http.StatusBadRequest, "this is the last enabled admin account")
	case errors.Is(err, store.ErrUserHasPeers):
		writeErr(w, http.StatusConflict, "user still owns federation servers - delete or reassign them first")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "user delete failed")
	default:
		s.audit(c, "user.delete", name, "account deleted")
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------------------------------------------------------------- backends

var urlRe = regexp.MustCompile(`^https?://[^ ]+$`)

// checkBackendBaseURL is the deep gate behind urlRe (#227 C.112): base_urls
// persist verbatim and echo into the admin views and the audit trail, so a
// userinfo credential ("user:pass@host") must never ride along. Posture:
// REJECT — never strip-and-persist (a stored value the operator did not type
// is a surprise), matching the hub-dial rule (#71) and peering's userinfo
// pin. Hostname() also catches the host-less "https://:443" the regex
// accepts. The error names the field; it never echoes the value back.
func checkBackendBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("base_url must start with http:// or https:// and include a host")
	}
	if u.User != nil {
		return errors.New("base_url must not carry credentials (no user:pass@host)")
	}
	return nil
}

// backendView is a store.Backend plus the live reachability verdict from the
// shared health cache (re-probed at most once per TTL). The stored
// last_probe_* fields only change when the admin presses Probe, so the page
// must not rely on them for "is it up right now".
type backendView struct {
	store.Backend
	Online    bool   `json:"online"`
	HealthErr string `json:"health_error,omitempty"`
}

func (s *Server) AdminListBackends(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	backends, err := store.ListBackends(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": s.backendViews(r.Context(), backends)})
}

// backendViews stamps each row with the live reachability verdict from the
// shared health cache — the shape both the admin Backends page and the
// self-service surface serve.
func (s *Server) backendViews(ctx context.Context, backends []store.Backend) []backendView {
	status := s.healthStatus().Status(ctx, backends)
	views := make([]backendView, 0, len(backends))
	for _, b := range backends {
		v := backendView{Backend: b, Online: status[b.ID].Online}
		if h := status[b.ID]; !h.Online {
			v.HealthErr = h.Err
		}
		views = append(views, v)
	}
	return views
}

func (s *Server) AdminCreateBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Name        string `json:"name"`
		BaseURL     string `json:"base_url"`
		APIKey      string `json:"api_key"`
		OwnerUserID *int64 `json:"owner_user_id"`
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
	if err := checkBackendBaseURL(in.BaseURL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// owner_user_id 0 (or absent) means "no owner"; a positive id is validated
	// by the store (clear ErrInvalid for a user that does not exist).
	owner := ownerFromBody(in.OwnerUserID)
	b, err := store.CreateBackendWithOwner(s.DB, in.Name, in.BaseURL, in.APIKey, owner)
	switch {
	case errors.Is(err, store.ErrExists):
		writeErr(w, http.StatusConflict, "backend name taken")
		return
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "backend create failed")
		return
	}
	s.audit(c, "backend.create", b.Name, b.BaseURL)
	writeJSON(w, http.StatusCreated, b)
}

// ownerFromBody maps a PATCH/POST owner_user_id to a store owner pointer:
// nil (absent) or 0 clears/omits the owner, a positive id sets it.
func ownerFromBody(v *int64) *int64 {
	if v == nil || *v == 0 {
		return nil
	}
	return v
}

func (s *Server) AdminUpdateBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Name        *string `json:"name"`
		BaseURL     *string `json:"base_url"`
		APIKey      *string `json:"api_key"`
		Enabled     *bool   `json:"enabled"`
		Draining    *bool   `json:"draining"`
		OwnerUserID *int64  `json:"owner_user_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.BaseURL != nil {
		// A remote backend's base_url (remote://<id>) is the registry key —
		// *changing* it would detach the live channel from its row. But
		// round-tripping the whole backend object (echoing base_url
		// unchanged while editing name/enabled) is a common admin-client
		// pattern and must keep working: only a real change is refused, an
		// identical echo is dropped so the urlRe check below — which would
		// reject remote:// — never sees it.
		cur, err := store.BackendByID(s.DB, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, "backend not found")
			return
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		if _, ok := store.RemoteBackendID(cur.BaseURL); ok {
			if *in.BaseURL != cur.BaseURL {
				writeErr(w, http.StatusBadRequest,
					"remote backends are addressed by their connect token, not a base_url")
				return
			}
			in.BaseURL = nil
		}
		// A synthetic (federated) backend's base_url (peer://…, hub://…) is
		// the federation channel key — rewriting it to an http(s) URL would
		// detach the live channel from its row (the next frame mints a
		// second row and the rewritten one orphans with its models), and
		// echoing it back would only trip the urlRe check below. Same
		// round-trip allowance as remote://: identical echo dropped, real
		// change refused.
		if _, _, ok := store.SyntheticBaseURL(cur.BaseURL); ok {
			if *in.BaseURL != cur.BaseURL {
				writeErr(w, http.StatusBadRequest,
					"federated backends are materialized from catalog frames; their base_url is managed by federation")
				return
			}
			in.BaseURL = nil
		}
	}
	if in.BaseURL != nil && !urlRe.MatchString(*in.BaseURL) {
		writeErr(w, http.StatusBadRequest, "base_url must start with http:// or https://")
		return
	}
	if in.BaseURL != nil {
		if err := checkBackendBaseURL(*in.BaseURL); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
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
	// Owner (ticket #12): validate the user exists up front so a bad id is a
	// clean 400 before any write, then apply it after the field update. An
	// owner_user_id of 0 clears the owner; absent leaves it unchanged.
	owner := ownerFromBody(in.OwnerUserID)
	if owner != nil {
		ok, err := store.UserExists(s.DB, *owner)
		switch {
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		case !ok:
			writeErr(w, http.StatusBadRequest, "owner user does not exist")
			return
		}
	}
	b, err := store.UpdateBackend(s.DB, id, in.Name, in.BaseURL, in.APIKey, in.Enabled, in.Draining)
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
	// Apply the owner change last (its own single UPDATE): the field update
	// above already committed. The owner passed the up-front existence check
	// above, but the store's in-statement guard (#285) can still refuse —
	// the user deleted in the window — and a vanished row is its own answer;
	// both classify below. Re-read through it so the response carries the
	// owner. A failure here must NOT skip the audit/catalog announce: the
	// field update is committed either way, and a committed change may never
	// sit unaudited (same rule as AdminUpdateUser) — record the change, then
	// surface the owner error.
	var ownerErr error
	if in.OwnerUserID != nil {
		b2, err := store.SetBackendOwner(s.DB, id, owner)
		switch {
		case err != nil:
			ownerErr = err
		default:
			b = b2
		}
	}
	// Enabled state gates what the catalog shares (both roles push).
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
	if in.Draining != nil {
		changed = append(changed, fmt.Sprintf("draining=%v", *in.Draining))
	}
	if in.OwnerUserID != nil {
		// Record the field only when it actually landed (the AdminUpdateUser
		// fed_red_limit convention): the audit must not claim a change that
		// SetBackendOwner failed to apply.
		if ownerErr != nil {
			// The id stays in the trail: "FAILED" alone does not say which
			// owner was attempted, and SetBackendOwner's failure can come
			// from its post-update re-read rather than the UPDATE itself —
			// the marker keeps the honest "not confirmed" claim while the
			// auditor still sees the intent (ocr round).
			changed = append(changed, fmt.Sprintf("owner=%d FAILED", *in.OwnerUserID))
		} else {
			changed = append(changed, fmt.Sprintf("owner=%d", *in.OwnerUserID))
		}
	}
	s.audit(c, "backend.update", b.Name, strings.Join(changed, " "))
	// Disabling a remote backend drops its live channel now: the token is
	// dead the moment the row says so, and a connector generating on a
	// disabled backend would only be refused downstream.
	if s.Remote != nil && in.Enabled != nil && !*in.Enabled {
		if _, ok := store.RemoteBackendID(b.BaseURL); ok {
			s.Remote.Kick(id, "backend disabled")
		}
	}
	if ownerErr != nil {
		// The committed field change is now announced + audited; report the
		// owner failure honestly (the field half did land). The 400 arm is
		// the #285 fold reaching the door: the store's in-statement guard
		// classifies a mid-window owner deletion as ErrInvalid, and the
		// contract (api-contract.md:145) has always promised 400 for it —
		// the same message the up-front check answers.
		switch {
		case errors.Is(ownerErr, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, "backend not found")
			return
		case errors.Is(ownerErr, store.ErrInvalid):
			writeErr(w, http.StatusBadRequest, "owner user does not exist")
			return
		}
		writeErr(w, http.StatusInternalServerError, "backend update failed")
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) AdminDeleteBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	name := fmt.Sprintf("#%d", id)
	if b, err := store.BackendByID(s.DB, id); err == nil {
		name = b.Name
	}
	err = store.DeleteBackend(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "backend not found")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "backend delete failed")
	default:
		s.audit(c, "backend.delete", name, "")
		if s.Remote != nil {
			s.Remote.Kick(id, "backend deleted")
		}
		s.catalogChanged()
		w.WriteHeader(http.StatusNoContent)
	}
}

// AdminProbeBackend probes the backend and returns discovered models diffed
// against the catalog. Discovery proposes; nothing is auto-added.
func (s *Server) AdminProbeBackend(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	s.serveProbeBackend(w, r, id)
}

// setModelRawEntries is the probe's evidence write (#132) behind a var:
// production behavior is identical to calling store.SetModelRawEntries (this
// is its only reference), and a test can make it fail to prove the probe
// VERDICT never depends on the diagnostic copy — the same reason RecordProbe's
// error is ignored below. A failed write costs the operator a stale (or
// absent) raw entry, never a wrong "backend is down" verdict.
var setModelRawEntries = store.SetModelRawEntries

// serveProbeBackend is the probe flow behind both the admin route and the
// self-service surface (ticket #35): the caller has already resolved and
// authorized the id; everything after that — synthetic refusal, remote
// channel probe, RecordProbe, catalog diff — is one shared implementation,
// so discovery semantics can never fork.
func (s *Server) serveProbeBackend(w http.ResponseWriter, r *http.Request, id int64) {
	b, err := store.BackendByID(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if _, _, syn := store.SyntheticBaseURL(b.BaseURL); syn {
		// peer://hub:// backends have no HTTP endpoint: their health IS the
		// federation channel, and their model list arrives via catalog
		// frames. Probing one would dial a fake hostname.
		writeErr(w, http.StatusBadRequest, "federation backends are served over the peer channel, not HTTP")
		return
	}
	var res proxy.ProbeResult
	if _, ok := store.RemoteBackendID(b.BaseURL); ok {
		// remote:// backends have no dialable endpoint either — the probe
		// rides the connector's live channel (GET /health + /v1/models
		// frames answered by the box against its engine).
		res = s.probeRemote(r, b)
	} else {
		res = proxy.Probe(r.Context(), b.BaseURL, b.APIKey)
	}

	var probeErr, version *string
	if !res.OK {
		probeErr = &res.Error
	}
	if res.Version != "" {
		version = &res.Version
	}
	_ = store.RecordProbe(s.DB, id, probeErr, version)

	type disc struct {
		ID        string `json:"id"`
		InCatalog bool   `json:"in_catalog"`
		ModelID   *int64 `json:"model_id"`
		// Engine-proposed meta (#37), omitted when the engine does not
		// advertise a value. These are a PROPOSAL only: the probe never
		// writes, so values already in the catalog — admin-set or not —
		// are never overwritten by a later probe. The sync UI offers to
		// apply them to the rows the admin chooses to add.
		ContextLength    int64 `json:"context_length,omitempty"`
		MaxTokensCap     int64 `json:"max_tokens_cap,omitempty"`
		MaxTokensDefault int64 `json:"max_tokens_default,omitempty"`
		// Detected modalities (#119): engine-declared fields first, pinned
		// name heuristics second, text/text default. ALWAYS emitted (no
		// omitempty — #119 ocr: an omitempty'd nil would drop the arrays
		// while "detected" still rendered, leaving a chip with nothing
		// under it); the marker says detection said something beyond the
		// default, the same "show what was guessed" idiom as the sizing
		// chips above. A proposal only: the probe never writes; the values
		// reach a row through the add call (source 'auto').
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
		Detected         bool     `json:"detected,omitempty"`
	}
	out := struct {
		OK      bool   `json:"ok"`
		Version string `json:"server_version"`
		Error   string `json:"error"`
		Models  []disc `json:"models"`
	}{OK: res.OK, Version: res.Version, Error: res.Error}

	if res.OK {
		inCatalog, err := store.ModelIDsForBackend(s.DB, id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Catalog rows this probe saw, mapped to the entry it replied (#132);
		// nil when the list and the catalog do not overlap at all.
		var rawEntries map[int64][]byte
		for _, dm := range res.Models {
			d := disc{ID: dm.ID, ContextLength: dm.ContextLength,
				MaxTokensCap: dm.MaxTokensCap, MaxTokensDefault: dm.MaxTokensDefault,
				// Detection always yields >= [text] per direction, so the
				// arrays are always real values now that omitempty is gone.
				InputModalities:  dm.InputModalities,
				OutputModalities: dm.OutputModalities}
			// detected = the pair says more than text/text (the default
			// needs no chip: nothing was guessed).
			if !(len(dm.InputModalities) == 1 && dm.InputModalities[0] == store.ModalityText &&
				len(dm.OutputModalities) == 1 && dm.OutputModalities[0] == store.ModalityText) {
				d.Detected = true
			}
			if id, ok := inCatalog[dm.ID]; ok {
				d.InCatalog = true
				d.ModelID = &id
				if len(dm.RawEntry) > 0 {
					if rawEntries == nil {
						rawEntries = map[int64][]byte{}
					}
					rawEntries[id] = dm.RawEntry
				}
			}
			out.Models = append(out.Models, d)
		}
		// #132: the probe's evidence, not its proposals. Every catalog value
		// a probe touches stays untouched (#37), but the raw entry the
		// detector just read is diagnostic state in the same class as the
		// probe verdict and server version RecordProbe books above: storing
		// it lets the drawer show what the engine said AFTER the engine moves
		// on, which is the whole point of "report a wrong detection". Rows the
		// probe did not see keep their previous entry. A write failure is
		// logged, never surfaced: the probe verdict stands on its own.
		if _, err := setModelRawEntries(s.DB, rawEntries); err != nil {
			log.Printf("admin: probe of backend %d could not store raw /v1/models entries: %v", id, err)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// AdminAddBackendModels bulk-adds discovered model ids to the catalog.
func (s *Server) AdminAddBackendModels(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	s.serveAddBackendModels(w, r, id, c)
}

// serveAddBackendModels is the bulk-add flow shared by the admin route and
// the self-service surface (ticket #35): the caller has already authorized
// the id; the existence check, batch limits, the store call and the audit
// (with the acting user) are one implementation.
func (s *Server) serveAddBackendModels(w http.ResponseWriter, r *http.Request, id int64, c *auth.Claims) {
	_, err := store.BackendByID(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	var in struct {
		ModelIDs []string `json:"model_ids"`
		// Modalities (#119): the probe's detected values per upstream id,
		// sent back by the sync UI with the rows the admin chose to add.
		// A NEW row is born with them (source 'auto'); rows already in the
		// catalog are never touched — a re-scan cannot overwrite declared
		// modalities any more than it can overwrite prices.
		Modalities map[string]store.ModalitySeed `json:"modalities"`
	}
	if err := decode(r, &in); err != nil || len(in.ModelIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "model_ids required")
		return
	}
	if len(in.ModelIDs) > 200 {
		writeErr(w, http.StatusBadRequest, "too many model_ids in one batch (max 200)")
		return
	}
	created, skipped, err := store.AddModels(s.DB, id, in.ModelIDs, in.Modalities)
	if err != nil {
		if errors.Is(err, store.ErrBadModality) {
			// A seed carried a value outside the modality enum — a client
			// mistake, not a create failure (same split as every other
			// door's enum refusal). ErrBadModality, NOT plain ErrInvalid:
			// AddModels can fail ErrInvalid for other reasons (bad backend,
			// duplicate row) and this message must not mislabel those
			// (#119 ocr).
			writeErr(w, http.StatusBadRequest, "invalid modality in modalities")
			return
		}
		writeErr(w, http.StatusInternalServerError, "model create failed")
		return
	}
	s.audit(c, "backend.models.add", fmt.Sprintf("#%d", id),
		fmt.Sprintf("created=%d skipped=%d", len(created), len(skipped)))
	s.catalogChanged()
	writeJSON(w, http.StatusCreated, map[string]any{"created": created, "skipped": skipped})
}

// ---------------------------------------------------------------- models

// adminModelRow is the GET /api/admin/models row shape: the full
// store.Model plus the health stamp (#144) the admin Model catalog renders
// — the same cached read and #113 fold as the public listing (#112), via
// the shared modelHealthFolds helper. The wrapper keeps the stamp off
// store.Model itself: that struct is marshaled on wire paths (fed catalog
// frames, /v1/models views) that must not grow admin-only display fields.
// omitempty pointers = absent on version skew; the page dashes absence
// rather than claiming offline (the user page's rule, Models.tsx).
type adminModelRow struct {
	store.Model
	Online   *bool `json:"online,omitempty"`
	Draining *bool `json:"draining,omitempty"`
}

func (s *Server) AdminListModels(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	models, err := store.ListModels(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Disabled rows are stamped too: the catalog shows them, and the live
	// view's skip-disabled rule is a routing concern, not a display one.
	online, draining := s.modelHealthFolds()
	rows := make([]adminModelRow, 0, len(models))
	for _, m := range models {
		on := effectiveOnline(online[m.BackendID], m.FedProviderOnline)
		dr := draining[m.BackendID]
		rows = append(rows, adminModelRow{Model: m, Online: &on, Draining: &dr})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": rows})
}

// maxUserListMembers bounds the fed_user_ids / fastpass_user_ids allowlists
// (#73), mirroring the maxGroupMembers guard in AdminUpdateGroup. The 1 MiB
// body cap still admits ~100k ids, and unlike a group list these are
// re-parsed on EVERY read of the row (store.parseIDList) and linearly scanned
// on every proxied request that consults the fast-pass allowlist — an
// oversized list taxes that model's request path permanently, not just the
// save. 256 is generous by orders of magnitude for both lists.
const maxUserListMembers = 256

// checkUserIDs validates a user-id allowlist before it is saved (#73): the
// list is capped, then every id must exist — checked in ONE IN-list query
// instead of one UserByID per id, so the save costs a single round-trip
// whatever the list size. Writes the failure response and reports false when
// the list must not be saved.
func (s *Server) checkUserIDs(w http.ResponseWriter, field string, ids []int64) bool {
	if len(ids) > maxUserListMembers {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(
			"%s lists too many users (max %d)", field, maxUserListMembers))
		return false
	}
	missing, err := store.MissingUserIDs(s.DB, ids)
	if err != nil {
		log.Printf("api: %s user existence check failed: %v", field, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return false
	}
	if len(missing) > 0 {
		// Same message as before the batching: unknown ids are a client
		// mistake, not a 404 about the model.
		writeErr(w, http.StatusBadRequest, field+" contains an unknown user")
		return false
	}
	return true
}

// maxPeerListMembers bounds the fed_peer_ids allowlist (#116), mirroring
// maxUserListMembers: the list is re-read on every relay push and per serve
// gate, and a hub's spoke count is small by construction. The store re-checks
// the same bound inside the write tx.
const maxPeerListMembers = 256

// checkPeerIDs validates a peer-id allowlist before it is saved (#116): the
// checkUserIDs shape — cap first, then one IN-list existence query. Writes
// the failure response and reports false when the list must not be saved.
func (s *Server) checkPeerIDs(w http.ResponseWriter, field string, ids []int64) bool {
	if len(ids) > maxPeerListMembers {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(
			"%s lists too many peers (max %d)", field, maxPeerListMembers))
		return false
	}
	missing, err := store.MissingPeerIDs(s.DB, ids)
	if err != nil {
		log.Printf("api: %s peer existence check failed: %v", field, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return false
	}
	if len(missing) > 0 {
		writeErr(w, http.StatusBadRequest, field+" contains an unknown peer")
		return false
	}
	return true
}

// validateModalityFields checks the #119 modality arrays against the closed
// enum before either door writes them (shared by the admin and owner PATCH
// handlers so both answer the same precise message; the store re-validates
// inside the tx as the backstop for non-API callers).
func validateModalityFields(in, out *[]string) error {
	for _, f := range []struct {
		name string
		val  *[]string
	}{{"input_modalities", in}, {"output_modalities", out}} {
		if f.val == nil {
			continue
		}
		if err := store.ValidateModalities(f.name, *f.val); err != nil {
			// Unwrap to the client-facing phrase: the ErrInvalid marker
			// is for store callers, the handler writes a plain 400.
			// errors.New states "a plain client-facing phrase" — no
			// re-formatting of an already-formatted string (#119 ocr).
			return errors.New(strings.TrimPrefix(err.Error(), store.ErrInvalid.Error()+": "))
		}
	}
	return nil
}

// fedRoleFromSettings reads the configured federation role straight from the
// settings table (the same source the store gates read, e.g. the peering
// guard in store/groups.go): the door must judge the role this instance is
// configured as, and the settings row IS that source — the live Manager is
// reconciled from it. A missing key is the standalone default.
func (s *Server) fedRoleFromSettings() string {
	role, err := store.GetSetting(s.DB, store.SettingFedRole)
	if errors.Is(err, store.ErrNotFound) || role == "" {
		return store.FedRoleStandalone // absent key = the standalone default
	}
	if err != nil {
		// A real read failure answers standalone too (fail-closed: the
		// borrowed door stays shut), but out loud — silence would hide an
		// outage behind a mysterious refusal (ocr #116).
		log.Printf("api: fed role setting read failed: %v (treating as standalone)", err)
		return store.FedRoleStandalone
	}
	return role
}

func (s *Server) AdminUpdateModel(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	// Every field must be a pointer (nil = not mentioned by the PATCH):
	// the federated freeze below reflection-scans ALL fields, so any field
	// added here is automatically peer-owned on a federated row unless it
	// is Alias (#52).
	var in struct {
		Name *string `json:"name"`
		// Alias (ticket #52): the admin-set local second name. nil = leave
		// alone, "" = clear. On a federated row it is the ONLY writable
		// field — see the carve-out below the federated guard.
		Alias           *string `json:"alias"`
		Enabled         *bool   `json:"enabled"`
		Visibility      *string `json:"visibility"`
		PriceIn         *int64  `json:"price_in"`
		PriceOut        *int64  `json:"price_out"`
		PriceCacheRead  *int64  `json:"price_cache_read"`
		PriceCacheWrite *int64  `json:"price_cache_write"`
		// PriceImage (#118): micro-units PER IMAGE — not the per-1M unit
		// the token prices use (the drawer copy spells the unit out). Rides
		// the same door as the token prices: the reflection freeze below
		// refuses it on a federated row the day it exists.
		PriceImage       *int64 `json:"price_image"`
		ContextLength    *int64 `json:"context_length"`
		ConcurrencyLimit *int64 `json:"concurrency_limit"`
		BusyThresholdPct *int64 `json:"busy_threshold_pct"`
		// Output-token limits (#37): the engine's per-request output ceiling
		// and default, carried in the engine's own names (0 = unset).
		MaxTokensCap     *int64   `json:"max_tokens_cap"`
		MaxTokensDefault *int64   `json:"max_tokens_default"`
		BenchTokPerS     *float64 `json:"bench_tok_per_s"`
		BenchPPTokPerS   *float64 `json:"bench_pp_tok_per_s"`
		// Federation sharing (plan 2026-11-22-relay-federation; ticket #21):
		// the per-model switch + user allowlist. fed_user_ids replaces the
		// allowlist wholesale and must ride together with
		// fed_visibility="allowlist".
		FedVisibility *string  `json:"fed_visibility"`
		FedUserIDs    *[]int64 `json:"fed_user_ids"`
		// FedPeerIDs (#116): the BORROWED-row allowlist — peer ids, not
		// users (usernames never cross spokes). Replaces the list wholesale
		// and, like fed_user_ids, is only accepted together with
		// fed_visibility="allowlist". Editable only on a hub-side borrowed
		// row (see the federated freeze below).
		FedPeerIDs *[]int64 `json:"fed_peer_ids"`
		// Admission fast-pass (ticket #33): concurrency_limit above is the
		// permanent gate; these configure the priority side.
		// fastpass_user_ids replaces the allowlist wholesale and is only
		// accepted together with fastpass_mode="allowlist" (same pairing
		// rule as fed_user_ids ↔ fed_visibility).
		FastpassMode     *string  `json:"fastpass_mode"`
		FastpassUserIDs  *[]int64 `json:"fastpass_user_ids"`
		FastpassSchedule *string  `json:"fastpass_schedule"`
		FastpassLimit    *int64   `json:"fastpass_limit"`
		FastpassSlots    *int64   `json:"fastpass_slots"`
		// Declared modalities (#119): JSON string arrays over the fixed
		// enum text|image|video|audio. Setting either flips the row's
		// modalities_source to 'manual' (store rule) — and on a federated
		// row the reflection freeze below refuses them automatically,
		// like every non-alias pointer field.
		InputModalities  *[]string `json:"input_modalities"`
		OutputModalities *[]string `json:"output_modalities"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			writeErr(w, http.StatusBadRequest, "name cannot be empty")
			return
		}
		in.Name = &trimmed
	}
	if in.Alias != nil {
		trimmed := strings.TrimSpace(*in.Alias)
		in.Alias = &trimmed
	}
	// A federated (materialized) row mirrors a peer's catalog: every field,
	// `enabled` included, is the peer's — an edit here "succeeds" and the next
	// catalog push silently overwrites the damage (the upsert re-enables a
	// disabled row), so the API refuses the whole PATCH the way the benchmark
	// guard does, before a single column is written. Even an empty body is
	// refused: with no writable field there is nothing a PATCH could legally
	// say. The durable kill switches are the peer/backend disable in the
	// Servers section; removal is per-peer there too.
	//
	// Ticket #52 carves the alias out of that freeze: it is a LOCAL routing
	// name — it never travels to the peer (forwarding rides fed_wire_name)
	// and the materializer leaves an admin alias alone across re-pushes — so
	// it is the one field this side owns on a foreign row. A PATCH that
	// mentions the alias AND anything else is still refused whole: the
	// client must hear "no" for the peer-owned fields, not watch them
	// silently dropped next to a successful alias write.
	federated, err := store.ModelIsFederated(s.DB, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Ticket #116 opens a narrow door on a HUB's borrowed rows (backend
	// peer://… with no connection segment — spoke-side borrowed rows ride
	// hub://c… or peer://c… and stay frozen: a spoke never re-advertises,
	// editing there would lie). The admin owns exactly three knobs there:
	// fed_visibility (off/all/allowlist — the re-share switch whose real
	// effect the relay filter and serve gates implement), visibility
	// (public/internal — the group-member use case) and enabled (the "I do
	// not want this model on my hub" switch, durable because the materializer
	// no longer re-applies it). Every other field stays peer-owned, and on a
	// spoke or standalone box the freeze is total as before — standalone has
	// no peers, so there is nothing a share flag could mean.
	hubBorrowed := false
	if federated && s.fedRoleFromSettings() == store.FedRoleHub {
		ref, _, rerr := store.ModelSyntheticRef(s.DB, id)
		if rerr != nil && !errors.Is(rerr, store.ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		hubBorrowed = ref.Kind == store.FedSchemePeer && ref.ConnID == 0
	}
	if federated {
		if in.Alias == nil && in.Enabled == nil && in.Visibility == nil &&
			in.FedVisibility == nil && in.FedPeerIDs == nil {
			writeErr(w, http.StatusBadRequest, "cannot edit a federated model's settings - managed by the peer")
			return
		}
		// The freeze is enforced by REFLECTION over the request struct, not
		// a hand-list (#52 review): every pointer field except the allowed
		// set is peer-owned, so a field added to the struct above can never
		// be silently writable on a federated row — it is refused the day it
		// exists. Every field is a pointer (nil = not mentioned), which is
		// what makes the IsNil sweep total.
		allowed := map[string]bool{"Alias": true}
		if hubBorrowed {
			allowed["Enabled"] = true
			allowed["Visibility"] = true
			allowed["FedVisibility"] = true
			allowed["FedPeerIDs"] = true
		}
		v := reflect.ValueOf(in)
		for i := range v.NumField() {
			if allowed[v.Type().Field(i).Name] {
				continue
			}
			if !v.Field(i).IsNil() {
				writeErr(w, http.StatusBadRequest,
					"only the alias can be edited on a federated model - every other field is managed by the peer")
				return
			}
		}
	}
	for _, p := range []*int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite, in.PriceImage} {
		if p != nil && *p < 0 {
			writeErr(w, http.StatusBadRequest, "prices cannot be negative")
			return
		}
	}
	for _, v := range []*int64{in.ContextLength, in.ConcurrencyLimit, in.FastpassLimit,
		in.FastpassSlots, in.MaxTokensCap, in.MaxTokensDefault} {
		if v != nil && *v < 0 {
			writeErr(w, http.StatusBadRequest, "values cannot be negative")
			return
		}
	}
	// Over 100 is meaningful: utilization stacks with parallel streams,
	// so e.g. 300 means "busy from 3 concurrent generations".
	if in.BusyThresholdPct != nil && (*in.BusyThresholdPct < 0 || *in.BusyThresholdPct > 10000) {
		writeErr(w, http.StatusBadRequest, "busy_threshold_pct must be 0-10000 (0 = default 80)")
		return
	}
	// Output-limit pair (#37 review): a stated default above a stated cap
	// is self-contradictory — the engine would truncate or reject what the
	// catalog just promised — so the pair is refused, checked against the
	// EFFECTIVE post-PATCH state (same discipline as the fast-pass gate
	// invariants). Clearing the cap (0 = unset) keeps a stated default:
	// 0 never wins, an unset cap states no ceiling to contradict (the
	// federation fold applies the same rule).
	if in.MaxTokensCap != nil || in.MaxTokensDefault != nil {
		cur, cerr := store.ModelByID(s.DB, id)
		if errors.Is(cerr, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "model not found")
			return
		} else if cerr != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		capV, defV := cur.MaxTokensCap, cur.MaxTokensDefault
		if in.MaxTokensCap != nil {
			capV = *in.MaxTokensCap
		}
		if in.MaxTokensDefault != nil {
			defV = *in.MaxTokensDefault
		}
		if capV > 0 && defV > capV {
			writeErr(w, http.StatusBadRequest, "max_tokens_default must not exceed max_tokens_cap")
			return
		}
	}
	if in.BenchTokPerS != nil {
		v := *in.BenchTokPerS
		if math.IsNaN(v) || math.IsInf(v, 0) {
			writeErr(w, http.StatusBadRequest, "bench_tok_per_s must be a finite number")
			return
		}
		if v < 0 {
			writeErr(w, http.StatusBadRequest, "bench_tok_per_s cannot be negative")
			return
		}
		// Same ceiling as a member weight (#163), because this column is what
		// a blank member weight seeds from: bounding only the weight would
		// still let an unspellable speed create an unspellable weight one step
		// later. bench_pp_tok_per_s keeps just the negative guard — it is a
		// display/range column and never seeds anything. The ceiling is the
		// shared store.MaxMemberWeight (#166).
		if v > store.MaxMemberWeight {
			writeErr(w, http.StatusBadRequest, "bench_tok_per_s is out of range (max 1e12)")
			return
		}
	}
	if in.BenchPPTokPerS != nil && *in.BenchPPTokPerS < 0 {
		writeErr(w, http.StatusBadRequest, "bench_pp_tok_per_s cannot be negative")
		return
	}
	if in.Visibility != nil && *in.Visibility != "public" && *in.Visibility != "internal" {
		writeErr(w, http.StatusBadRequest, "visibility must be public or internal")
		return
	}
	// Alias validation (#52): an alias equal to the row's own canonical name
	// is pointless ambiguity — refused with a precise message (the store
	// re-checks against the EFFECTIVE name inside the tx, so a PATCH that
	// also renames is caught there). Collisions with OTHER rows' names,
	// aliases and group names surface as 409 from the store guard.
	if in.Alias != nil && *in.Alias != "" {
		cur, cerr := store.ModelByID(s.DB, id)
		if errors.Is(cerr, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "model not found")
			return
		} else if cerr != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		if *in.Alias == cur.Name {
			writeErr(w, http.StatusBadRequest, "alias must differ from the model's own name")
			return
		}
	}
	// Federation sharing fields validate here, with every other field: a
	// PATCH that also renames the model must not commit the rename before
	// discovering fed_visibility is bogus (validate-then-mutate).
	fedVis := ""
	if in.FedVisibility != nil {
		fedVis = *in.FedVisibility
		if fedVis != store.FedVisOff && fedVis != store.FedVisAll &&
			fedVis != store.FedVisAllowlist && fedVis != store.FedVisOwner {
			writeErr(w, http.StatusBadRequest, "fed_visibility must be off, all, allowlist or owner")
			return
		}
	}
	// The allowlist only means something together with the allowlist
	// mode; requiring both in one call keeps the pair unambiguous (an
	// id-only PATCH could silently retarget a list the model no longer
	// uses).
	if in.FedUserIDs != nil && fedVis != store.FedVisAllowlist {
		writeErr(w, http.StatusBadRequest, "fed_user_ids requires fed_visibility=allowlist")
		return
	}
	// Unknown user ids are a client mistake, not a 404 about the model:
	// check them here so the store's ErrNotFound stays model-only. The list
	// is capped first (#73) — the cap is what keeps this check (and every
	// later read of the row) cheap.
	if in.FedUserIDs != nil && !s.checkUserIDs(w, "fed_user_ids", *in.FedUserIDs) {
		return
	}
	// Borrowed-row sharing (#116): the door's enum is narrower there —
	// 'owner' is user-derived and never valid on a borrowed row (the select
	// is off/all/allowlist). fed_peer_ids is the borrowed allowlist: only
	// meaningful on such a row, paired with fed_visibility=allowlist exactly
	// like fed_user_ids — and like fed_user_ids, an allowlist may be EMPTY
	// (#116 ocr): "nobody yet" is the state the UI needs while the admin
	// ticks the first peer, and it is fail-closed (fedBorrowVisible admits
	// no one), not a lie. Requiring a non-empty list made 'allowlist'
	// unselectable from the UI — a bare mode PATCH was a guaranteed 400.
	if hubBorrowed && fedVis == store.FedVisOwner {
		writeErr(w, http.StatusBadRequest, "fed_visibility on a borrowed model must be off, all or allowlist")
		return
	}
	if in.FedPeerIDs != nil && !hubBorrowed {
		writeErr(w, http.StatusBadRequest, "fed_peer_ids is only editable on a borrowed model")
		return
	}
	if in.FedPeerIDs != nil && fedVis != store.FedVisAllowlist {
		writeErr(w, http.StatusBadRequest, "fed_peer_ids requires fed_visibility=allowlist")
		return
	}
	if in.FedPeerIDs != nil && !s.checkPeerIDs(w, "fed_peer_ids", *in.FedPeerIDs) {
		return
	}
	// Admission fast-pass fields (ticket #33) validate with every other
	// field — validate-then-mutate — and the cross-field invariants are
	// checked against the EFFECTIVE post-PATCH values (current row + this
	// body), so the admin gets a precise message for the state the write
	// would produce ("zeroing both gates while fast-pass is on" is a PATCH
	// that only mentions concurrency_limit). The store re-validates the
	// same rules inside the tx (defense in depth for non-API callers).
	if in.FastpassMode != nil {
		switch *in.FastpassMode {
		case admission.ModeOff, admission.ModeOwner, admission.ModeAllowlist:
		default:
			writeErr(w, http.StatusBadRequest, "fastpass_mode must be off, owner or allowlist")
			return
		}
	}
	if in.FastpassSchedule != nil && *in.FastpassSchedule != "" {
		if _, _, serr := admission.ParseSchedule(*in.FastpassSchedule); serr != nil {
			writeErr(w, http.StatusBadRequest, "fastpass_schedule must be HH:MM-HH:MM (end before start wraps past midnight)")
			return
		}
	}
	if in.FastpassUserIDs != nil {
		// The allowlist only means something together with the allowlist
		// mode — same pairing rule as the fed list.
		if in.FastpassMode == nil || *in.FastpassMode != admission.ModeAllowlist {
			writeErr(w, http.StatusBadRequest, "fastpass_user_ids requires fastpass_mode=allowlist")
			return
		}
		if !s.checkUserIDs(w, "fastpass_user_ids", *in.FastpassUserIDs) {
			return
		}
	}
	if in.FastpassMode != nil || in.FastpassLimit != nil || in.FastpassSlots != nil || in.ConcurrencyLimit != nil {
		cur, cerr := store.ModelByID(s.DB, id)
		if errors.Is(cerr, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "model not found")
			return
		} else if cerr != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		conc, fpLimit, slots, mode := cur.ConcurrencyLimit, cur.FastpassLimit, cur.FastpassSlots, cur.FastpassMode
		if in.ConcurrencyLimit != nil {
			conc = *in.ConcurrencyLimit
		}
		if in.FastpassMode != nil {
			mode = *in.FastpassMode
		}
		if in.FastpassLimit != nil {
			fpLimit = *in.FastpassLimit
		}
		if in.FastpassSlots != nil {
			slots = *in.FastpassSlots
		}
		// A fast-pass with no queue in either state does nothing; the armed
		// limit may not exceed the permanent one; P is bounded by the gate
		// (with only the dynamic gate, by X — the runtime clamps to
		// min(P, fastpass_limit) while armed). With the EFFECTIVE mode off
		// the satellite columns are inert (the store clears them), so they
		// must not refuse an unrelated edit — only the gate rule applies.
		if mode != admission.ModeOff && conc <= 0 && fpLimit <= 0 {
			writeErr(w, http.StatusBadRequest, "fastpass needs a gate: set concurrency_limit or fastpass_limit above 0")
			return
		}
		if mode != admission.ModeOff {
			if conc > 0 && fpLimit > conc {
				writeErr(w, http.StatusBadRequest, "fastpass_limit must not exceed concurrency_limit")
				return
			}
			gate := conc
			if gate == 0 {
				gate = fpLimit
			}
			if slots != 0 && gate > 0 && slots > gate {
				writeErr(w, http.StatusBadRequest, "fastpass_slots must not exceed the model's limit")
				return
			}
		}
	}
	// Declared modalities (#119): the enum is closed, so an unknown value
	// is a client mistake with a precise message (the store re-validates
	// inside the tx as the non-API-caller backstop).
	if err := validateModalityFields(in.InputModalities, in.OutputModalities); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// One store transaction for the whole PATCH: the four independent calls
	// this replaces could commit the early fields and fail on a later one,
	// leaving a half-applied edit behind a "failed" response. On a borrowed
	// row (#116) the write goes through UpdateFedBorrowedPatch instead: a
	// narrow function whose writable columns ARE the door's promise, so the
	// generic patch machinery — prices, fast-pass, the user allowlist —
	// cannot be reached there even by a future handler slip.
	var m *store.Model
	if hubBorrowed {
		m, err = store.UpdateFedBorrowedPatch(s.DB, id, store.FedBorrowedPatch{
			Alias:         in.Alias,
			Enabled:       in.Enabled,
			Visibility:    in.Visibility,
			FedVisibility: fedVis,
			FedPeerIDs:    in.FedPeerIDs,
		})
	} else {
		m, err = store.UpdateModelPatch(s.DB, id, store.ModelPatch{
			Name:    in.Name,
			Alias:   in.Alias,
			Enabled: in.Enabled,
			Prices:  [4]*int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite},
			// Per-image price (#118): its own patch field — a different unit
			// (micro-units per image, not per 1M), so it never rides the
			// token-price array.
			PriceImage: in.PriceImage,
			// Manual visibility edit (group members included: re-exposing a
			// member is allowed, the resolution layer keeps the group in front
			// while it serves).
			Visibility:       in.Visibility,
			ContextLength:    in.ContextLength,
			ConcurrencyLimit: in.ConcurrencyLimit,
			BusyThresholdPct: in.BusyThresholdPct,
			MaxTokensCap:     in.MaxTokensCap,
			MaxTokensDefault: in.MaxTokensDefault,
			BenchTokPerS:     in.BenchTokPerS,
			BenchPPTokPerS:   in.BenchPPTokPerS,
			// The fed pair was validated up front; the store keeps the PATCH
			// semantics: an unmentioned list does not change (switching to
			// allowlist keeps the stored one), switching to off/all/owner
			// clears it on purpose.
			FedVisibility: fedVis,
			FedUserIDs:    in.FedUserIDs,
			// Fast-pass fields were validated up front (enum, schedule shape,
			// pairing, cross-field invariants); the store re-checks and writes.
			FastpassMode:     in.FastpassMode,
			FastpassUserIDs:  in.FastpassUserIDs,
			FastpassSchedule: in.FastpassSchedule,
			FastpassLimit:    in.FastpassLimit,
			FastpassSlots:    in.FastpassSlots,
			// Modalities (#119): validated up front; the store writes the
			// mentioned direction(s) and flips the source to manual.
			InputModalities:  in.InputModalities,
			OutputModalities: in.OutputModalities,
		})
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "model not found")
	case errors.Is(err, store.ErrConflict):
		// The alias guard and the rename guard both answer ErrConflict; the
		// body says which field walked onto a taken name (#52). A PATCH
		// naming both fields keeps the rename phrasing — the rename guard
		// runs first in the store tx, so it is the likelier source.
		if in.Alias != nil && in.Name == nil {
			writeErr(w, http.StatusConflict, "alias already in use")
		} else {
			writeErr(w, http.StatusConflict, "model name taken")
		}
	case errors.Is(err, store.ErrExists):
		// Rename onto a group-owned name (assertNoGroupName). Fixed
		// string: the store error text is an internal detail.
		writeErr(w, http.StatusConflict, "model name already in use")
	case errors.Is(err, store.ErrFedConfig):
		if hubBorrowed {
			// The borrowed door's enum is off/all/allowlist (an empty peer
			// list is a legal "nobody yet" — #116 ocr); the handler
			// pre-checks both rules, this is the store-backstop phrasing
			// for that narrower contract (#116).
			writeErr(w, http.StatusBadRequest,
				"fed_visibility on a borrowed model must be off, all or allowlist")
		} else {
			writeErr(w, http.StatusBadRequest, "fed_visibility must be off, all, allowlist or owner")
		}
	case errors.Is(err, store.ErrInvalid):
		// Backstop for the store-side re-validation (visibility, alias,
		// fast-pass invariants): the handler already checked the same rules
		// with precise messages, so this only catches non-API-shaped input
		// reaching the store. Fixed phrase — store error text is internal.
		writeErr(w, http.StatusBadRequest, "invalid model configuration")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "model update failed")
	default:
		var changed []string
		if in.Name != nil {
			changed = append(changed, "name="+*in.Name)
		}
		if in.Alias != nil {
			if *in.Alias == "" {
				changed = append(changed, "alias=(cleared)")
			} else {
				changed = append(changed, "alias="+*in.Alias)
			}
		}
		if in.Enabled != nil {
			changed = append(changed, fmt.Sprintf("enabled=%v", *in.Enabled))
		}
		if in.Visibility != nil {
			changed = append(changed, "visibility="+*in.Visibility)
		}
		if in.FedVisibility != nil {
			changed = append(changed, "fed_visibility="+*in.FedVisibility)
		}
		if in.FedUserIDs != nil {
			changed = append(changed, fmt.Sprintf("fed_user_ids=%d", len(*in.FedUserIDs)))
		}
		if in.FedPeerIDs != nil {
			// Count only (#116): same rule as fed_user_ids — the audit says
			// how the allowlist moved, not who is on it.
			changed = append(changed, fmt.Sprintf("fed_peer_ids=%d", len(*in.FedPeerIDs)))
		}
		if in.PriceIn != nil || in.PriceOut != nil || in.PriceCacheRead != nil || in.PriceCacheWrite != nil || in.PriceImage != nil {
			changed = append(changed, "prices")
		}
		if in.ContextLength != nil {
			changed = append(changed, fmt.Sprintf("context_length=%d", *in.ContextLength))
		}
		if in.ConcurrencyLimit != nil {
			changed = append(changed, fmt.Sprintf("concurrency_limit=%d", *in.ConcurrencyLimit))
		}
		if in.FastpassMode != nil {
			changed = append(changed, "fastpass_mode="+*in.FastpassMode)
		}
		if in.FastpassUserIDs != nil {
			// Count only: the ids are user references, the audit trail says
			// how the allowlist moved, not who is on it (same rule as
			// fed_user_ids).
			changed = append(changed, fmt.Sprintf("fastpass_user_ids=%d", len(*in.FastpassUserIDs)))
		}
		if in.FastpassSchedule != nil {
			changed = append(changed, "fastpass_schedule="+*in.FastpassSchedule)
		}
		if in.FastpassLimit != nil {
			changed = append(changed, fmt.Sprintf("fastpass_limit=%d", *in.FastpassLimit))
		}
		if in.FastpassSlots != nil {
			changed = append(changed, fmt.Sprintf("fastpass_slots=%d", *in.FastpassSlots))
		}
		if in.BusyThresholdPct != nil {
			changed = append(changed, fmt.Sprintf("busy_threshold_pct=%d", *in.BusyThresholdPct))
		}
		if in.MaxTokensCap != nil {
			changed = append(changed, fmt.Sprintf("max_tokens_cap=%d", *in.MaxTokensCap))
		}
		if in.MaxTokensDefault != nil {
			changed = append(changed, fmt.Sprintf("max_tokens_default=%d", *in.MaxTokensDefault))
		}
		if in.BenchTokPerS != nil || in.BenchPPTokPerS != nil {
			changed = append(changed, "bench speeds")
		}
		if in.InputModalities != nil {
			changed = append(changed, "input_modalities="+strings.Join(*in.InputModalities, ","))
		}
		if in.OutputModalities != nil {
			changed = append(changed, "output_modalities="+strings.Join(*in.OutputModalities, ","))
		}
		s.audit(c, "model.update", m.Name, strings.Join(changed, " "))
		s.catalogChanged()
		writeJSON(w, http.StatusOK, m)
	}
}

// AdminRedetectModel is the drawer's re-detect action (#119): re-run
// discovery detection for ONE catalog row against its engine's current
// /v1/models entry and write the result with source 'auto'. This is the
// one-click fix for "the engine advertises wrong": the drawer shows the
// stored pair next to what the engine says, and this applies what the
// engine says. It rides a dedicated endpoint rather than the backend probe
// because the probe must NEVER write (#37 invariant — a probe result that
// silently overwrote catalog values would break admin edits); a re-detect
// is an explicit human action, so the write belongs here, not there.
//
// The dial choice mirrors serveProbeBackend (remote:// rides the
// connector's channel, synthetic backends have no engine to ask). If the
// engine no longer offers this row's upstream id there is nothing to
// re-seed from — refuse honestly instead of silently flattening a
// hand-tuned row to text/text.
func (s *Server) AdminRedetectModel(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	m, err := store.ModelByID(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "model not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	b, err := store.BackendByID(s.DB, m.BackendID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if _, _, syn := store.SyntheticBaseURL(b.BaseURL); syn {
		writeErr(w, http.StatusBadRequest, "federation backends are served over the peer channel, not HTTP")
		return
	}
	var res proxy.ProbeResult
	if _, ok := store.RemoteBackendID(b.BaseURL); ok {
		res = s.probeRemote(r, b)
	} else {
		res = proxy.Probe(r.Context(), b.BaseURL, b.APIKey)
	}
	if !res.OK {
		// The engine did not answer: the stored row stays exactly as it
		// was — a failed re-detect must never degrade a good row.
		writeErr(w, http.StatusBadGateway, "backend probe failed: "+res.Error)
		return
	}
	var found *proxy.DiscoveredModel
	for i := range res.Models {
		if res.Models[i].ID == m.UpstreamModel {
			found = &res.Models[i]
			break
		}
	}
	if found == nil {
		writeErr(w, http.StatusBadRequest, "backend does not offer this model any more - nothing to re-detect")
		return
	}
	upd, err := store.SetModelDetection(s.DB, id, found.InputModalities, found.OutputModalities, found.RawEntry)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, "model not found")
		case errors.Is(err, store.ErrInvalid):
			writeErr(w, http.StatusBadRequest, "invalid model configuration")
		default:
			writeErr(w, http.StatusInternalServerError, "model update failed")
		}
		return
	}
	s.audit(c, "model.redetect", m.Name,
		fmt.Sprintf("input_modalities=%s output_modalities=%s",
			strings.Join(upd.InputModalities, ","), strings.Join(upd.OutputModalities, ",")))
	s.catalogChanged()
	writeJSON(w, http.StatusOK, upd)
}

// AdminModelRawEntry serves GET /api/admin/models/{id}/raw-entry (#132): the
// raw /v1/models entry stored for this row — the exact JSON the #129 detector
// crawled — so the drawer's "Report wrong detection" modal can show what the
// engine actually replied and let the operator paste it into a bug report
// verbatim. Read-only: nothing here changes state, and the answer always
// distinguishes stored from absent. A row created before #132, one never
// probed since, or a federated row (the spoke never sees the origin engine's
// entry) answers stored=false with no body, and the modal sends the operator
// to Re-detect instead of showing an empty box.
func (s *Server) AdminModelRawEntry(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	view, err := store.ModelRawEntry(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "model not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// AdminBenchmarkModel runs two timed streaming calls against the model's
// upstream: a decode pass (natural prose prompt, first→last token → TG
// tok/s) so speculative/MTP decoding is measured at realistic acceptance
// rates, and a prefill pass (~10k-token randomized prompt, max_tokens=1,
// request→first token → PP tok/s). Deliberately serialized: parallel
// benchmarks would skew each other's tokens/s numbers.
var benchMu sync.Mutex

// benchVocab feeds the prefill-pass filler prompt: ordinary prose words,
// because only the token count and a cache-missing order matter.
const benchVocab = `the harbor light folded over water while morning carts carried flour
timber and letters across cobbled streets; children counted gulls, sailors mended nets,
and an old clock keeper wrote weather into a ledger nobody would read. Somewhere beyond
the breakwater a quiet engine turned, and the day began again with bread, salt, rope,
rain and the patient sound of stone under footsteps. Long evenings gathered neighbors
around warm windows, where stories of distant railways crossed the table with tea.`

// benchFillerWords builds ~tokens worth of randomized filler prose
// (≈3 words per 4 tokens). Randomized per run so the engine's prefix cache
// misses: a repeated prompt would measure cache reads, not prefill.
func benchFillerWords(tokens int64) string {
	words := strings.Fields(benchVocab)
	var b strings.Builder
	prev := -1
	for i := int64(0); i < max(tokens*3/4, 16); i++ {
		j := rand.Intn(len(words))
		for j == prev {
			j = rand.Intn(len(words))
		}
		prev = j
		switch {
		case i == 0:
		case i%12 == 0:
			b.WriteString(". ")
		default:
			b.WriteByte(' ')
		}
		b.WriteString(words[j])
	}
	b.WriteByte('.')
	return b.String()
}

// benchRun is one timed streaming exchange with the upstream: start is when
// the request was sent; firstChunk/firstTok/lastTok mark the first chunk
// with choices, and the first and last delta carrying generated text
// (content or reasoning_content); prompt and completion token counts come
// from the trailing usage chunk.
type benchRun struct {
	start                         time.Time
	firstChunk, firstTok, lastTok time.Time
	prompt, completion            int64
}

// benchDeltaHasText reports whether a delta field (content or
// reasoning_content) carried generated text. RawMessage because either
// field may arrive as a plain string or as a content-part array (#54
// shape): a non-empty string or a non-empty array is a streamed token;
// null, "" and [] are not.
func benchDeltaHasText(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s != ""
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err == nil {
		return len(parts) > 0
	}
	return false
}

// errRemoteNotWired is the local wiring state (no remote registry attached),
// distinct from an upstream failure: the handler maps it to 503, matching
// AdminCreateRemoteBackend's answer for the same condition.
var errRemoteNotWired = errors.New("remote backend support not wired")

// refuseRedirect is the shared CheckRedirect policy of the backend-facing
// clients in this package: a 3xx target is attacker- (or misconfiguration-)
// chosen and the request carries the backend's API key, so redirects are
// refused, not followed — the forwarding path's rule (#40), same as the
// probe and health clients in internal/proxy.
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// benchClient is the benchmark's network policy for plain HTTP backends,
// mirroring healthClient/probeTransport (#40, scan2 #48, #135): no Proxy
// field, so HTTP(S)_PROXY can never reroute a benchmark or carry the
// backend's Authorization to a host the operator never configured, and
// redirects are refused, not followed. It also keeps the measurement
// honest: a benchmark routed through an env proxy times the proxy, not the
// engine — and could call a backend benchmarkable while forwarding (which
// sets no Proxy) cannot reach it at all.
var benchClient = &http.Client{
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 2,
	},
	CheckRedirect: refuseRedirect,
}

// benchStreamRun POSTs one streaming chat completion (the caller's body must
// set stream and stream_options.include_usage) and times its token stream.
// A remote:// backend has no dialable address: the run rides its live channel
// through the same RoundTripper the tunneled probe uses, so the timer covers
// the engine's stream exactly as an HTTP upstream's would.
func (s *Server) benchStreamRun(ctx context.Context, b *store.Backend, body map[string]any) (*benchRun, error) {
	buf, _ := json.Marshal(body)
	r := &benchRun{start: time.Now()}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(b.BaseURL, "/")+"/v1/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, errors.New("internal error")
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	client := benchClient
	if _, isRemote := store.RemoteBackendID(b.BaseURL); isRemote {
		if s.Remote == nil {
			return nil, errRemoteNotWired
		}
		client = &http.Client{Transport: s.Remote, CheckRedirect: refuseRedirect}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("upstream request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
			} `json:"usage"`
			Choices []struct {
				Delta struct {
					// RawMessage, not string (the #54 lesson from the
					// forwarding path): content or reasoning_content may
					// arrive as a content-part array — a string field would
					// fail the whole frame unmarshal, and a frame carrying
					// both a delta and the trailing usage would lose the
					// usage with it.
					Content   json.RawMessage `json:"content"`
					Reasoning json.RawMessage `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		if chunk.Usage != nil {
			r.prompt = max(r.prompt, chunk.Usage.PromptTokens)
			r.completion = max(r.completion, chunk.Usage.CompletionTokens)
		}
		if len(chunk.Choices) > 0 {
			now := time.Now()
			if r.firstChunk.IsZero() {
				r.firstChunk = now
			}
			// Reasoning models stream thinking as reasoning_content
			// deltas before any content — and a small max_tokens budget
			// can be spent entirely on thinking, leaving the stream with
			// zero content deltas. Those tokens decode at the same rate
			// as content, so they time exactly like content does.
			if benchDeltaHasText(chunk.Choices[0].Delta.Content) ||
				benchDeltaHasText(chunk.Choices[0].Delta.Reasoning) {
				if r.firstTok.IsZero() {
					r.firstTok = now
				}
				r.lastTok = now
			}
		}
	}
	if sc.Err() != nil {
		return nil, errors.New("upstream stream failed")
	}
	return r, nil
}

// roundBenchTokPerS turns one measured speed into the number that gets stored:
// whole tokens/second, rounded to nearest. A benchmark is a single timed run of
// a live engine — an estimate — and the raw division (75.28718696522287) claims
// fourteen decimal places the measurement does not have. Those digits also
// seeded group member weights the editor could not read or save (#160), and they
// cross the federation wire in the catalog frame, so a spoke published them too.
//
// The floor at 1 is NOT cosmetic: 0 looks like a legitimate "very slow" reading
// and is not. A real measurement is never 0 (both passes refuse a run that
// produced no tokens), and 0 is the value that means "no speed configured" —
// so a 0 here would make a measured-slow model indistinguishable from a never
// measured one, in the speed column, in a group's published speed range, and on
// the wire to spokes. The slowest honest answer is therefore 1.
//
// The ceiling is the other half of the same story (#241): the numerator is
// the upstream's OWN usage JSON, so a buggy or hostile engine can report
// completion/prompt counts that drive the rate past the shared weight ceiling
// — and the typed admin door refuses such values while the federation wire
// path quarantines them, so an unbounded measured door would be the lone
// outlier, seeding blank group member weights that every blank-weight group
// edit then refuses (#166). Rates above store.MaxMemberWeight clamp to it.
// Clamping cannot touch an honest measurement: real engines sit around
// 1e2-1e4 tok/s, many orders of magnitude below the 1e12 ceiling.
//
// Group weights are NOT the reason: the weight-seed path already floors a
// non-positive bench to 1 (see the `weight <= 0` guard in the group PATCH), so
// a 0 bench could never reach the member editor as a 0 weight.
//
// Only the measured path calls this. A bench speed an admin types into the model
// PATCH is their own configured number and is stored exactly as entered —
// including a deliberate 0, which legitimately means "no speed" and renders as
// a dash.
func roundBenchTokPerS(v float64) float64 {
	r := math.Round(v)
	// `!(r >= 1)` rather than `r < 1` so a NaN cannot survive the guard —
	// unreachable today (both passes refuse a non-positive elapsed time, so the
	// division is finite), but the comparison costs nothing and is total.
	if !(r >= 1) {
		return 1
	}
	// The ceiling (#241): clamp to the SHARED constant — the same bound
	// store.MemberWeightInBounds applies at the typed admin door and the
	// federation wire door — never a re-derived 1e12 (one ceiling in the
	// tree, #95/#106). +Inf needs this arm: it passes the floor guard and
	// would otherwise store as a speed no door accepts.
	if r > store.MaxMemberWeight {
		return store.MaxMemberWeight
	}
	return r
}

func (s *Server) AdminBenchmarkModel(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	m, err := store.ModelByID(s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "model not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	b, err := store.BackendByID(s.DB, m.BackendID)
	if errors.Is(err, store.ErrNotFound) {
		// Stale catalog row (the backend was deleted since): same 404 the
		// redetect path gives for this call — a gone backend is not a
		// retryable server error (#135).
		writeErr(w, http.StatusNotFound, "backend not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A synthetic backend is a peer's relay, not an engine (same guard the
	// health probe uses): benchmarking it would time a tunnel, not a
	// model, and burn a peer's upstream for an admin click.
	if _, _, syn := store.SyntheticBaseURL(b.BaseURL); syn {
		writeErr(w, http.StatusBadRequest, "cannot benchmark a federated model")
		return
	}
	if !benchMu.TryLock() {
		writeErr(w, http.StatusConflict, "a benchmark is already running")
		return
	}
	defer benchMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()

	// Decode pass (TG). Natural-prose prompt on purpose: trivially
	// predictable text (counting, repetition) lets speculative/MTP decoding
	// accept nearly every draft token, inflating the measurement well past
	// real-traffic speed. The request streams so the timer covers only
	// first-token → last-token (decode time), not prefill.
	tg, err := s.benchStreamRun(ctx, b, map[string]any{
		"model": m.UpstreamModel,
		"messages": []map[string]string{
			{"role": "user", "content": "Write a detailed, original essay about how harbor cities changed when steam shipping replaced sailing ships. Discuss trade, migration, shipyard work and daily life, with concrete examples. Write in flowing prose without lists."},
		},
		"max_tokens":     700,
		"temperature":    0,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	})
	if err != nil {
		if errors.Is(err, errRemoteNotWired) {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if tg.completion <= 0 || tg.firstTok.IsZero() || !tg.lastTok.After(tg.firstTok) {
		writeErr(w, http.StatusBadGateway, "upstream returned no usage or too few streamed tokens; cannot benchmark")
		return
	}
	// first→last spans completion-1 token intervals.
	n := tg.completion - 1
	if n < 1 {
		n = 1
	}
	tgSecs := tg.lastTok.Sub(tg.firstTok).Seconds()
	tokPerS := roundBenchTokPerS(float64(n) / tgSecs)

	// Prefill pass (PP): ~10k-token filler prompt, one generated token.
	// Prefill completes before the first token is emitted, so request →
	// first token is the prefill time. The prompt shrinks to ¾ of the
	// model's context when that is smaller, so small-context upstreams do
	// not reject it. A failure here never voids the decode result: TG is
	// stored and the old PP value is kept.
	target := int64(10000)
	if m.ContextLength > 0 && m.ContextLength < target*4/3 {
		target = m.ContextLength * 3 / 4
	}
	pp, ppErr := s.benchStreamRun(ctx, b, map[string]any{
		"model":          m.UpstreamModel,
		"messages":       []map[string]string{{"role": "user", "content": benchFillerWords(target)}},
		"max_tokens":     1,
		"temperature":    0,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	})
	var ppTokPerS *float64
	var ppSecs float64
	ppErrMsg := ""
	switch {
	case ppErr != nil:
		ppErrMsg = ppErr.Error()
	case pp.prompt <= 0:
		ppErrMsg = "prefill pass returned no prompt token count"
	default:
		// The first generated-token delta (content or reasoning_content)
		// is the true first token; an engine that streams no text delta
		// at all has still finished prefill once any choices chunk
		// arrived, so fall back to that.
		first := pp.firstTok
		if first.IsZero() {
			first = pp.firstChunk
		}
		if first.IsZero() || !first.After(pp.start) {
			ppErrMsg = "prefill pass streamed no token"
		} else {
			ppSecs = first.Sub(pp.start).Seconds()
			v := roundBenchTokPerS(float64(pp.prompt) / ppSecs)
			ppTokPerS = &v
		}
	}

	at := time.Now().UTC().Format(time.RFC3339)
	if err := store.UpdateModelBench(s.DB, id, tokPerS, ppTokPerS, at); err != nil {
		writeErr(w, http.StatusInternalServerError, "benchmark save failed")
		return
	}
	// Bench numbers ride the federation catalog: peers advertising this
	// model must see the fresh score, not the one from before the run.
	s.catalogChanged()
	s.audit(c, "model.benchmark", m.Name,
		fmt.Sprintf("tg=%.0f tok/s pp=%s", tokPerS, func() string {
			if ppTokPerS != nil {
				return fmt.Sprintf("%.0f tok/s", *ppTokPerS)
			}
			return "failed"
		}()))
	res := map[string]any{
		"bench_tok_per_s":   tokPerS,
		"completion_tokens": tg.completion,
		"seconds":           tgSecs,
		"bench_at":          at,
	}
	if ppTokPerS != nil {
		res["bench_pp_tok_per_s"] = *ppTokPerS
		res["prompt_tokens"] = pp.prompt
		res["pp_seconds"] = ppSecs
	} else {
		res["pp_error"] = ppErrMsg
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) AdminDeleteModel(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	// Federated rows belong to the peer that shares them: deleting one here
	// only removes the local mirror until the next catalog push recreates it
	// (and it drops the row the local usage history points at). Removal is
	// per-peer on the Servers page.
	federated, err := store.ModelIsFederated(s.DB, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if federated {
		writeErr(w, http.StatusBadRequest, "cannot delete a federated model - remove the peer that shares it")
		return
	}
	name := fmt.Sprintf("#%d", id)
	if m, err := store.ModelByID(s.DB, id); err == nil {
		name = m.Name
	}
	if err := store.DeleteModel(s.DB, id); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "model not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "model delete failed")
		return
	}
	s.audit(c, "model.delete", name, "")
	s.catalogChanged()
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- groups

// groupMemberView is one member row for the admin group views: the
// membership fields plus the identity and state the editor shows next to
// them (names are only unique per backend, so the triple goes along).
type groupMemberView struct {
	ModelID        int64   `json:"model_id"`
	Weight         float64 `json:"weight"`
	Position       int     `json:"position"`
	ModelName      string  `json:"model_name"`
	BackendName    string  `json:"backend_name"`
	UpstreamModel  string  `json:"upstream_model"`
	Visibility     string  `json:"visibility"`
	ModelEnabled   bool    `json:"model_enabled"`
	BackendEnabled bool    `json:"backend_enabled"`
	Draining       bool    `json:"backend_draining"`
}

// groupView is a store.Group flattened with its members, the shape every
// group endpoint returns. Ranges carries the pool's per-column price/speed
// min–max over its healthy members (ticket #31) so the client never has to
// fetch each member to render the pool.
type groupView struct {
	store.Group
	Members []groupMemberView `json:"members"`
	Ranges  store.GroupRanges `json:"ranges"`
	// Publish is the group's spoke publish verdict (#145), present only on
	// a spoke where the publish report computed: published, or held with
	// the actionable line — the same string the Federation page shows.
	// Absent on hub/standalone, on groups the report does not cover
	// (disabled, or all members down), and on a failed report: unknown
	// never renders as a verdict — the client shows no badge, not a wrong
	// one (the same unknown-≠-empty discipline as the Federation page).
	Publish *store.GroupPublishState `json:"publish,omitempty"`
}

// groupRangesFor computes a group's price/speed ranges over its HEALTHY
// members — the same exclusions routing applies (member model and backend
// enabled, backend not draining, backend online per the shared health
// cache), so the range shown next to a pool matches what a request can
// actually be billed at right now. ComputeGroupRanges falls back to all
// members when none are healthy (see its doc).
// memberBillable is the shared "this member can serve right now" predicate
// for range folding (ticket #31): member model and backend enabled, backend
// not draining, backend online per the caller-supplied health snapshot.
// The admin view feeds it a live (probing) Status; the public listing a
// cached one (StatusCached) — same rule, different freshness contract.
func memberBillable(mem store.GroupMember, online map[int64]bool) bool {
	return mem.Model != nil && mem.Backend != nil && mem.Model.Enabled &&
		mem.Backend.Enabled && !mem.Backend.Draining && online[mem.Backend.ID]
}

func (s *Server) groupRangesFor(ctx context.Context, members []store.GroupMember) store.GroupRanges {
	var backends []store.Backend
	seen := map[int64]bool{}
	for _, mem := range members {
		if mem.Backend == nil || seen[mem.Backend.ID] {
			continue
		}
		seen[mem.Backend.ID] = true
		backends = append(backends, *mem.Backend)
	}
	online := map[int64]bool{}
	if len(backends) > 0 {
		for id, e := range s.healthStatus().Status(ctx, backends) {
			online[id] = e.Online
		}
	}
	return store.ComputeGroupRanges(members, func(mem store.GroupMember) bool {
		return memberBillable(mem, online)
	})
}

func (s *Server) groupViewOf(ctx context.Context, g *store.Group, members []store.GroupMember,
	publish map[int64]store.GroupPublishState) groupView {
	v := groupView{Group: *g, Members: make([]groupMemberView, 0, len(members)),
		Ranges: s.groupRangesFor(ctx, members)}
	if st, ok := publish[g.ID]; ok {
		v.Publish = &st
	}
	for _, m := range members {
		mv := groupMemberView{ModelID: m.ModelID, Weight: m.Weight, Position: m.Position}
		if m.Model != nil {
			mv.ModelName = m.Model.Name
			mv.UpstreamModel = m.Model.UpstreamModel
			mv.Visibility = m.Model.Visibility
			mv.ModelEnabled = m.Model.Enabled
		}
		if m.Backend != nil {
			mv.BackendName = m.Backend.Name
			mv.BackendEnabled = m.Backend.Enabled
			mv.Draining = m.Backend.Draining
		}
		v.Members = append(v.Members, mv)
	}
	return v
}

// groupPublishStates returns the per-group publish verdicts for the group
// views (#145, decision 6): the SAME report the catalog push and the
// Federation page read, so no two surfaces disagree about a group. nil on
// hub/standalone (groups do not publish there) and on a failed report —
// unknown never renders as a verdict.
func (s *Server) groupPublishStates() map[int64]store.GroupPublishState {
	if s.fedRoleFromSettings() != store.FedRoleSpoke {
		return nil
	}
	rep, err := store.SpokePublishReport(s.DB, s.healthStatus().CachedOnline)
	if err != nil {
		log.Printf("api: spoke publish report read failed: %v (group publish state omitted)", err)
		return nil
	}
	return rep.Groups
}

// writeGroupErr maps store group errors to the uniform taxonomy:
// ErrInvalid→400, ErrExists/ErrConflict→409, ErrNotFound→404, everything
// else 500 with fallback. Client-facing strings are fixed — raw store
// error text is an internal detail and never echoed.
func writeGroupErr(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "invalid group name")
	case errors.Is(err, store.ErrFederatedGroupEdit):
		writeErr(w, http.StatusBadRequest, "cannot edit a federated group - managed by the peer")
	case errors.Is(err, store.ErrExists):
		writeErr(w, http.StatusConflict, "group name taken")
	case errors.Is(err, store.ErrNoEligibleMember):
		writeErr(w, http.StatusConflict, "cannot enable a group with no eligible members")
	case errors.Is(err, store.ErrSpokeFedMember):
		writeErr(w, http.StatusConflict, "federated models cannot be group members on a spoke")
	case errors.Is(err, store.ErrUnsetMemberConcurrency):
		writeErr(w, http.StatusConflict, "group members must declare a concurrency limit")
	case errors.Is(err, store.ErrPriceSourceNotMember):
		writeErr(w, http.StatusConflict, "price source must be a group member")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "model already belongs to a group")
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "group not found")
	default:
		writeErr(w, http.StatusInternalServerError, fallback)
	}
}

func (s *Server) AdminListGroups(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	groups, err := store.ListGroups(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// One report for the whole list (#145): every row carries the verdict
	// the catalog push and the Federation page show.
	publish := s.groupPublishStates()
	out := make([]groupView, 0, len(groups))
	for i := range groups {
		g, members, err := store.GetGroup(s.DB, groups[i].ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// Deleted between ListGroups and this fetch: it simply
				// drops off the list; failing the whole listing over one
				// vanished row would punish unrelated groups.
				continue
			}
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		out = append(out, s.groupViewOf(r.Context(), g, members, publish))
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": out})
}

func (s *Server) AdminCreateGroup(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	g, err := store.CreateGroup(s.DB, in.Name)
	if err != nil {
		writeGroupErr(w, err, "group create failed")
		return
	}
	// CreateGroup already re-reads the row; a born-empty group provably has
	// no members, so no second fetch (GetGroup would add a query + join
	// that can only return empty).
	s.audit(c, "group.create", g.Name, "")
	s.catalogChanged()
	// nil publish states: a born group is disabled and empty — provably
	// outside the publish report (no eligible members), no verdict to carry.
	writeJSON(w, http.StatusCreated, s.groupViewOf(r.Context(), g, nil, nil))
}

func (s *Server) AdminGetGroup(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	g, members, err := store.GetGroup(s.DB, id)
	if err != nil {
		writeGroupErr(w, err, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, s.groupViewOf(r.Context(), g, members, s.groupPublishStates()))
}

// The member-weight ceiling itself is store.MaxMemberWeight, and the
// usability rule is store.MemberWeightInBounds — both live in the store
// package because the federation wire path (the materializer) enforces the
// SAME bound on peer-supplied values (#166). One ceiling, one predicate, so
// the admin doors and the wire path cannot drift apart; the #163 rationale
// (why a ceiling at all, and why 1e12) is documented there.

// memberWeightErr returns the refusal for a SUBMITTED member weight that must
// not be stored, or "" when it is usable. It runs on the SUBMITTED weight and
// again on the SEEDED one (seededMemberWeightErr), so a bench speed that is
// itself absurd (a legacy row, a value typed in before this bound existed)
// cannot smuggle an unspellable weight in through the seed path.
func memberWeightErr(modelID int64, weight float64) string {
	return memberWeightRefusal(modelID, weight, false)
}

// seededMemberWeightErr is memberWeightErr for the SEEDED weight: the request
// sent 0/omitted (or a negative), so the effective weight came from the model's
// bench_tok_per_s. On a MATERIALIZED (borrowed) row that benchmark is
// provider-owned — a local admin cannot fix it — so the "0 or omitted seeds
// from the benchmark" advice is circular there (clearing the field re-fails),
// and the refusal instead names the escape that works on a borrowed row: type
// an explicit weight (#166).
func seededMemberWeightErr(modelID int64, weight float64) string {
	return memberWeightRefusal(modelID, weight, true)
}

// memberWeightRefusal is the shared guard behind both doors. Non-finite is
// refused first and on purpose: encoding/json cannot carry NaN or +Inf, but a
// Go caller can, and NaN fails every comparison — so it would slip past both
// the ≤0 seed branch and the ceiling and land in the row. Zero and negative
// are NOT refusals: they keep their meaning of "seed this member from the
// model's benchmark speed" (the wire path's store normalises ≤0 to 1).
func memberWeightRefusal(modelID int64, weight float64, seeded bool) string {
	if store.MemberWeightInBounds(weight) {
		return ""
	}
	if math.IsNaN(weight) || math.IsInf(weight, 0) {
		return fmt.Sprintf("member weight for model %d must be a finite number", modelID)
	}
	if seeded {
		return fmt.Sprintf("member weight for model %d is out of range (max 1e12); "+
			"a blank weight seeds from the model's benchmark speed — on a federated row "+
			"that speed is provider-owned, so type an explicit weight instead", modelID)
	}
	return fmt.Sprintf("member weight for model %d is out of range (max 1e12); "+
		"0 or omitted seeds from the model's benchmark speed", modelID)
}

// AdminUpdateGroup applies {name?, enabled?, members?, price_model_id?};
// nil fields stay unchanged. members is a full replacement when present — an
// empty array clears the group — so it decodes as a pointer to tell omitted
// from empty; price_model_id (#145) tells absent from null with RawMessage.
// A member weight of 0/omitted seeds from that model's bench_tok_per_s (the
// best available proxy for relative capacity), falling back to 1. Every
// weight — submitted or seeded — stays within the shared store.MaxMemberWeight
// ceiling (#163, shared home #166).
func (s *Server) AdminUpdateGroup(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Name          *string `json:"name"`
		Enabled       *bool   `json:"enabled"`
		ExposeMembers *bool   `json:"expose_members"`
		Members       *[]struct {
			ModelID  int64   `json:"model_id"`
			Weight   float64 `json:"weight"`
			Position int     `json:"position"`
		} `json:"members"`
		// PriceModelID is tri-state (#145): absent = unchanged, null =
		// clear (the uniform-price rule governs the publish again), a
		// model id = that member sets the hub price. RawMessage is the
		// only shape that tells absent from null — *int64 maps both to
		// nil (Members' pointer exists for the same omitted/empty
		// distinction).
		PriceModelID json.RawMessage `json:"price_model_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			writeErr(w, http.StatusBadRequest, "name cannot be empty")
			return
		}
		in.Name = &trimmed
	}
	// The current row is needed for the enable-transition pre-check below
	// (and gives an early 404 for an unknown id).
	cur, err := store.GroupByID(s.DB, id)
	if err != nil {
		writeGroupErr(w, err, "internal error")
		return
	}
	// Ticket #237: a federated (materialized) group is governed by the
	// frames that carry it, and — unlike a federated MODEL (#52 carves
	// the alias out) — a group has NO locally owned field, so the freeze
	// has an empty allow-set and the WHOLE PATCH is refused before a
	// single column is written: empty body included, with nothing writable
	// there is nothing a PATCH could legally say. Refused ahead of the
	// member round-trips and the validation that follows them, so the
	// refusal outranks those (an unknown member id on a frozen row is
	// still the freeze, not a 404); only the decode-time blank-name trim
	// rides ahead, exactly as on the model door (AdminUpdateModel trims
	// before its sweep). No reflection sweep is needed: with zero allowed
	// fields this unconditional refusal already covers every field present
	// AND every field added later. The store carries the same invariant
	// structurally (store.UpdateGroup → ErrFederatedGroupEdit → the same
	// 400 via writeGroupErr); this door answers earlier with the fixed
	// phrase. The durable answer to "I do not want this group" is at the
	// sharing peer/backend, exactly as on a frozen model row.
	if cur.Federated {
		writeErr(w, http.StatusBadRequest, "cannot edit a federated group - managed by the peer")
		return
	}
	var members []store.GroupMemberInput
	if in.Members != nil {
		// Bound the replace-set: the 1 MiB body cap still admits tens of
		// thousands of entries, each costing a ModelByID round-trip here
		// and a placeholder in the store's NOT IN exclusion (SQLite's
		// variable limit is 32766 — an oversized payload would surface as
		// a 500 deep inside a write tx). A group pools the replicas of one
		// model; 256 is generous by orders of magnitude.
		const maxGroupMembers = 256
		if len(*in.Members) > maxGroupMembers {
			writeErr(w, http.StatusBadRequest, "too many members")
			return
		}
		seen := map[int64]bool{}
		members = make([]store.GroupMemberInput, 0, len(*in.Members))
		for _, m := range *in.Members {
			if m.ModelID <= 0 {
				writeErr(w, http.StatusBadRequest, "member model_id required")
				return
			}
			if seen[m.ModelID] {
				writeErr(w, http.StatusConflict, "model listed twice in members")
				return
			}
			seen[m.ModelID] = true
			mm, err := store.ModelByID(s.DB, m.ModelID)
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "model not found")
				return
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "internal error")
				return
			}
			weight := m.Weight
			// Guard the submitted value: NaN/±Inf (which only a Go caller can
			// produce) and an explicit weight past the ceiling never reach the
			// seed branch below (#163).
			if msg := memberWeightErr(m.ModelID, weight); msg != "" {
				writeErr(w, http.StatusBadRequest, msg)
				return
			}
			if weight <= 0 {
				weight = mm.BenchTokPerS
				if weight <= 0 {
					weight = 1
				}
			}
			// And guard the effective one: the seed is a stored column this
			// request did not choose, so an absurd bench speed is refused here
			// rather than written into the membership as a weight no editor
			// can save (#163). The seeded refusal names the escape that works
			// on a borrowed row — its benchmark is provider-owned, so the
			// operator must type an explicit weight (#166).
			if msg := seededMemberWeightErr(m.ModelID, weight); msg != "" {
				writeErr(w, http.StatusBadRequest, msg)
				return
			}
			members = append(members, store.GroupMemberInput{
				ModelID: m.ModelID, Weight: weight, Position: m.Position,
			})
		}
	}
	// Mirror the store's enable rule (writing enabled=1 requires at least
	// one member, regardless of the previous state) so the empty case
	// carries its own fixed string. A group with members that all fail the
	// store's stricter eligibility rule (model and backend enabled) is
	// rejected by the store's ErrNoEligibleMember instead. Checking only
	// the transition would let an already-enabled empty group echo
	// {"enabled":true} through to the store and surface the wrong message.
	if in.Enabled != nil && *in.Enabled {
		n := cur.MemberCount
		if in.Members != nil {
			n = len(members)
		}
		if n == 0 {
			writeErr(w, http.StatusConflict, "cannot enable a group with no members")
			return
		}
	}
	var opts []store.GroupOption
	if in.ExposeMembers != nil {
		opts = append(opts, store.WithExposeMembers(*in.ExposeMembers))
	}
	// Price source (#145): tri-state decode. The store validates the
	// source against the FINAL membership — this call's replacement list
	// when present — so a combined members+source call refuses a source
	// outside the new list (409 via writeGroupErr).
	priceAudit := ""
	if len(in.PriceModelID) > 0 {
		if strings.TrimSpace(string(in.PriceModelID)) == "null" {
			opts = append(opts, store.WithPriceSource(nil))
			priceAudit = "cleared"
		} else {
			var mid int64
			if err := json.Unmarshal(in.PriceModelID, &mid); err != nil || mid <= 0 {
				writeErr(w, http.StatusBadRequest, "price_model_id must be a model id or null")
				return
			}
			opts = append(opts, store.WithPriceSource(&mid))
			priceAudit = fmt.Sprintf("%d", mid)
		}
	}
	if _, err := store.UpdateGroup(s.DB, id, in.Name, in.Enabled, members, opts...); err != nil {
		writeGroupErr(w, err, "group update failed")
		return
	}
	var changed []string
	if in.Name != nil {
		changed = append(changed, "name="+*in.Name)
	}
	if in.Enabled != nil {
		changed = append(changed, fmt.Sprintf("enabled=%v", *in.Enabled))
	}
	if in.ExposeMembers != nil {
		changed = append(changed, fmt.Sprintf("expose_members=%v", *in.ExposeMembers))
	}
	if in.Members != nil {
		changed = append(changed, fmt.Sprintf("members=%d", len(members)))
	}
	if priceAudit != "" {
		changed = append(changed, "price_model_id="+priceAudit)
	}
	s.audit(c, "group.update", fmt.Sprintf("#%d", id), strings.Join(changed, " "))
	// The write is durable from here on: announce it before the read-back,
	// so a read-back failure cannot swallow the catalog change (peers must
	// learn the new group state even when the echo fails).
	s.catalogChanged()
	g, members2, err := store.GetGroup(s.DB, id)
	if err != nil {
		// The mutation already committed: a read-back failure must not be
		// reported as "update failed" (a concurrent DELETE is ErrNotFound →
		// 404, not a 500 the client would retry). The fallback says what
		// actually happened: the write is durable, only the echo failed.
		writeGroupErr(w, err, "group updated; read-back failed")
		return
	}
	writeJSON(w, http.StatusOK, s.groupViewOf(r.Context(), g, members2, s.groupPublishStates()))
}

func (s *Server) AdminDeleteGroup(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if err := store.DeleteGroup(s.DB, id); err != nil {
		writeGroupErr(w, err, "group delete failed")
		return
	}
	s.audit(c, "group.delete", fmt.Sprintf("#%d", id), "")
	s.catalogChanged()
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- settings

var currencyRe = regexp.MustCompile(`^[A-Za-z]{2,5}$`)

// settingsView is the GET/PUT payload of the settings pair.
// RetentionDays is the usage_log retention window in days
// (plan 2026-11-25-usage-retention-v1); 0 keeps rows forever.
// VersionWarn gates the red "update this relay" dashboard banner
// (plan 2026-11-25-version-awareness); default on.
// UserBackends (ticket #35) gates the self-service backend surface
// (/api/backends + the dashboard nav entry); default off — meant for spoke
// / standalone deployments, hubs keep it off (user capacity arrives through
// federation). UserBackendsAllowPrivate relaxes the link-local / cloud-
// metadata block on user-supplied base_urls; default off, see checkUserBackendURL.
type settingsView struct {
	Currency                 string `json:"currency"`
	RetentionDays            int    `json:"retention_days"`
	VersionWarn              bool   `json:"version_warn"`
	UserBackends             bool   `json:"user_backends"`
	UserBackendsAllowPrivate bool   `json:"user_backends_allow_private"`
}

func (s *Server) AdminGetSettings(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	cur, err := store.GetSetting(s.DB, "currency")
	if errors.Is(err, store.ErrNotFound) {
		cur = "EUR" // unset: the documented default
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	days, err := store.RetentionDays(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, settingsView{
		Currency: cur, RetentionDays: days, VersionWarn: versionWarnEnabled(s.DB),
		UserBackends: s.userBackendsEnabled(r), UserBackendsAllowPrivate: s.userBackendsAllowPrivate(r),
	})
}

// settingsPurgeCap bounds the synchronous purge a settings PUT may run
// (batched deletes of 1000 rows each): lowering retention gives immediate
// feedback, but a huge backlog is left to the daily loop instead of
// hanging the request.
const settingsPurgeCap = 20

func (s *Server) AdminPutSettings(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Currency string `json:"currency"`
		// RetentionDays is optional: absent leaves the setting alone.
		RetentionDays *int `json:"retention_days"`
		// VersionWarn is optional: absent leaves the setting alone
		// (plan 2026-11-25-version-awareness).
		VersionWarn *bool `json:"version_warn"`
		// The self-service pair (ticket #35) is optional too: absent leaves
		// each setting alone, same tri-state as version_warn.
		UserBackends             *bool `json:"user_backends"`
		UserBackendsAllowPrivate *bool `json:"user_backends_allow_private"`
	}
	if err := decode(r, &in); err != nil || !currencyRe.MatchString(in.Currency) {
		writeErr(w, http.StatusBadRequest, "currency must be a 2-5 letter code")
		return
	}
	if in.RetentionDays != nil && !store.ValidRetentionDays(*in.RetentionDays) {
		writeErr(w, http.StatusBadRequest, "retention_days must be 0 (forever) or 30..3650")
		return
	}
	cur := strings.ToUpper(in.Currency)
	// The PUT is a sequence of independent writes (each settings key is its
	// own row, the retention purge its own transaction), so a late failure
	// leaves the earlier keys committed. A committed change must never sit
	// unaudited behind a 500 (the AdminUpdateUser rule): track what landed
	// and audit the partial state on every failure path.
	var landed []string
	auditPartial := func() {
		if len(landed) > 0 {
			s.audit(c, "settings.update", "instance", strings.Join(landed, " "))
		}
	}
	if err := store.SetSetting(s.DB, "currency", cur); err != nil {
		auditPartial()
		writeErr(w, http.StatusInternalServerError, "settings update failed")
		return
	}
	landed = append(landed, "currency="+cur)
	days, err := store.RetentionDays(s.DB)
	if err != nil {
		auditPartial()
		writeErr(w, http.StatusInternalServerError, "settings update failed")
		return
	}
	if in.RetentionDays != nil {
		if err := store.SetRetentionDays(s.DB, *in.RetentionDays); err != nil {
			auditPartial()
			writeErr(w, http.StatusInternalServerError, "settings update failed")
			return
		}
		days = *in.RetentionDays
		landed = append(landed, fmt.Sprintf("retention_days=%d", days))
		// Apply immediately (bounded): the operator lowered the window and
		// expects old rows to go now, not at the next daily pass.
		if n, more, perr := store.PurgeByRetention(r.Context(), s.DB, settingsPurgeCap); perr != nil {
			log.Printf("retention: purge after settings change failed: %v", perr)
		} else if n > 0 {
			log.Printf("retention: purged %d usage rows after settings change", n)
			if more {
				log.Printf("retention: backlog remains, the daily pass will continue")
			}
		}
	}
	warn := versionWarnEnabled(s.DB)
	if in.VersionWarn != nil {
		v := "0"
		if *in.VersionWarn {
			v = "1"
		}
		if err := store.SetSetting(s.DB, "version_warn", v); err != nil {
			auditPartial()
			writeErr(w, http.StatusInternalServerError, "settings update failed")
			return
		}
		warn = *in.VersionWarn
		landed = append(landed, fmt.Sprintf("version_warn=%v", warn))
	}
	// The self-service pair (ticket #35): same tri-state, same storage
	// shape ("1"/"0"), audited on the same settings.update line.
	ub := s.userBackendsEnabled(r)
	if in.UserBackends != nil {
		if err := setSettingBool(s.DB, "user_backends", *in.UserBackends); err != nil {
			auditPartial()
			writeErr(w, http.StatusInternalServerError, "settings update failed")
			return
		}
		ub = *in.UserBackends
		landed = append(landed, fmt.Sprintf("user_backends=%v", ub))
	}
	storedPriv := s.userBackendsAllowPrivate(r)
	ubPriv := storedPriv
	if in.UserBackendsAllowPrivate != nil {
		ubPriv = *in.UserBackendsAllowPrivate
	}
	// Server-side pin of the web layer's #58 (review follow-up): the
	// client only rides allow_private on a master-on save, but that pin is
	// best-effort — a stale Settings page can still arm the flag while the
	// EFFECTIVE master is off (turned off in this very PUT, or already off
	// in the store). The server is the authority: the flag can never be
	// true while user_backends is false, whatever the client sent — so
	// coerce silently (a 400 would only punish an honest round-trip the
	// web layer already strips) and clear a stale armed row even when the
	// field is absent from this PUT.
	if !ub {
		ubPriv = false
	}
	if ubPriv != storedPriv {
		if err := setSettingBool(s.DB, "user_backends_allow_private", ubPriv); err != nil {
			auditPartial()
			writeErr(w, http.StatusInternalServerError, "settings update failed")
			return
		}
		landed = append(landed, fmt.Sprintf("user_backends_allow_private=%v", ubPriv))
	}
	s.audit(c, "settings.update", "instance",
		fmt.Sprintf("currency=%s retention_days=%d version_warn=%v user_backends=%v user_backends_allow_private=%v",
			cur, days, warn, ub, ubPriv))
	writeJSON(w, http.StatusOK, settingsView{
		Currency: cur, RetentionDays: days, VersionWarn: warn,
		UserBackends: ub, UserBackendsAllowPrivate: ubPriv,
	})
}

// setSettingBool writes one "0"/"1" settings row (the user_backends pair,
// ticket #35; the read side is settingBool).
func setSettingBool(db *sql.DB, key string, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return store.SetSetting(db, key, v)
}
