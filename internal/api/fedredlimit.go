// Fairness red-limit admin surface (ticket #26): the global limit + unit +
// reset window pair, and the per-user override field on the user PATCH.
// The block is public config (not a secret): GET echoes it, PUT validates
// and audits it, and the proxy consults it (cached) to gate /v1 consumption.
package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// AdminGetFedRedLimit serves GET /api/admin/federation/redlimit →
// {"limit":-1,"unit":"eur","window":"30d"} — the documented defaults when
// nothing was stored yet (off, display currency, rolling 30 days).
func (s *Server) AdminGetFedRedLimit(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	cfg, err := store.GetFedRedLimitConfig(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// AdminPutFedRedLimit serves PUT /api/admin/federation/redlimit — full
// replacement {"limit","unit","window"} (PUT convention, cf. the
// federation settings pair). Validation lives in the store; ErrFedConfig is
// the 400 signal. The response carries the stored block (re-read, so the
// admin sees exactly what a check will consult).
func (s *Server) AdminPutFedRedLimit(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in store.FedRedLimitConfig
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := store.PutFedRedLimitConfig(s.DB, in); err != nil {
		if errors.Is(err, store.ErrFedConfig) {
			// The wrapper text is a fixed validation phrase (no internal
			// detail), safe to surface verbatim (AdminPutFederation's rule).
			writeErr(w, http.StatusBadRequest,
				strings.TrimPrefix(err.Error(), "invalid federation config: "))
			return
		}
		writeErr(w, http.StatusInternalServerError, "red limit update failed")
		return
	}
	// Audit from the validated block BEFORE the re-read: the write has
	// committed, so the trail must carry it even if the echo read then
	// fails (review #9 — a landed change never goes unaudited).
	s.audit(c, "federation.redlimit", "instance",
		fmt.Sprintf("limit=%g unit=%s window=%s", in.Limit, in.Unit, in.Window))
	cfg, err := store.GetFedRedLimitConfig(s.DB)
	if err != nil {
		// Committed-but-unreadable: degraded, not failed. The validated
		// `in` block is exactly what persisted, so it is the honest
		// response; the proxy will re-read the settings itself anyway.
		log.Printf("api: red limit echo read failed: %v", err)
		writeJSON(w, http.StatusOK, in)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}
