// Build-version awareness (plan 2026-11-25-version-awareness): the relay
// publishes its own version, and warns when a connected instance (spoke,
// hub, remote backend) runs a different one. Two surfaces, per the owner:
// THIS server being the older one is a red banner for ALL users (gated by
// the version_warn setting) plus an error line in the log (emitted at
// handshake time in fed/remote); a CONNECTED instance being older is only
// a small note on the admin Federation page.
package api

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
	"llm-relay/internal/updatecheck"
	"llm-relay/internal/version"
)

// versionWarnSetting gates the red dashboard banner. Absent = enabled:
// the warning is on until an admin explicitly mutes it (the log lines and
// the Federation notes are never gated). A transient read error is not an
// explicit mute, so it keeps the warning ON: failing open to "disabled"
// would render the setting OFF in AdminGetSettings, and the next form
// save would persist "0" — a DB hiccup silently becoming a permanent mute.
//
// Night scan: this runs on EVERY /api/version request (the dashboard polls
// it), so a persistent settings-read failure used to log once per request —
// unbounded log spam for a persistent condition. The value semantics stay
// (read failure keeps the warning enabled); the failure is logged once per
// process, which is enough to tell the operator the store is sick.
var versionWarnReadFailureLogged atomic.Bool

func versionWarnEnabled(db *sql.DB) bool {
	v, err := store.GetSetting(db, "version_warn")
	switch {
	case err == nil:
		return v != "0"
	case errors.Is(err, store.ErrNotFound):
		return true
	default:
		if versionWarnReadFailureLogged.CompareAndSwap(false, true) {
			log.Printf("relay: version_warn setting read failed: %v (keeping warning enabled; further failures are not logged)", err)
		}
		return true
	}
}

// versionWarnings aggregates the live-channel version mismatches from
// the federation manager and the remote-backend registry. Either side
// may be unwired (nil controller) — standalone boxes see nothing.
func (s *Server) versionWarnings() []version.Warn {
	out := []version.Warn{}
	if s.Fed != nil {
		out = append(out, s.Fed.VersionWarnings()...)
	}
	if s.Remote != nil {
		out = append(out, s.Remote.VersionWarnings()...)
	}
	return out
}

// UpdateSource reports whether a newer release of this software is known
// (ticket #86). updatecheck.Checker is the production implementation; the
// interface keeps the api layer free of the fetch machinery and lets tests
// inject a fixed verdict. available is true only when a release NEWER than
// this build is known; latest is the newest tag seen ("" until a fetch lands).
// CheckedAt is when the last successful check landed (zero = never) — the
// dashboard/operator use it to tell "checked, no update" from "never
// checked" (night scan: State.CheckedAt was written but never read).
// ReleasesURL is the human releases page of the source being checked —
// served on /api/version so the dashboard links without a second hardcoded
// repo path in the bundle (#97); the checker derives it from the same
// constant it polls.
type UpdateSource interface {
	Verdict() (available bool, latest string)
	CheckedAt() time.Time
	ReleasesURL() string
}

// ServeVersion serves GET /api/version (session auth, ANY user): this
// build's version plus the outdated verdict that drives the red banner.
// outdated is true when a connected instance runs a NEWER version — this
// server is the old one. warn_enabled carries the admin setting so the UI
// can hide the banner without a second round-trip. update_available /
// latest_version carry the GitHub release check (#86): a newer published
// release the dashboard can offer to update to, or null when none is known.
// releases_url carries the human releases page of the checked source (#97)
// so the banner link follows the server's configured repo path — the bundle
// holds no second copy of it. issues_url carries the same repo's issues page
// (#132) for the drawer's "Report wrong detection" link; it is served even
// when the update checker is unwired, because it names the project, not a
// fetch result.
func (s *Server) ServeVersion(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	warns := s.versionWarnings()
	newer := []version.Warn{}
	for _, wn := range warns {
		if wn.State == version.Newer {
			newer = append(newer, wn)
		}
	}
	updateAvailable := false
	var latestVersion any // nil → JSON null until a fetch lands
	var checkedAt any     // nil → JSON null until a check lands
	var releasesURL any   // nil → JSON null when update checking is unwired
	if s.Update != nil {
		avail, latest := s.Update.Verdict()
		updateAvailable = avail
		if latest != "" {
			latestVersion = latest
		}
		if at := s.Update.CheckedAt(); !at.IsZero() {
			checkedAt = at.UTC().Format(time.RFC3339)
		}
		releasesURL = s.Update.ReleasesURL()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.Version,
		"outdated":         len(newer) > 0,
		"newer_than":       newer,
		"warn_enabled":     versionWarnEnabled(s.DB),
		"update_available": updateAvailable,
		"latest_version":   latestVersion,
		"checked_at":       checkedAt,
		"releases_url":     releasesURL,
		// issues_url (#132): the project's issues page, derived from the one
		// repo-path constant internal/updatecheck owns. Served unconditionally
		// — unlike releases_url it is not a fetch result and does not depend on
		// the checker being wired, because the tracker is where a wrong modality
		// detection gets reported whether or not this box checks for updates.
		"issues_url": updatecheck.IssuesPage,
	})
}
