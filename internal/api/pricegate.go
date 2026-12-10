// Price-acceptance gate HTTP surface (#59, reworked by #124): the admin
// ACCEPT endpoint for materialized rows whose provider price — first
// materialization included — awaits acceptance. The gate itself lives in
// the store (UpsertFedModelGated holds the proposal pending and disables
// serving); the admin's decision set is ACCEPT (apply + enable, with an
// optional #51 notice announcing it) or leave it gated — "leave it gated"
// IS the no (Decision 3: the hub admin does not decide provider costs, so
// the reject door is gone, not hidden). Accept audits what it decided on.
package api

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// clampRunes cuts s to at most n runes (the notice bounds are rune counts,
// matching store.NoticeTitleMaxRunes/NoticeBodyMaxRunes).
func clampRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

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
// announcement. Two arms (#124): a CHANGE accept names every old→new pair
// ("changed its prices"); a BIRTH accept (old == new — the proposal was
// already in the active columns) says the provider now shares the model at
// these prices, with no misleading arrows. The UI prefills these into
// editable fields before saving; scripted callers get them by simply
// sending {"notify": true}.
func priceNoticeDefault(name, currency string, old, nw [4]int64) (string, string) {
	unit := "per 1M tokens"
	if currency != "" {
		unit = currency + " per 1M tokens"
	}
	labels := [4]string{"input", "output", "cache read", "cache write"}
	if old == nw {
		// Birth-gate accept: the row arrives at these prices, nothing changed.
		var b strings.Builder
		fmt.Fprintf(&b, "The provider of %s now shares it on this relay; the accepted prices are now in effect (%s):\n",
			name, unit)
		for i, label := range labels {
			fmt.Fprintf(&b, "  %s: %s\n", label, pricePerM(nw[i]))
		}
		return "Now serving: " + name, strings.TrimRight(b.String(), "\n")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The provider of %s changed its prices and the new prices are now in effect (%s):\n",
		name, unit)
	for i, label := range labels {
		fmt.Fprintf(&b, "  %s: %s -> %s\n", label, pricePerM(old[i]), pricePerM(nw[i]))
	}
	return "Price change: " + name, strings.TrimRight(b.String(), "\n")
}

// priceAuditDetail renders the accepted change for the audit line
// (micro-units, the same shape the machine-side gate audit uses). A BIRTH
// accept (#124: old == new — the proposal was already in the active
// columns) has no old→new to name: rendering "in:100->100" would read as a
// no-op reprice, so it rides the store's PriceSet form instead.
func priceAuditDetail(pc *store.PriceChange) string {
	if pc.Old == pc.New {
		return "first acceptance at " + store.PriceSet(pc.New)
	}
	return fmt.Sprintf("in:%d->%d out:%d->%d cache_read:%d->%d cache_write:%d->%d",
		pc.Old[0], pc.New[0], pc.Old[1], pc.New[1], pc.Old[2], pc.New[2], pc.Old[3], pc.New[3])
}

// writeGateError maps the accept store errors to responses. The default arm
// LOGS before answering (#255): an unmapped failure — a wedged or corrupt
// database — otherwise surfaced as a bare 500 with zero trace, while every
// other failure path of this handler leaves a line an operator can grep. The
// model id rides the line so the trace names the door's subject.
func writeGateError(w http.ResponseWriter, id int64, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "model not found")
	case errors.Is(err, store.ErrInvalid):
		// The 409's fixed text is honest for EVERY ErrInvalid that can reach
		// this door: the accept path's sole ErrInvalid source is the
		// no-proposal arm of AcceptFedModelPrice (readPriceProposal returns
		// only ErrNotFound or raw driver errors), and a half-NULL proposal
		// is documented legacy state = "nothing to apply" (#255 audit — the
		// ticket's "proposal-validation conflation" has no code path).
		writeErr(w, http.StatusConflict, "no pending price change on this model")
	default:
		log.Printf("price-gate accept: model %d accept failed with an unmapped error: %v", id, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// AdminAcceptModelPrice serves POST /api/admin/models/{id}/price/accept
// (#59, #124): applies the gated row's pending prices and restores serving
// — the admin's only decision (leaving the row gated is the other one).
// Body is optional: {"notify":true,"title"?,"body"?} additionally creates a
// #51 notice announcing the acceptance (title/body override the generated
// defaults; the accept UI prefills them editable). A row with no pending
// proposal — never gated, already accepted, or a legacy pre-#124 rejected
// row — answers 409; the row itself answers 404. The response carries the
// updated model; when notify was requested it also carries "notice" (and
// "retired" per the #51 cap rule). A notice that fails to create after the
// accept landed is logged and reported as "notice_error" — the price
// decision itself is already durable and must not be re-sent.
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
		// An explicitly empty (or whitespace) title means "use the
		// generated default", not a refusal: the accept drawer sends the
		// raw input state, so clearing the prefilled field must not 400 the
		// price decision (#135 — validateNoticeText would otherwise answer
		// "title is required" and the accept would never happen).
		if in.Title != nil {
			if t := strings.TrimSpace(*in.Title); t != "" {
				title = &t
			}
		}
		body = in.Body
		if err := validateNoticeText(title, body, nil); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	pc, err := store.AcceptFedModelPrice(s.DB, id)
	if err != nil {
		writeGateError(w, id, err)
		return
	}
	s.audit(c, "model.price_accept", pc.Name, priceAuditDetail(pc))
	// #124: the accept may UN-WITHHOLD the row from every downstream push
	// (a gated row is withheld from all destinations), so the shareable
	// catalog just moved — without this kick the accepted row would sit
	// un-advertised to the spokes until the next unrelated push event.
	s.catalogChanged()
	out := map[string]any{}
	if m, err := store.ModelByID(s.DB, id); err != nil {
		// The accept landed; the contract says the response carries the
		// updated row, so a failed read-back must be loud, not a silently
		// missing "model" key (#135).
		log.Printf("price-gate accept: model %d read-back after accept failed: %v", id, err)
	} else {
		out["model"] = m
	}
	if in.Notify != nil && *in.Notify {
		currency, _ := s.currencySetting(r)
		defTitle, defBody := priceNoticeDefault(pc.Name, currency, pc.Old, pc.New)
		// The generated text interpolates a provider-supplied name with no
		// length bound anywhere in the materialize path — clamp it to the
		// bounds every other notice writer enforces (#135).
		defTitle = clampRunes(defTitle, store.NoticeTitleMaxRunes)
		defBody = clampRunes(defBody, store.NoticeBodyMaxRunes)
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
