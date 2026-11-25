// Internal test (package api): csvGuard's full prefix set (ticket #27,
// reviewer round-2 finding). The export-level test plants =, + and - via
// user data; this pins ALL six guard prefixes directly so deleting any
// one from the switch — e.g. '@', a canonical formula trigger per OWASP
// CWE-1236 — kills a test instead of silently reopening the hole.
package api

import "testing"

func TestCsvGuardFullPrefixSet(t *testing.T) {
	cases := []struct{ in, want string }{
		{"=SUM(1,1)", "'=SUM(1,1)"},
		{"+1", "'+1"},
		{"-2", "'-2"},
		{"@SUM(1)", "'@SUM(1)"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
		// controls: ordinary values must pass through untouched —
		// "x=1" leads with a letter, "" is empty, digits/ISO ts are clean.
		{"x=1", "x=1"},
		{"", ""},
		{"2026-11-26T00:00:00Z", "2026-11-26T00:00:00Z"},
		{"plain text", "plain text"},
	}
	for _, c := range cases {
		if got := csvGuard(c.in); got != c.want {
			t.Errorf("csvGuard(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
