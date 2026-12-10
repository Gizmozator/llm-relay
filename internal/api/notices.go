// Notices HTTP surface (ticket #51): admin CRUD on any server mode
// (audited like every other admin mutation) and the user-facing merged
// read. The same active set is also served on the relay port at
// /v1/notices (see internal/proxy/notices.go) so harnesses can check
// announcements with their sk- key.
//
// Scoping rule: a spoke's own notices are for its own users only and never
// travel up; the hub's set reaches spoke users through the spoke's local
// hub-cache rows (store source='hub'), so BOTH reads below are plain
// local-store reads — hub offline simply means the cache is what it was,
// which is exactly the intended "works while the hub is offline" behavior.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// noticesChanged tells the federation manager this hub's active set may
// have moved (nil-safe when federation is not wired; a no-op cost on a
// standalone relay and a role-check no-op on a spoke).
func (s *Server) noticesChanged() {
	if s.Fed != nil {
		s.Fed.NoticesChanged()
	}
}

// noticeJSON / noticesJSON are thin aliases over store.NoticeJSON: the wire
// shape is defined ONCE next to the model so the admin API, the user API
// and /v1/notices can never drift apart (#51 ocr). ExpiresAt is null when
// the notice never expires; `source` is "local" or "hub"; `key` is the
// stable dismissal identity ("local:<id>" / "hub:<conn>:<hub id>") —
// dismissal is per-browser localStorage, keyed on this string
// (see web/src/notices.ts).
func noticeJSON(n store.Notice) map[string]any { return store.NoticeJSON(n) }

func noticesJSON(ns []store.Notice) []map[string]any { return store.NoticesJSON(ns) }

// parseNoticeExpiry validates and normalizes an expires_at input: "" (or
// absent, handled by the caller) = never; a parseable RFC3339 is stored as
// UTC RFC3339 (the store's string-compare rule needs the canonical shape);
// a past instant is refused rather than stored as an already-dead row.
func parseNoticeExpiry(v string) (string, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", errors.New("expires_at must be RFC3339 (e.g. 2026-12-01T08:00:00Z)")
	}
	// Second granularity (#135): Format(RFC3339) drops the fractional
	// seconds and the store's activity rule is a string compare against a
	// second-granular now(), so the future check must run on the exact
	// shape that gets persisted — otherwise a sub-second expiry passes a
	// full-precision compare, stores as `...:00Z`, and is born dead: never
	// served by either read, swept by the expiry sweep, and it still
	// occupies a cap slot until then. Require a FULL second of margin
	// against the un-truncated clock (same rule as invite expiry, #135):
	// an expiry exactly at the next second boundary dies if the insert
	// lands after the rollover, and a busy SQLite needs no malice.
	t = t.UTC().Truncate(time.Second)
	if !t.After(time.Now().UTC().Add(time.Second)) {
		return "", errors.New("expires_at must be in the future")
	}
	return t.Format(time.RFC3339), nil
}

// validateNoticeText enforces the shared length bounds (runes) and the
// severity enum. title/body/severity may be nil on PATCH (field not
// mentioned); on create the caller fills defaults before calling.
func validateNoticeText(title, body, severity *string) error {
	if title != nil {
		t := strings.TrimSpace(*title)
		if t == "" {
			return errors.New("title is required")
		}
		if utf8.RuneCountInString(t) > store.NoticeTitleMaxRunes {
			// Derived from the bound it enforces (#255): a bump of the
			// constant must not strand a stale number in the text. The unit
			// is honest — the check counts RUNES, so "characters" it is.
			return fmt.Errorf("title too long (max %d characters)", store.NoticeTitleMaxRunes)
		}
		*title = t
	}
	if body != nil && utf8.RuneCountInString(*body) > store.NoticeBodyMaxRunes {
		return fmt.Errorf("body too long (max %d characters)", store.NoticeBodyMaxRunes)
	}
	if severity != nil && !store.ValidNoticeSeverity(*severity) {
		return errors.New(`severity must be "info", "warn" or "error"`)
	}
	return nil
}

// AdminListNotices serves GET /api/admin/notices: this server's own active
// notices — the set the admin manages here. Hub-cache rows are not listed
// (they are managed at the hub); users see the merged set on /api/notices.
func (s *Server) AdminListNotices(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	ns, err := store.ListLocalActiveNotices(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": noticesJSON(ns)})
}

// AdminCreateNotice serves POST /api/admin/notices. Body:
// {"title","body"?,"severity"?,"expires_at"?}. Creating at the cap
// auto-retires the OLDEST active notice (owner decision on #51): the
// response then carries `retired: {"id","title"}` and the retirement gets
// its own audit line — the newest announcement always lands, and nothing
// disappears silently.
func (s *Server) AdminCreateNotice(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Title     *string `json:"title"`
		Body      *string `json:"body"`
		Severity  *string `json:"severity"`
		ExpiresAt *string `json:"expires_at"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Title == nil {
		writeErr(w, http.StatusBadRequest, "title is required")
		return
	}
	if in.Severity == nil {
		info := store.NoticeInfo
		in.Severity = &info
	}
	if in.Body == nil {
		empty := ""
		in.Body = &empty
	}
	if err := validateNoticeText(in.Title, in.Body, in.Severity); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	expires := ""
	if in.ExpiresAt != nil && *in.ExpiresAt != "" {
		var err error
		if expires, err = parseNoticeExpiry(*in.ExpiresAt); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	n, retired, err := store.CreateNotice(s.DB, *in.Title, *in.Body, *in.Severity, expires)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "notice create failed")
		return
	}
	s.audit(c, "notice.create", n.Title,
		"severity="+n.Severity+" expires="+orNever(n.ExpiresAt))
	if retired != nil {
		// The retirement is a real deletion of someone's announcement:
		// it gets its own audit line naming what made room.
		s.audit(c, "notice.retire", retired.Title,
			"auto-retired at the "+strconv.Itoa(store.NoticeCap)+"-active cap by the create of "+n.Title)
	}
	s.noticesChanged()
	out := map[string]any{"notice": noticeJSON(*n)}
	if retired != nil {
		out["retired"] = map[string]any{"id": retired.ID, "title": retired.Title}
	}
	writeJSON(w, http.StatusCreated, out)
}

// AdminUpdateNotice serves PATCH /api/admin/notices/{id}: any of
// {"title","body","severity","expires_at"}; expires_at null (or "") clears
// the expiry. Hub-cache rows are refused (managed at the hub).
func (s *Server) AdminUpdateNotice(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Title     *string          `json:"title"`
		Body      *string          `json:"body"`
		Severity  *string          `json:"severity"`
		ExpiresAt *json.RawMessage `json:"expires_at"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.Title == nil && in.Body == nil && in.Severity == nil && in.ExpiresAt == nil {
		writeErr(w, http.StatusBadRequest, "no fields to update")
		return
	}
	if err := validateNoticeText(in.Title, in.Body, in.Severity); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	clearExpires := false
	expires := ""
	if in.ExpiresAt != nil {
		raw := strings.Trim(string(*in.ExpiresAt), " \t")
		if raw == "null" || raw == `""` {
			clearExpires = true
		} else {
			var v string
			if err := json.Unmarshal(*in.ExpiresAt, &v); err != nil {
				writeErr(w, http.StatusBadRequest, "expires_at must be an RFC3339 string or null")
				return
			}
			if expires, err = parseNoticeExpiry(v); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
	}
	var expiresPtr *string
	if !clearExpires && expires != "" {
		expiresPtr = &expires
	}
	n, err := store.UpdateNotice(s.DB, id, in.Title, in.Body, in.Severity, expiresPtr, clearExpires)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "notice not found")
		return
	case errors.Is(err, store.ErrNoticeHubRow):
		writeErr(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "notice update failed")
		return
	}
	s.audit(c, "notice.update", n.Title,
		"severity="+n.Severity+" expires="+orNever(n.ExpiresAt))
	s.noticesChanged()
	writeJSON(w, http.StatusOK, map[string]any{"notice": noticeJSON(*n)})
}

// AdminDeleteNotice serves DELETE /api/admin/notices/{id} (local rows
// only — a hub-cache row answers 409).
func (s *Server) AdminDeleteNotice(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	// Pre-read so the audit line can NAME what was removed: 0027 keeps no
	// archive, so after the delete the bare id resolves to nothing (#51
	// ocr). Best-effort — the delete below answers 404/409 for anything
	// this read could not see.
	victim, _ := store.GetNotice(s.DB, id)
	err = store.DeleteNotice(s.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "notice not found")
	case errors.Is(err, store.ErrNoticeHubRow):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "notice delete failed")
	default:
		target := "#" + strconv.FormatInt(id, 10)
		if victim != nil {
			target = victim.Title
		}
		s.audit(c, "notice.delete", target, "")
		s.noticesChanged()
		w.WriteHeader(http.StatusNoContent)
	}
}

// ListNotices serves GET /api/notices (any authenticated user): the merged
// active set — this server's own notices plus the hub-cache rows — newest
// first, source-tagged. This is what the dashboard banner stack reads; it
// works while the hub is offline because the cache is just local rows.
func (s *Server) ListNotices(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	ns, err := store.ListActiveNotices(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": noticesJSON(ns)})
}

func orNever(s string) string {
	if s == "" {
		return "never"
	}
	return s
}
