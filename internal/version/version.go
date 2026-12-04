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
	"strings"
)

// describeRe matches the stamp shape above. The offset group (commits
// since the tag) only appears in git-describe form; -dirty may follow
// either form.
//
// NOTE: the tag part must be a BARE semver triple. A tag containing a
// hyphen (v1.0.0-rc1) makes git describe emit v1.0.0-rc1-3-gabc1234,
// which does not match here: every comparison degrades to unknown and
// IsRelease returns false — release tags must stay bare vX.Y.Z (#137).
var describeRe = regexp.MustCompile(`^[vV]?(\d+)\.(\d+)\.(\d+)(?:-(\d+)-g[0-9a-fA-F]+)?(?:-dirty)?$`)

// DefaultInstanceName is the display name used when no human-readable name
// exists: a Docker container-ID hostname (DisplayInstance) or a failed
// os.Hostname() lookup at the call sites. Display-only like every
// DisplayInstance result — never an identifier (#137: one constant so the
// fed/remote fallbacks cannot drift from this one).
const DefaultInstanceName = "llm-relay"

// containerIDRe matches a Docker short container ID exactly: 12 lowercase
// hex chars. `docker run` assigns this as the container's hostname, so
// os.Hostname() inside a container returns it — a meaningless peer name that
// reads like a version hash in the version banner (#123). Anchored on both
// ends: only this exact shape is a container ID; a real hostname, a compose
// service name, or a longer/uppercase hex string is left alone.
var containerIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// DisplayInstance turns a hostname into a display name for this instance.
// A hostname that is exactly a Docker short container ID is not a name a
// human can read (it looks like a version id), so it falls back to the
// generic "llm-relay". Every other hostname — a real machine name, a compose
// service name — passes through untouched. Pure: it does not read the
// environment; callers pass os.Hostname()'s result and keep their own
// "hostname lookup failed" fallback.
//
// DISPLAY-ONLY by contract: the result feeds hello/hello_ack names, version
// warnings and audit labels — identity is keyed by ids and link rows (peer
// ids, backend ids, connect tokens), never by this name, so two instances
// MAY legitimately share a display name (N containers all "llm-relay", or
// two machines both named "localhost" — true before this helper too). Code
// that starts keying anything on InstanceName is wrong; the collapse to a
// generic name makes that trap explicit rather than hiding it behind
// per-container hex (#123 review: the name is not an identifier).
func DisplayInstance(hostname string) string {
	if containerIDRe.MatchString(hostname) {
		return DefaultInstanceName
	}
	return hostname
}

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

// IsRelease reports whether a stamp is a clean release tag — a plain semver
// triple (v0.1.0) with no git-describe offset and no -dirty tail. Everything
// else (dev, a bare sha, v0.1.0-5-gabc1234 past the tag, a dirty tree) is a
// moving target: the next commit is "newer", so an update check against it
// is meaningless and the caller should skip it. Reuses describeRe rather than
// hand-rolling a second parse.
func IsRelease(s string) bool {
	m := describeRe.FindStringSubmatch(s)
	// m[4] is the describe commit-offset group: empty on a plain tag. The
	// -dirty tail is not captured, so it is checked on the string itself.
	// parse() is the final gate: the regex admits any digit count, and an
	// absurd triple that would overflow int is not a real stamp.
	if m == nil || m[4] != "" || strings.HasSuffix(s, "-dirty") {
		return false
	}
	_, ok := parse(s)
	return ok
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
