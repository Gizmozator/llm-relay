// Dashboard chat page (ticket #87): an ephemeral playground for testing
// backends and chatting with served models from the dashboard, without
// minting or pasting API keys. The user picks one of their own keys purely
// as an ATTRIBUTION tag — keys are the user's usage-tracking labels, not
// access control — and every reply is metered to that key like normal
// traffic (usage rows land with endpoint=chat).
//
// The dispatch is IN-PROCESS: the handler resolves the key row and hands
// (key, user) to the proxy pipeline, which skips wire authentication for
// this request and otherwise runs unchanged — selection, admission,
// fairness, streaming, metering. No token is minted, no loopback HTTP; the
// raw key secret is never needed or exposed anywhere.
//
// Model availability is USER-wide: the model must appear in the public
// catalog every user may call (the same list GET /api/models serves —
// enabled public models and groups, materialized federated rows included).
// Since key access IS user access (api_keys carries no model restrictions),
// any enabled own key works with any visible model.
//
// Conversation state lives in the browser only — the server records meters,
// never content, exactly like the rest of the relay.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// ChatRunner dispatches one dashboard chat request into the proxy pipeline
// with a pre-resolved identity (implemented by *proxy.Handler). Wired by
// main; nil = not wired, and the chat endpoints answer 404 like they do not
// exist (the ChatGate idiom below).
type ChatRunner interface {
	ServeDashboardChat(w http.ResponseWriter, r *http.Request, key *store.APIKey, user *store.User, backendPin int64, body []byte)
}

// maxChatBody bounds the chat request body. The browser resends the whole
// conversation every turn (no server-side state), so the bound is what
// caps a runaway context; 8 MiB of chat text is far past any real session
// and far under the proxy's own 64 MiB request cap.
const maxChatBody = 8 << 20

// errChatModelNotVisible is the single "this user may not chat with that
// model" sentinel: unknown name and non-public (internal) name map to the
// SAME 404 shape, so the endpoint never confirms that an internal model
// exists — what the user-facing catalog does not show, the chat page
// cannot use either.
var errChatModelNotVisible = errors.New("model not visible")

// ChatGate wraps the chat endpoints behind the CHAT_PAGE kill switch. Off
// (or unwired), every route answers exactly like it does not exist — the
// plain 404 the SPA fallback gives — before auth runs, mirroring the
// user_backends gate idiom (ticket #35).
func (s *Server) ChatGate(next func(w http.ResponseWriter, r *http.Request, c *auth.Claims)) http.HandlerFunc {
	authed := s.Auth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.ChatPage || s.Chat == nil {
			http.NotFound(w, r)
			return
		}
		authed(w, r)
	}
}

// chatModelTarget resolves the requested model name under the dashboard
// visibility rule: resolvable AND present in the public catalog (the same
// user-facing list GET /api/models serves). Any other error is a real
// store failure (500), never a disguised "not found".
func (s *Server) chatModelTarget(name string) (*store.Target, error) {
	tgt, err := store.ResolveTarget(s.DB, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errChatModelNotVisible
	}
	if err != nil {
		return nil, err
	}
	// Targeted single-name probe (#135): the old shape materialized the
	// ENTIRE public catalog (groups query + every public model row + sort)
	// twice per user turn just to answer "is this one name in it?" — on a
	// hub carrying many materialized rows the cheapest part of the request
	// was the most expensive query. Same rule, same 404 shape.
	ok, err := store.NameInPublicCatalog(s.DB, name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errChatModelNotVisible
	}
	return tgt, nil
}

// backendServes reports whether backendID is one of the backends the
// resolved target can route to: the model's own backend, or any group
// member's backend. backendServes and ChatBackends run EVERY candidate
// through the store's eligibility rule (store.MemberEligible — the Go form
// of hasEligibleMember / eligibleMemberSQL), so a pin can never name a row
// that passes validation and then dies downstream with a confusing 503.
func backendServes(tgt *store.Target, backendID int64) bool {
	if tgt.Kind == store.TargetGroup {
		for _, mem := range tgt.Members {
			// Same eligibility rule as the pin-list endpoint
			// (store.MemberEligible): a disabled or price-pending member
			// cannot serve, so pinning it must fail validation with the
			// honest "does not serve" instead of a later 503.
			if !store.MemberEligible(mem.Model, mem.Backend) {
				continue
			}
			if mem.Backend.ID == backendID {
				return true
			}
		}
		return false
	}
	// The plain arm runs the SAME predicate as the group arm. It is
	// defence-in-depth — ResolveTarget already refuses disabled or
	// price-gated plain rows (ModelByName) — but the rule lives in
	// store.MemberEligible once and the check does not depend on the caller
	// trusting what the resolver gated.
	return store.MemberEligible(tgt.Model, tgt.Backend) && tgt.Backend.ID == backendID
}

// backendVisibleTo is the pin dropdown's rule, one source for both the
// listing and the POST validation: users see their own backends only
// (server-owned and foreign rows are invisible to them), admins see all.
func backendVisibleTo(b *store.Backend, userID int64, isAdmin bool) bool {
	return isAdmin || (b.OwnerUserID != nil && *b.OwnerUserID == userID)
}

// ChatCompletions serves POST /api/chat/completions (session auth, any
// user). Body: {key_id, model, backend_id?, messages[]}. Validation order
// is load-bearing: cheap request shape first, then the key ownership rule
// (foreign/unknown answers the same 400 as the personal key_id filter,
// #44), then the revoked-key refusal, then model visibility, then the
// optional backend pin. Only after all of it does the pipeline run.
func (s *Server) ChatCompletions(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxChatBody+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "could not read request body")
		return
	}
	if len(body) > maxChatBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "chat request too large")
		return
	}
	var in struct {
		KeyID     int64           `json:"key_id"`
		Model     string          `json:"model"`
		BackendID *int64          `json:"backend_id"`
		Messages  json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	var msgs []json.RawMessage
	if len(in.Messages) == 0 || json.Unmarshal(in.Messages, &msgs) != nil || len(msgs) == 0 {
		writeErr(w, http.StatusBadRequest, "messages must be a non-empty array")
		return
	}
	if in.KeyID <= 0 {
		writeErr(w, http.StatusBadRequest, "key_id required")
		return
	}
	if strings.TrimSpace(in.Model) == "" {
		writeErr(w, http.StatusBadRequest, "model required")
		return
	}

	// The attribution key: owned by the caller (foreign or unknown answers
	// the same 400 as the personal usage key_id filter — never a probe for
	// who holds which key id), and not revoked. Revoked is 403, not 404:
	// the key is the caller's own, the honest news is that it is dead.
	ok, err := store.KeyBelongsToUser(s.DB, in.KeyID, c.UserID)
	if err != nil {
		log.Printf("api: chat key ownership check failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, "unknown or foreign key_id")
		return
	}
	key, err := store.KeyByID(s.DB, in.KeyID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusBadRequest, "unknown or foreign key_id")
		return
	}
	if err != nil {
		log.Printf("api: chat key lookup failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if key.RevokedAt != nil {
		writeErr(w, http.StatusForbidden, "that API key is revoked — pick another key")
		return
	}
	user, err := store.UserByID(s.DB, c.UserID)
	if err != nil {
		// Auth already proved the row; leaving here means it vanished
		// mid-request (or the DB broke) — honest 500, not a fake 401.
		log.Printf("api: chat user lookup failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}

	tgt, err := s.chatModelTarget(in.Model)
	if errors.Is(err, errChatModelNotVisible) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("model %q not found", in.Model))
		return
	}
	if err != nil {
		log.Printf("api: chat model resolve failed (%q): %v", in.Model, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}

	var pin int64
	if in.BackendID != nil && *in.BackendID != 0 {
		pin = *in.BackendID
		b, err := store.BackendByID(s.DB, pin)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !backendVisibleTo(b, c.UserID, c.Role == "admin")) {
			// Unknown and foreign share one shape (anti-oracle, #35
			// discipline): a foreign backend must not answer a different
			// question than a missing one.
			writeErr(w, http.StatusBadRequest, "backend_id does not name one of your backends")
			return
		}
		if err != nil {
			log.Printf("api: chat backend lookup failed (%d): %v", pin, err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !backendServes(tgt, pin) {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("backend %q does not serve model %q", b.Name, in.Model))
			return
		}
	}

	// The OpenAI-shaped body the pipeline forwards. stream is always on:
	// the page renders tokens as they arrive, and the forced
	// stream_options.include_usage (proxy rewrite) is what feeds the
	// footer's token counts from the final chunk.
	fwd, err := json.Marshal(map[string]any{
		"model":    in.Model,
		"messages": in.Messages,
		"stream":   true,
	})
	if err != nil {
		// Sibling parity (#255): every other failure exit of this handler
		// logs before its 500. Unreachable through HTTP today — the guard
		// above already forced in.Messages through the same JSON validation
		// the marshal repeats — but a loosened guard must not cost the
		// operator the trace on exactly the path that needs it.
		log.Printf("api: chat forward marshal failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.Chat.ServeDashboardChat(w, r, key, user, pin, fwd)
}

// ChatBackends serves GET /api/chat/backends?model=X: the backend pin
// options for one model — the backends that actually serve it (a plain
// model's own backend, or a group's member backends), restricted to those
// visible to the caller (own for users, all for admins). The picker renders
// this verbatim; the POST re-validates with the same helpers, so the list
// and the rule cannot drift.
func (s *Server) ChatBackends(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	name := r.URL.Query().Get("model")
	if name == "" {
		writeErr(w, http.StatusBadRequest, "model required")
		return
	}
	tgt, err := s.chatModelTarget(name)
	if errors.Is(err, errChatModelNotVisible) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("model %q not found", name))
		return
	}
	if err != nil {
		log.Printf("api: chat backends resolve failed (%q): %v", name, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	var candidates []*store.Backend
	add := func(b *store.Backend) {
		if b == nil {
			return
		}
		for _, seen := range candidates {
			if seen.ID == b.ID {
				return
			}
		}
		candidates = append(candidates, b)
	}
	if tgt.Kind == store.TargetGroup {
		for _, mem := range tgt.Members {
			// Only members that could actually serve: store.MemberEligible is
			// the store's eligibility rule (hasEligibleMember /
			// eligibleMemberSQL) — member model enabled, backend enabled,
			// not price-gated. Offering a price-pending member as a pin
			// would promise a box that then dies with a confusing "no
			// available member" 503.
			if !store.MemberEligible(mem.Model, mem.Backend) {
				continue
			}
			add(mem.Backend)
		}
	} else if store.MemberEligible(tgt.Model, tgt.Backend) {
		// The plain arm runs the SAME predicate as the group arm: a target
		// whose model or backend cannot serve offers no pin option (and
		// backendServes refuses it just as honestly).
		add(tgt.Backend)
	}
	type backendOption struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	out := []backendOption{}
	for _, b := range candidates {
		if !backendVisibleTo(b, c.UserID, c.Role == "admin") {
			continue
		}
		out = append(out, backendOption{ID: b.ID, Name: b.Name})
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": out})
}
