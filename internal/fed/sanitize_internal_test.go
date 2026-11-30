// #82: hello/hello_ack version (and the short identity fields that ride the
// same frames) are remote-controlled and reach logs, store rows and admin
// pages — SanitizeVersion is the shared seam helper (fed handshakes and the
// remote registry both apply it) that bounds and single-lines the value.
package fed

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeVersion(t *testing.T) {
	// Ordinary versions pass through untouched, cap included.
	for _, ok := range []string{"", "v1.2.3", "0.0.1", "v1.2.3-beta+build.9",
		strings.Repeat("x", maxVersionRunes)} {
		if got := SanitizeVersion(ok); got != ok {
			t.Errorf("SanitizeVersion(%q) = %q, want unchanged", ok, got)
		}
	}
	// CR/LF and every other control character are stripped (log forging).
	in := "1.0.0\r\nFAKE 2026-12-01 forged line\ttab\x00nul\x1b[31m"
	want := "1.0.0FAKE 2026-12-01 forged linetabnul[31m"
	if got := SanitizeVersion(in); got != want {
		t.Errorf("SanitizeVersion strip = %q, want %q", got, want)
	}
	// Oversized input is cut at maxVersionRunes runes plus a marker.
	long := "v" + strings.Repeat("A", 2048)
	got := SanitizeVersion(long)
	if !strings.HasPrefix(got, "vAAAA") || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncation marker missing or head lost: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != maxVersionRunes+1 {
		t.Errorf("truncated to %d runes, want %d (cap + marker)", n, maxVersionRunes+1)
	}
	// The cut never splits a UTF-8 rune: a 3-byte rune straddling the cap.
	wide := strings.Repeat("x", maxVersionRunes-1) + "日日"
	got = SanitizeVersion(wide)
	if !utf8.ValidString(got) {
		t.Errorf("truncation split a rune: %q", got)
	}
	// Control-strip then truncate: the stripped bytes do NOT buy extra room —
	// the cap counts the surviving runes.
	mixed := "1.0\r\n" + strings.Repeat("B", 200)
	got = SanitizeVersion(mixed)
	if n := utf8.RuneCountInString(got); n != maxVersionRunes+1 {
		t.Errorf("mixed input truncated to %d runes, want %d", n, maxVersionRunes+1)
	}
}
