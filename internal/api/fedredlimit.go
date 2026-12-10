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
	"strconv"
	"strings"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// AdminGetFedRedLimit serves GET /api/admin/federation/redlimit →
// {"limit":-1,"unit":"eur","window":"30d"} — the documented defaults when
// nothing was stored yet (off, display currency, rolling 30 days).
func (s *Server) AdminGetFedRedLimit(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	cfg, err := store.GetFedRedLimitConfig(r.Context(), s.DB)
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
	// limit is a POINTER: a plain float64 decodes an omitted field to 0,
	// and 0 is an ACTIVE (the strictest) limit — a body that forgot the
	// field would silently flip the gate from off to "every user in the
	// red". PUT is a full replacement, so all three fields must be present
	// (unit/window already 400 on absence via the store validator).
	var in struct {
		Limit  *float64 `json:"limit"`
		Unit   string   `json:"unit"`
		Window string   `json:"window"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Limit == nil {
		writeErr(w, http.StatusBadRequest, "limit is required (-1 = off, >= 0 = active cap)")
		return
	}
	block := store.FedRedLimitConfig{Limit: *in.Limit, Unit: in.Unit, Window: in.Window}
	if err := store.PutFedRedLimitConfig(s.DB, block); err != nil {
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
	// fails (review #9 — a landed change never goes unaudited). The limit
	// is formatted explicitly as the store persists it (shortest
	// round-trip): same output Go's %g already gives (unlike C, Go's %g
	// defaults to full precision), but spelled out so the append-only
	// trail is pinned to that representation (#135).
	s.audit(c, "federation.redlimit", "instance",
		fmt.Sprintf("limit=%s unit=%s window=%s",
			strconv.FormatFloat(block.Limit, 'g', -1, 64), block.Unit, block.Window))
	cfg, err := store.GetFedRedLimitConfig(r.Context(), s.DB)
	if err != nil {
		// Committed-but-unreadable: degraded, not failed. The validated
		// block is exactly what persisted, so it is the honest response;
		// the proxy will re-read the settings itself anyway.
		log.Printf("api: red limit echo read failed: %v", err)
		writeJSON(w, http.StatusOK, block)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}
