// Public agent guide: plain markdown served without auth so an agent can
// be pointed at the URL before it has any token — learning how to get a
// token is the guide's first job (plan decision 2).
package proxy

import (
	_ "embed"
	"io"
	"net/http"
	"strings"
)

//go:embed agent-guide.md
var agentGuideMD string

// AgentGuide serves GET /v1/agent-guide (relay port, no auth).
func (h *Handler) AgentGuide(w http.ResponseWriter, r *http.Request) {
	// RelayURL/DashboardURL are server roots (config convention: no /v1
	// suffix). Unset values degrade visibly instead of silently: an empty
	// relay keeps the {{RELAY_URL}} placeholder (documented contract) and
	// an empty dashboard drops the parenthetical, so the guide never
	// instructs an agent to call a relative or empty URL.
	md := agentGuideMD
	if base := cleanPublicURL(h.RelayURL); base != "" {
		md = strings.ReplaceAll(md, "{{RELAY_URL}}", base)
	}
	dash := ""
	if d := cleanPublicURL(h.DashboardURL); d != "" {
		dash = " (`" + d + "`)"
	}
	md = strings.ReplaceAll(md, "{{DASHBOARD_URL}}", dash)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, md)
}

// cleanPublicURL gates a configured public root before it is interpolated
// into the agent-facing guide (#137). The guide instructs an agent (and the
// human following it) to send a fresh sk- key to this host, so the same
// rule config enforces for headless RELAY_URL applies here: a scheme-less
// typo (relay.example.fi) would render as a curl example that silently
// rides cleartext HTTP, and a padded value yields a broken URL. Both
// degrade to the placeholder path instead. The values land inside markdown
// backticks, so whitespace or a backtick in the value would break the code
// span or the line structure — refused too.
func cleanPublicURL(s string) string {
	s = strings.TrimSpace(strings.TrimRight(s, "/"))
	if s == "" || strings.ContainsAny(s, "` \n\r\t") {
		return ""
	}
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return ""
	}
	return s
}
