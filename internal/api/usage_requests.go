// Per-request history endpoints (ticket #27): a paged JSON feed and a CSV
// export over the same filters. usage_log already stores every column —
// this is a read path only, it does not replace the aggregate Usage pages.
// Scoping follows the usage idiom exactly: the personal routes always show
// the caller their own rows (admins included), the /api/admin/* variants
// are unscoped and accept a user_id filter; a non-admin caller's user_id
// param is ignored, like the summary and detail routes already do.
package api

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// requestsFilter parses the shared usage window/filters (from/to/key_id/
// model/tz_offset) plus the History extras: session (exact match) and, on
// the admin scope only, user_id. scope is returned so callers keep the
// admin-vs-personal distinction (wiring fields are zeroed for users). A
// personal-scope key_id must be the caller's own key (#44) — same rule and
// error shape as the summary and detail routes.
func (s *Server) requestsFilter(r *http.Request, c *auth.Claims) (f *store.UsageFilter, scope int64, err error) {
	scope = usageScope(r, c)
	f, err = usageFilter(r, scope)
	if err != nil {
		return nil, scope, err
	}
	if err := s.validateKeyScope(f, scope); err != nil {
		return nil, scope, err
	}
	if scope == 0 {
		if v := r.URL.Query().Get("user_id"); v != "" {
			id, perr := strconv.ParseInt(v, 10, 64)
			if perr != nil {
				return nil, scope, errors.New("bad user_id")
			}
			if id == 0 {
				// 0 is the store's no-filter sentinel (where() drops the
				// predicate): accepting it would silently widen the export
				// to ALL users while looking filtered — the key_id=0 rule
				// (#44) applied to user_id.
				return nil, scope, errors.New("bad user_id")
			}
			f.UserID = id
		}
	}
	f.Session = r.URL.Query().Get("session")
	return f, scope, nil
}

// UsageRequests serves GET /api/usage/requests and the admin variant:
// one page of per-request rows, newest first, plus the total count.
// page_size defaults to 100 and is clamped to store.RequestsMaxPageSize.
func (s *Server) UsageRequests(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	f, scope, err := s.requestsFilter(r, c)
	if err != nil {
		writeUsageFilterError(w, err)
		return
	}
	q := r.URL.Query()
	page, perr := strconv.Atoi(q.Get("page"))
	if perr != nil && q.Get("page") != "" {
		writeErr(w, http.StatusBadRequest, "bad page")
		return
	}
	if page > maxPage {
		writeErr(w, http.StatusBadRequest, "page out of range")
		return
	}
	size, perr := strconv.Atoi(q.Get("page_size"))
	if perr != nil && q.Get("page_size") != "" {
		writeErr(w, http.StatusBadRequest, "bad page_size")
		return
	}
	total, rows, err := store.UsageRequests(r.Context(), s.DB, f, page, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if scope != 0 {
		// Same rule as the detail route: model_upstream is internal wiring
		// and fed_peer names another user's hosting peer — a personal view
		// must not learn either, so they are zeroed server-side.
		for i := range rows {
			rows[i].ModelUpstream = nil
			rows[i].FedPeer = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
}

// csvHeader lists the export columns; csvRow maps a UsageRow onto exactly
// these fields, in this order. ts stays the raw UTC RFC3339 stamp (machine
// readable; the dashboard renders it local). model_upstream and fed_peer are
// deliberately not columns: they are admin-only wiring on the JSON feed and
// the export has no per-scope column set to keep them honest.
var csvHeader = []string{
	"ts", "username", "key_name", "endpoint", "model_requested", "session_id",
	"client_ip", "prompt_tokens", "completion_tokens", "cached_tokens",
	"cache_write_tokens", "cost_micro", "streamed", "usage_estimated",
	"status_code", "latency_ms", "error",
}

// csvGuard neutralizes spreadsheet formula injection (CWE-1236): a cell
// whose first character is = + - @ tab or CR is executed as a formula by
// Excel/LibreOffice when the export is opened, and session_id (raw client
// X-Session-Id), key names, model names and error text are all
// user-influenced. A leading apostrophe makes such a cell literal text.
// Applied to EVERY column: numeric ones never start with a guard char in
// practice, and running them through the same helper keeps the rule
// one-line and total rather than a hand-picked subset.
func csvGuard(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func csvRow(r *store.UsageRow) []string {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	b := func(v bool) string {
		if v {
			return "true"
		}
		return "false"
	}
	i := func(v int64) string { return strconv.FormatInt(v, 10) }
	row := []string{
		r.TS, r.Username, r.KeyName, r.Endpoint, str(r.ModelRequ), str(r.SessionID),
		str(r.ClientIP), i(r.Prompt), i(r.Completion), i(r.Cached),
		i(r.CacheWrite), i(r.CostMicro), b(r.Streamed), b(r.Estimated),
		strconv.Itoa(r.Status), i(r.LatencyMS), str(r.Error),
	}
	for idx, v := range row {
		row[idx] = csvGuard(v)
	}
	return row
}

// UsageRequestsExport serves the CSV export of the same query: every
// matching row (newest first) as text/csv, capped at store.RequestsExportCap
// rows. When the cap bites, the response carries X-Export-Truncated (plus
// X-Total-Count) and the file itself ends with a "# truncated: ..." note
// line — the honest signal survives a download.
//
// The CSV is built in memory first, then written (ticket #40): the old
// shape ran the CSV callback with the SQLite cursor open, so a slow
// download held one of the four pooled connections for its whole duration
// and a couple of concurrent exports starved every other reader. The
// cursor now lives only for the (fast) row read — bounded by the cap — and
// the network write happens after it closes. A read failure therefore
// surfaces as a clean 500 (nothing was on the wire yet); only a client
// dying during the final write still gets the "# incomplete:" note.
// Worst-case memory is honest: the cap (50k rows) times one formatted
// row — 17 columns, ~200–400 B with model/error text ⇒ ~10–20 MB per
// concurrent export, plus the bytes.Buffer doubling transient (up to ~2×
// headroom while it grows). The cap stays: the export is admin-authenticated
// and the truncation header tells the consumer when it bit; lowering it
// would silently cut honest exports to shrink a bound that is already
// bounded (#40 ocr round).
func (s *Server) UsageRequestsExport(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	f, _, err := s.requestsFilter(r, c)
	if err != nil {
		writeUsageFilterError(w, err)
		return
	}
	total, err := store.CountUsageRequests(r.Context(), s.DB, f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	truncated := total > store.RequestsExportCap

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	if err := cw.Write(csvHeader); err != nil {
		log.Printf("api: usage export header write failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "export failed")
		return
	}
	streamed, err := store.StreamUsageRequests(r.Context(), s.DB, f, store.RequestsExportCap, func(row *store.UsageRow) error {
		return cw.Write(csvRow(row))
	})
	cw.Flush()
	if err == nil {
		err = cw.Error()
	}
	if err != nil {
		// Nothing has reached the client yet: answer honestly with a 500
		// (the old partial-file-plus-note shape existed because rows were
		// already on the wire; that is no longer the case here).
		log.Printf("api: usage export build failed after %d rows: %v", streamed, err)
		writeErr(w, http.StatusInternalServerError, "export failed")
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="usage-requests-%s_%s.csv"`, f.From, f.To))
	w.Header().Set("X-Total-Count", strconv.FormatInt(total, 10))
	w.Header().Set("X-Export-Truncated", strconv.FormatBool(truncated))
	if _, werr := w.Write(buf.Bytes()); werr != nil {
		// Headers (and maybe part of the body) are already on the wire:
		// the status cannot change, so the file itself carries the honest
		// note — same comment-line style as the truncation note — and the
		// log carries the real cause for the operator. (On a client
		// disconnect this write goes nowhere; the log is what remains.)
		log.Printf("api: usage export stream failed after %d rows: %v", streamed, werr)
		fmt.Fprintf(w, "# incomplete: export stopped after %d rows (%v)\n", streamed, werr)
		return
	}
	if truncated {
		// Written raw after the CSV flush: a comment line, not a data row.
		fmt.Fprintf(w, "# truncated: first %d of %d matching rows (newest first); narrow the filters to export the rest\n",
			store.RequestsExportCap, total)
	}
}
