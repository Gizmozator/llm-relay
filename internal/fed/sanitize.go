// Remote-controlled identity strings (versions, federation names) enter
// through the handshakes on both channels — fed spokes/peers and remote
// connectors — and reach logs, store rows and admin pages. They are
// sanitized at the handshake seam, once, so every downstream consumer sees
// one bounded, single-line value.
package fed

import (
	"strings"
	"unicode"
)

// maxVersionRunes bounds a remote-reported version string (#82): a real
// version is short semver, and the value is interpolated with raw %s into
// connect log lines, audit details and admin pages — uncapped, a hostile
// hello could forge log lines with CR/LF and write megabyte rows.
const maxVersionRunes = 64

// SanitizeVersion cleans a remote-controlled identity string (a hello or
// hello_ack Version, and the short FedName/Name fields that ride the same
// frames) at the handshake seam, so every downstream consumer — store rows,
// the connect log lines, the registry entries the admin pages read, and the
// version.State compare — sees one bounded, single-line value. Control
// characters (CR/LF included) are dropped; the result is cut at
// maxVersionRunes runes without splitting a UTF-8 rune, the same rune-safe
// clip #75 introduced for log values. A string that runs past the cap comes
// back as exactly maxVersionRunes runes PLUS a one-rune "…" marker (so
// maxVersionRunes+1 runes, scan-3 #138): the marker is deliberate — a
// silently clipped value would be indistinguishable from a complete one —
// so a bound-check must allow the extra rune.
func SanitizeVersion(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	n := 0
	for i := range s {
		if n == maxVersionRunes {
			return s[:i] + "…"
		}
		n++
	}
	return s
}
