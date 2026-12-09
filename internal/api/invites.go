// Invite codes (ticket #25): admin minting/revoking of one-time signup
// codes, and the public invite-gated signup endpoint.
package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// ---------------------------------------------------------------- admin

// inviteTarget names an invite in audit entries: its label when set, else
// the row id. The code itself never enters the audit trail (hash-only
// discipline — a logged code is a spent code in anyone's log file).
func inviteTarget(inv *store.Invite) string {
	if inv.Label != "" {
		return inv.Label
	}
	return "#" + strconv.FormatInt(inv.ID, 10)
}

func (s *Server) AdminListInvites(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	invites, err := store.ListInvites(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": invites})
}

// inviteNow is the guard's clock (#266): the injected InviteNow seam when a
// test set one, the wall clock otherwise. The single reader keeps the seam's
// blast radius at exactly the expiry decision it hardens — no other handler
// consults it.
func (s *Server) inviteNow() time.Time {
	if s.InviteNow != nil {
		return s.InviteNow()
	}
	return time.Now()
}

func (s *Server) AdminCreateInvite(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Label     *string `json:"label"`
		ExpiresAt *string `json:"expires_at"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	label := ""
	if in.Label != nil {
		label = strings.TrimSpace(*in.Label)
	}
	if len(label) > 64 {
		writeErr(w, http.StatusBadRequest, "label too long (max 64)")
		return
	}
	// Optional expiry: RFC3339, normalized to UTC (the store's timestamp
	// shape — the expiry compare is a string compare). A past expiry is
	// refused rather than minting an already-dead code.
	var expires *string
	if in.ExpiresAt != nil && strings.TrimSpace(*in.ExpiresAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*in.ExpiresAt))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "expires_at must be an RFC3339 timestamp")
			return
		}
		// Truncate to the stored precision (RFC3339 seconds) BEFORE the
		// future check: an expiry inside the current wall second passes a
		// full-precision compare, stores as `...:00Z`, and is already
		// InviteExpired on the next read — a 201 minting a dead code,
		// exactly what this check exists to refuse. Require a FULL second
		// of margin measured against the UNtruncated clock (#135): the old
		// compare ran on the truncated now, so t one second ahead of the
		// truncated second passed even when the wall clock was already
		// ~0.99 s into it — and the store stamps its own now() at INSERT,
		// so the code was dead-on-arrival whenever the insert landed after
		// the second rolled over (a busy SQLite needs no malice at all).
		// The clock is read through the InviteNow seam (#266) so the
		// boundary verdict is deterministic under test; nil = wall clock.
		now := s.inviteNow().UTC()
		t = t.UTC().Truncate(time.Second)
		if !t.After(now.Add(time.Second)) {
			writeErr(w, http.StatusBadRequest, "expires_at must be in the future")
			return
		}
		e := t.Format(time.RFC3339)
		expires = &e
	}
	inv, plain, err := store.CreateInvite(s.DB, label, c.UserID, expires)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "invite create failed")
		return
	}
	detail := "no expiry"
	if inv.ExpiresAt != "" {
		detail = "expires=" + inv.ExpiresAt
	}
	s.audit(c, "invite.create", inviteTarget(inv), detail)
	// The plaintext code is returned exactly here; the list only ever
	// carries the derived status (CreatePeer's discipline).
	writeJSON(w, http.StatusCreated, map[string]any{"invite": inv, "code": plain})
}

func (s *Server) AdminRevokeInvite(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	// Read first for the audit target (label); the revoke itself is the
	// atomic gate and re-checks state inside the UPDATE.
	inv, err := store.InviteByID(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "invite not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	changed, err := store.RevokeInvite(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "invite not found")
	case errors.Is(err, store.ErrInviteUsed):
		writeErr(w, http.StatusConflict, "invite already used — the account it created stands")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "invite revoke failed")
	default:
		// Audit only a real transition: the audit trail is the forensic
		// record, so a repeat revoke (idempotent 204) must not forge a
		// second "revoked" entry.
		if changed {
			s.audit(c, "invite.revoke", inviteTarget(inv), "revoked")
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------------------------------------------------------------- signup

// inviteReject maps a store rejection to the signup 403 wording. An
// unknown code and a spent one read as distinct messages here on purpose:
// the holder of a real code is a trusted friend, not a guesser — the
// anti-enumeration rule that matters is that a caller WITHOUT a valid code
// learns nothing (the gate runs before any username handling).
func inviteReject(err error) string {
	switch {
	case errors.Is(err, store.ErrInviteExpired):
		return "invite code has expired"
	case errors.Is(err, store.ErrInviteUsed):
		return "invite code has already been used"
	case errors.Is(err, store.ErrInviteRevoked):
		return "invite code has been revoked"
	default:
		return "invite code is not valid"
	}
}

// inviteSentinel reports whether err is one of the four documented invite
// rejections. Anything else is a storage failure and must surface as a
// logged 500, never as a client-facing "code is not valid".
func inviteSentinel(err error) bool {
	return errors.Is(err, store.ErrInviteInvalid) || errors.Is(err, store.ErrInviteUsed) ||
		errors.Is(err, store.ErrInviteExpired) || errors.Is(err, store.ErrInviteRevoked)
}

// undoSignup removes the account whose post-commit step just failed (the
// only caller left since #40 made create+consume one tx: token signing). If
// the DELETE itself fails (BUSY under write contention), the account must
// still not stand usable — disable it as the fallback so the caller cannot
// log in with a username+password no live invite entitles. The last-admin
// guard cannot fire on a fresh role=user row.
func undoSignup(s *Server, user *store.User) {
	if err := store.DeleteUser(s.DB, user.ID); err != nil {
		log.Printf("api: signup rollback of user %q failed: %v", user.Username, err)
		off := true
		if _, uerr := store.UpdateUser(s.DB, user.ID, nil, &off, nil, nil, nil); uerr != nil {
			log.Printf("api: signup rollback disable of user %q failed too: %v", user.Username, uerr)
		}
	}
}

// Signup serves POST /api/signup — the public, invite-gated registration
// (ticket #25). No auth; the route wraps it in RateLimitLogin, so code
// guessing shares the per-IP login budget (the wrapper refunds on any 2xx,
// so a successful 201 signup restores the full budget — #231).
// Registration is closed without a live code: the invite gate runs before
// the username is even looked at, so a caller without one cannot probe
// usernames or burn bcrypt on the attempt.
func (s *Server) Signup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	in.Code = strings.TrimSpace(in.Code)
	if in.Code == "" {
		writeErr(w, http.StatusForbidden, "invite code required")
		return
	}
	inv, err := store.InviteByCode(s.DB, in.Code)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusForbidden, "invite code is not valid")
		return
	}
	if err != nil {
		log.Printf("api: signup invite lookup failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "signup unavailable")
		return
	}
	switch inv.Status {
	case store.InviteExpired:
		writeErr(w, http.StatusForbidden, "invite code has expired")
		return
	case store.InviteUsed:
		writeErr(w, http.StatusForbidden, "invite code has already been used")
		return
	case store.InviteRevoked:
		writeErr(w, http.StatusForbidden, "invite code has been revoked")
		return
	}
	// Same policy as admin user create (AdminCreateUser): non-empty
	// username of at most maxUsernameBytes, 8..72-byte password. Invitees
	// always land as role=user with the standard DB defaults — there is no
	// role field here.
	if in.Username == "" || len(in.Password) < 8 {
		writeErr(w, http.StatusBadRequest, "username required; password must be at least 8 characters")
		return
	}
	if len(in.Password) > maxPassBytes {
		writeErr(w, http.StatusBadRequest, "password must be at most 72 bytes")
		return
	}
	// The shared username gate (#83 cap, #135 reserved actors): the invite
	// flow's user.create/invite.use pair would land under a reserved actor
	// no human may own, and the trail can never be corrected later.
	if _, bad := validateUsername(in.Username); bad != "" {
		writeErr(w, http.StatusBadRequest, bad)
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The switch above was the friendly check; this is the gate, and it is
	// ATOMIC: the account row and the spent code commit in one tx (ticket
	// #40). Between the pre-check and here another signup (or a revoke) can
	// have spent the code — the UPDATE's RowsAffected still decides, and
	// the loser now leaves no account behind: there is nothing to undo,
	// because the insert rolls back with the failed consume.
	user, err := store.CreateUserWithInvite(s.DB, in.Username, hash, in.Code)
	if errors.Is(err, store.ErrExists) {
		writeErr(w, http.StatusConflict, "username taken")
		return
	}
	if err != nil {
		if !inviteSentinel(err) {
			// A storage failure, not a client error: same taxonomy as
			// the lookup path above — log it and answer 500, never
			// masquerade as "code is not valid". No account stands
			// (the tx rolled back), so nothing to compensate.
			log.Printf("api: signup invite consume failed: %v", err)
			writeErr(w, http.StatusInternalServerError, "signup unavailable")
			return
		}
		writeErr(w, http.StatusForbidden, inviteReject(err))
		return
	}
	// Sign after the commit: signing only needs the fresh user row, and a
	// signing failure is the one case that still needs the undo (local
	// HMAC signing — practically cannot fail; the code is spent and the
	// account is removed best-effort, leaving no usable orphan).
	tok, err := auth.SignToken(s.JWTSecret, user.ID, user.Role, s.JWTTTL)
	if err != nil {
		undoSignup(s, user)
		writeErr(w, http.StatusInternalServerError, "token signing failed")
		return
	}
	// The actor is the new account itself: nobody else did this.
	s.auditAs(user.Username, "user.create", user.Username, "role=user via invite")
	s.auditAs(user.Username, "invite.use", inviteTarget(inv), fmt.Sprintf("code #%d", inv.ID))
	// Signup logs the new user straight in (same response shape as Login):
	// the token was signed above, before the code was spent.
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "user": userView(user)})
}
