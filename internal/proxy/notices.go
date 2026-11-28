// GET /v1/notices (ticket #51): the active notice set on the relay port,
// authenticated with the caller's own sk- key — the harness-visible twin
// of the dashboard's /api/notices, so agents can check announcements
// (maintenance windows, incidents, model changes) on demand.
//
// Same scoping as the dashboard read: local store + hub cache merged,
// newest first, source-tagged; expired rows never appear. It is a plain
// local read — no upstream work, no metering (there are no tokens; the fed
// transit meter's fedEndpointFor deliberately does not name this path).
// Abuse bounding matches /v1/utilization: the tier-3a per-IP bucket at the
// mux covers the pre-auth cost, and the read itself is one cheap query.
package proxy

import (
	"log"
	"net/http"

	"llm-relay/internal/store"
)

func (h *Handler) Notices(w http.ResponseWriter, r *http.Request) {
	if _, _, err := h.authKey(r); err != nil {
		authError(w, err)
		return
	}
	ns, err := store.ListActiveNotices(h.DB)
	if err != nil {
		// Same convention as /v1/utilization: a failing read must leave a
		// trace, or "notices table unreadable" is indistinguishable from
		// "nothing announced".
		log.Printf("relay: /v1/notices failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// store.NoticesJSON is the single wire shape shared with /api/notices
	// (#51 ocr: one definition, no hand-copied twin).
	writeJSON(w, http.StatusOK, map[string]any{"notices": store.NoticesJSON(ns)})
}
