// Package version parses and compares build versions. The stamp is
// `git describe --tags --always --dirty` (Makefile GIT_DESC): a semver tag
// (v0.1.0), optionally with the describe suffix for commits past the tag
// (v0.1.0-5-gabc1234) and a -dirty tail for a dirty tree. Untagged builds
// and dev builds are bare shas / "dev" — real strings, but with no
// ordering, so they are never flagged as old or new.
package version

import (
	"regexp"
	"strconv"
)

// describeRe matches the stamp shape above. The offset group (commits
// since the tag) only appears in git-describe form; -dirty may follow
// either form.
var describeRe = regexp.MustCompile(`^[vV]?(\d+)\.(\d+)\.(\d+)(?:-(\d+)-g[0-9a-fA-F]+)?(?:-dirty)?$`)

// States of a remote version relative to this build.
const (
	Older   = "older"
	Newer   = "newer"
	Same    = "same"
	Unknown = "unknown"
)

// State compares theirs against mine and describes THEIRS: Older means
// the other side runs less than this build, Newer that it runs more.
// Unparseable sides (dev builds, bare shas) yield Unknown — an unordered
// string must never raise or silence a warning by accident.
func State(mine, theirs string) string {
	a, okA := parse(mine)
	b, okB := parse(theirs)
	if !okA || !okB {
		return Unknown
	}
	switch {
	case a.before(b):
		return Newer
	case b.before(a):
		return Older
	default:
		return Same
	}
}

// Warn is one connected instance running a different version: Kind is
// spoke|hub|remote, State is older|newer relative to this build.
type Warn struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	State   string `json:"state"`
}

type semver struct {
	major, minor, patch, offset int
}

// before is the describe-aware ordering: the tag triple first, then the
// commit offset (v0.1.0-5-g… is newer than plain v0.1.0).
func (a semver) before(b semver) bool {
	if a.major != b.major {
		return a.major < b.major
	}
	if a.minor != b.minor {
		return a.minor < b.minor
	}
	if a.patch != b.patch {
		return a.patch < b.patch
	}
	return a.offset < b.offset
}

func parse(s string) (semver, bool) {
	m := describeRe.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	v := semver{}
	// strconv (not a hand-rolled digit loop): the regex admits any digit
	// count, and a peer-reported "v99999999999999999999.0.0" would silently
	// wrap int and invert the before() ordering — a hostile peer could flip
	// the outdated banner. An overflowing number is malformed: Unknown,
	// which never raises or silences a warning (package contract).
	atoi := func(g string) (int, bool) {
		n, err := strconv.Atoi(g)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	var ok bool
	if v.major, ok = atoi(m[1]); !ok {
		return semver{}, false
	}
	if v.minor, ok = atoi(m[2]); !ok {
		return semver{}, false
	}
	if v.patch, ok = atoi(m[3]); !ok {
		return semver{}, false
	}
	if m[4] != "" {
		if v.offset, ok = atoi(m[4]); !ok {
			return semver{}, false
		}
	}
	return v, true
}
