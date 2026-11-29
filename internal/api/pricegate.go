// Price-change approval gate HTTP surface (ticket #59): the admin accept /
// reject endpoints for materialized rows whose provider re-pushed changed
// prices. The gate itself lives in the store (UpsertFedModelGated holds the
// proposal pending and disables serving); these handlers are the admin's
// two decisions: ACCEPT applies the proposal and restores serving, with an
// optional #51 notice announcing the change; REJECT discards the proposal
// and keeps the row gated (the provider must comply — see the store docs
// for the reject semantics). Both audit the old→new they decided on.
package api

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// pricePerM renders one micro-unit price as a per-1M-tokens string for the
// default notice text (trailing zeros trimmed, same shape the web shows).
func pricePerM(micro int64) string {
	s := strconv.FormatFloat(float64(micro)/1e6, 'f', 6, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

// priceNoticeDefault builds the default title/body for the accept-time
// announcement: names the model and every old→new price pair. The UI
// prefills these into editable fields before saving; scripted callers get
// them by simply sending {"notify": true}.
func priceNoticeDefault(name, currency string, old, nw [4]int64) (string, string) {
	unit := "per 1M tokens"
	if currency != "" {
		unit = currency + " per 1M tokens"
	}
	labels := [4]string{"input", "output", "cache read", "cache write"}
	var b strings.Builder
	fmt.Fprintf(&b, "The provider of %s changed its prices and the new prices are now in effect (%s):\n",
		name, unit)
	for i, label := range labels {
		fmt.Fprintf(&b, "  %s: %s -> %s\n", label, pricePerM(old[i]), pricePerM(nw[i]))
	}
	return "Price change: " + name, strings.TrimRight(b.String(), "\n")
}

// priceAuditDetail renders the accepted/rejected change for the audit line
// (micro-units, the same shape the machine-side gate audit uses).
func priceAuditDetail(pc *store.PriceChange) string {
	return fmt.Sprintf("in:%d->%d out:%d->%d cache_read:%d->%d cache_write:%d->%d",
		pc.Old[0], pc.New[0], pc.Old[1], pc.New[1], pc.Old[2], pc.New[2], pc.Old[3], pc.New[3])
}

// writeGateError maps the accept/reject store errors to responses.
func writeGateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "model not found")
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusConflict, "no pending price change on this model")
	default:
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// AdminAcceptModelPrice serves POST /api/admin/models/{id}/price/accept
// (#59): applies the gated row's pending prices and restores serving.
// Body is optional: {"notify":true,"title"?,"body"?} additionally creates a
// #51 notice announcing the change (title/body override the generated
// defaults; the accept UI prefills them editable). A row with no pending
// proposal — never gated, already decided, or rejected — answers 409; the
// row itself answers 404. The response carries the updated model; when
// notify was requested it also carries "notice" (and "retired" per the #51
// cap rule). A notice that fails to create after the accept landed is
// logged and reported as "notice_error" — the price decision itself is
// already durable and must not be re-sent.
func (s *Server) AdminAcceptModelPrice(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Notify *bool   `json:"notify"`
		Title  *string `json:"title"`
		Body   *string `json:"body"`
	}
	// The body is optional (see the contract): a bodyless POST decodes to
	// io.EOF, which means "no fields" — a plain accept — not "bad JSON".
	if err := decode(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Validate the announcement text BEFORE applying anything: a title that
	// is too long must not cost the admin their accept. Only when a notice
	// is actually being created — a stray over-long title beside a silent
	// accept must not 400 a decision that posts nothing.
	var title, body *string
	if in.Notify != nil && *in.Notify {
		if in.Title != nil {
			t := strings.TrimSpace(*in.Title)
			title = &t
		}
		body = in.Body
		if err := validateNoticeText(title, body, nil); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	pc, err := store.AcceptFedModelPrice(s.DB, id)
	if err != nil {
		writeGateError(w, err)
		return
	}
	s.audit(c, "model.price_accept", pc.Name, priceAuditDetail(pc))
	out := map[string]any{}
	if m, err := store.ModelByID(s.DB, id); err == nil {
		out["model"] = m
	}
	if in.Notify != nil && *in.Notify {
		currency, _ := s.currencySetting()
		defTitle, defBody := priceNoticeDefault(pc.Name, currency, pc.Old, pc.New)
		nTitle, nBody := defTitle, defBody
		if title != nil && *title != "" {
			nTitle = *title
		}
		if body != nil {
			nBody = *body
		}
		n, retired, cerr := store.CreateNotice(s.DB, nTitle, nBody, store.NoticeInfo, "")
		if cerr != nil {
			// The accept is already durable; losing the announcement is
			// loud, not silent, and the admin can post it by hand.
			log.Printf("price-gate accept: notice create for model %q failed: %v", pc.Name, cerr)
			out["notice_error"] = "price change applied, but the notice could not be created"
		} else {
			s.audit(c, "notice.create", n.Title, "auto-created on price accept for "+pc.Name)
			if retired != nil {
				s.audit(c, "notice.retire", retired.Title,
					"auto-retired at the notice cap by the price-change notice for "+pc.Name)
			}
			s.noticesChanged()
			out["notice"] = noticeJSON(*n)
			if retired != nil {
				out["retired"] = map[string]any{"id": retired.ID, "title": retired.Title}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// AdminRejectModelPrice serves POST /api/admin/models/{id}/price/reject
// (#59): discards the pending proposal and KEEPS the row gated — the lean
// reject means "keep the old price", and serving stays off while the
// mismatch persists (the provider must re-push the stored prices to resume
// serving; the admin can remove the row via the normal peer teardown).
// Same error contract as accept; the response carries the updated model.
func (s *Server) AdminRejectModelPrice(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	pc, err := store.RejectFedModelPrice(s.DB, id)
	if err != nil {
		writeGateError(w, err)
		return
	}
	s.audit(c, "model.price_reject", pc.Name,
		priceAuditDetail(pc)+" (proposal discarded; row stays disabled until the provider restores the stored prices)")
	out := map[string]any{}
	if m, err := store.ModelByID(s.DB, id); err == nil {
		out["model"] = m
	}
	writeJSON(w, http.StatusOK, out)
}
