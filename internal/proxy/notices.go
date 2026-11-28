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
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type noticeJSON struct {
		ID        int64   `json:"id"`
		Title     string  `json:"title"`
		Body      string  `json:"body"`
		Severity  string  `json:"severity"`
		CreatedAt string  `json:"created_at"`
		ExpiresAt *string `json:"expires_at"`
		Source    string  `json:"source"`
		Key       string  `json:"key"`
	}
	out := make([]noticeJSON, 0, len(ns))
	for _, n := range ns {
		var exp *string
		if n.ExpiresAt != "" {
			e := n.ExpiresAt
			exp = &e
		}
		out = append(out, noticeJSON{
			ID: n.ID, Title: n.Title, Body: n.Body, Severity: n.Severity,
			CreatedAt: n.CreatedAt, ExpiresAt: exp, Source: n.Source, Key: n.Key,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": out})
}
