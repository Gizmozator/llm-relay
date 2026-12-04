// Dashboard chat dispatch (ticket #87): the admin listener's chat endpoint
// authenticates the dashboard session, resolves the selected API key row,
// and runs the request through THIS pipeline in-process — no token minting,
// no loopback HTTP. The seam is a context-injected identity that replaces
// wire authentication, so selection, admission, fairness, streaming and
// usage recording run exactly as for ordinary relay traffic.
//
// The identity is deliberately NOT a FedServe: a dashboard user is a local
// principal, not a tunneled peer. With fs staying nil the local-traffic
// rules apply unchanged — the fairness red limit runs, the tier-3b bucket
// keys on the real key id (k:<keyID>), and no federation attribution is
// stamped (a hub user chatting with a consumed federated model still earns
// the consumed stamp, because that derives from the resolved backend, not
// from fs — see fedAttribFor).
package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"strconv"

	"llm-relay/internal/store"
)

// ChatIdentity is the pre-resolved (key, user) pair a dashboard chat request
// carries through the pipeline in place of API-key authentication, plus the
// optional backend pin.
type ChatIdentity struct {
	Key  *store.APIKey
	User *store.User
	// BackendPin restricts candidate selection to the backend with this id
	// (0 = no pin). The dashboard handler validates the pin against the
	// catalog before dispatch; the pipeline enforces it as a backstop so a
	// stale pin (backend moved between validation and dispatch) can never
	// silently route to a different machine.
	BackendPin int64
}

type chatIdentityKey struct{}

// withChatIdentity attaches the pre-resolved identity to a request context.
// Unexported on purpose (night scan): ServeDashboardChat is the ONLY
// injection entry — an identity may only enter the pipeline after the api
// layer authenticated a dashboard session and resolved the key row, so
// there is no exported way to inject one onto an arbitrary context.
func withChatIdentity(ctx context.Context, ci *ChatIdentity) context.Context {
	return context.WithValue(ctx, chatIdentityKey{}, ci)
}

// ChatIdentityFrom returns the injected identity, nil for ordinary traffic.
func ChatIdentityFrom(ctx context.Context) *ChatIdentity {
	ci, _ := ctx.Value(chatIdentityKey{}).(*ChatIdentity)
	return ci
}

// ServeDashboardChat runs one dashboard chat request through the full proxy
// pipeline with a pre-resolved identity instead of API-key auth. r supplies
// the context (cancellation = the browser tab) and the client address for
// metering; body carries the OpenAI chat-completions JSON and is dispatched
// as POST /v1/chat/completions. w receives the upstream reply exactly as on
// the relay port, SSE included (the caller's ResponseWriter must be the live
// one — flushing passes through). Usage records on the injected key with
// endpoint=chat.
func (h *Handler) ServeDashboardChat(w http.ResponseWriter, r *http.Request, key *store.APIKey, user *store.User, backendPin int64, body []byte) {
	// Exported API, caller-trusted only so far (night scan): a nil identity
	// half would panic deep inside the pipeline (key.ID / user.ID reads).
	// Answer honestly instead — the api layer always resolves both, so
	// reaching here with a nil means a programming error, not client input.
	if key == nil || user == nil {
		// Loud on purpose: this is a wiring bug, not client input, and a
		// silent 500 would make it invisible in the log.
		log.Printf("relay: chat: ServeDashboardChat called with nil identity half (key==nil: %v, user==nil: %v) — caller must resolve both before dispatch", key == nil, user == nil)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	ctx := withChatIdentity(r.Context(), &ChatIdentity{Key: key, User: user, BackendPin: backendPin})
	inner, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		// Only reachable with a broken context — the body reader never
		// errors here. Still answer honestly rather than half-serving.
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	inner.Header.Set("Content-Type", "application/json")
	// Metering identity carries over: the usage row's client IP is the
	// dashboard user's own address (XFF included when the relay trusts it),
	// exactly as if the same browser called the relay port with the key.
	inner.RemoteAddr = r.RemoteAddr
	for _, xff := range r.Header.Values("X-Forwarded-For") {
		inner.Header.Add("X-Forwarded-For", xff)
	}
	h.handle(w, inner, EpChat, true)
}

// chatSession is the stable session id for dashboard chat traffic: one id
// per (key, model) pair, independent of the conversation content. The chat
// page resends the whole context every turn, so every turn of a (key, model)
// pair must carry the SAME session id or group member affinity flips turn to
// turn and the upstream KV cache never sees a repeated prefix. Hashed (like
// DeriveSession's output) rather than a readable "chat:<keyID>:<model>":
// stable but not guessable, and it leaks nothing beyond what the usage row
// already stores (the row carries the key id and the model id anyway).
// This id is the AFFINITY/metering key only — the drain gate deliberately
// does NOT consult it (#137): a per-(key, model) id marked on every turn
// would make every new conversation look like a running session. See the
// drainID derivation in handle().
func chatSession(keyID int64, model string) string {
	sum := sha256.Sum256([]byte("chat\x00" + strconv.FormatInt(keyID, 10) + "\x00" + model))
	return "chat:" + hex.EncodeToString(sum[:])[:16]
}

// chatBackendPin returns the pinned backend id for this request (0 = none).
func chatBackendPin(ctx context.Context) int64 {
	if ci := ChatIdentityFrom(ctx); ci != nil {
		return ci.BackendPin
	}
	return 0
}

// pinMembersToBackend keeps only the members running on the pinned backend
// that could actually serve: ResolveTarget hands out the FULL membership
// (disabled and price-gated rows included), so the pin filter applies the
// store eligibility predicate (store.MemberEligible — the Go form of
// hasEligibleMember / eligibleMemberSQL) too — a stale pin naming a backend
// whose only member just went disabled fails the honest 400 at the backstop
// instead of surviving to a "no available member" 503. Draining and health
// are the proxy's LATER exclusions (eligibleMembers): this is the store
// predicate alone, so the backstop refuses exactly the rows that can never
// serve, matching what the chat layer's validation offered. pin 0 is the
// documented no-pin sentinel (ChatIdentity.BackendPin): the caller is
// unrestricted, so the helper returns the members unchanged rather than
// filtering everything out — an empty candidate list would silently turn
// "no pin" into "nothing may serve" for any future caller that forgets the
// guard.
func pinMembersToBackend(members []store.GroupMember, pin int64) []store.GroupMember {
	if pin == 0 {
		return members
	}
	keep := make([]store.GroupMember, 0, len(members))
	for _, mem := range members {
		if store.MemberEligible(mem.Model, mem.Backend) && mem.Backend.ID == pin {
			keep = append(keep, mem)
		}
	}
	return keep
}
