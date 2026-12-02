// The FEATURE enum (#122): what THIS relay build serves, derived from the
// mux's own registrations — registered ⇒ advertised, nothing hand-synced.
// The mux wiring is the authority: one table drives BOTH mux.HandleFunc
// registration and Features(), so a route cannot exist without declaring
// its feature and the advertised set cannot drift from the served set (the
// owner's addendum: "nothing to keep in sync by hand").
//
// The feature enum is DISTINCT from the #119 modality enum: modalities say
// what a MODEL does (text/image/video/audio), features say what a RELAY
// serves (chat, images, audio, …). Shared vocabulary where they overlap, no
// shared code (plan Decision, non-goals).
package proxy

import (
	"net/http"
	"sort"
)

// Feature names one generation capability the relay serves on /v1.
type Feature string

const (
	FChat        Feature = "chat"
	FCompletions Feature = "completions"
	FResponses   Feature = "responses"
	FMessages    Feature = "messages"
	FEmbeddings  Feature = "embeddings"
	FImages      Feature = "images"
	FAudio       Feature = "audio"
	FModerations Feature = "moderations"
)

// RouteFeature is one generation route in the mux table: its pattern, its
// handler, and the feature it advertises. The feature field is a required
// struct member — a table entry that forgets it is a compile error, and an
// empty one fails the features pin (TestGenerationRoutesDeclareFeatures).
type RouteFeature struct {
	Pattern string
	Handler http.HandlerFunc
	Feature Feature
}

// GenerationRoutes is THE table: every generation route the mux registers,
// each declaring its feature. Mux() registers exactly these; Features()
// advertises exactly these (deduped — images ×3 and audio ×3 collapse to
// one member each). GET routes (/v1/models, /v1/notices, …) declare
// nothing: the enum enumerates generation capabilities, and they ride
// Mux() as plain registrations.
//
// The table is also the fed invariant's domain: every route here must be
// either named by the transit meter (fed/serve.go fedEndpointFor) or in
// FedRefusedPaths — pinned in the fed package so a new generation route
// cannot silently become an unmetered tunnel hole (the #118 invariant).
func (h *Handler) GenerationRoutes() []RouteFeature {
	return []RouteFeature{
		{"POST /v1/chat/completions", h.Chat, FChat},
		{"POST /v1/completions", h.Completions, FCompletions},
		{"POST /v1/responses", h.Responses, FResponses},
		{"POST /v1/messages/count_tokens", h.CountTokens, FMessages},
		{"POST /v1/messages", h.Messages, FMessages},
		{"POST /v1/embeddings", h.Embeddings, FEmbeddings},
		{"POST /v1/images/generations", h.Images, FImages},
		{"POST /v1/images/edits", h.ImageEdits, FImages},
		{"POST /v1/images/variations", h.ImageVariations, FImages},
		{"POST /v1/audio/speech", h.Speech, FAudio},
		{"POST /v1/audio/transcriptions", h.Transcriptions, FAudio},
		{"POST /v1/audio/translations", h.Translations, FAudio},
		{"POST /v1/moderations", h.Moderations, FModerations},
	}
}

// Features returns the sorted, deduplicated set of features this relay
// serves — the advertisement for /api/info (#122). Derived from the table
// on every call (the table is static, so the result is stable); emitted
// ALWAYS, not ON-only like the /api/info flags: the enum is the relay's
// identity, and clients branch on absence = old relay (plan Decision 2).
func (h *Handler) Features() []string {
	seen := map[Feature]bool{}
	out := []string{}
	for _, rt := range h.GenerationRoutes() {
		if seen[rt.Feature] {
			continue
		}
		seen[rt.Feature] = true
		out = append(out, string(rt.Feature))
	}
	sort.Strings(out)
	return out
}
