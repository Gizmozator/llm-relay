package version

import "testing"

func TestState(t *testing.T) {
	for _, tc := range []struct {
		mine, theirs, want string
	}{
		// Plain tags order by the triple.
		{"v0.2.0", "v0.1.0", Older},
		{"v0.1.0", "v0.2.0", Newer},
		{"v0.1.0", "v0.1.0", Same},
		{"v1.0.0", "v0.99.99", Older},
		{"v0.1.10", "v0.1.9", Older}, // numeric, not lexical
		// Describe suffix: commits past the tag make it newer.
		{"v0.1.0-5-gabc1234", "v0.1.0", Older},
		{"v0.1.0", "v0.1.0-5-gabc1234", Newer},
		{"v0.1.0-5-gabc1234", "v0.1.0-3-gdef5678", Older},
		{"v0.1.0-5-gabc1234-dirty", "v0.1.0-5-gabc1234", Same}, // dirty is noise
		// No leading v is fine (git describe of an un-prefixed tag).
		{"0.2.0", "v0.1.0", Older},
		// Unparseable on either side: never flagged.
		{"dev", "v0.1.0", Unknown},
		{"v0.1.0", "dev", Unknown},
		{"abc1234", "def5678", Unknown}, // bare shas (untagged builds)
		{"", "v0.1.0", Unknown},
		{"v0.1", "v0.1.0", Unknown}, // incomplete triple
		// Digit overflow: the regex admits any digit count, and a
		// peer-reported absurd number must be MALFORMED (Unknown), not
		// silently wrapped into an inverted ordering.
		{"v1.0.0", "v99999999999999999999.0.0", Unknown},
		{"v99999999999999999999.0.0", "v1.0.0", Unknown},
		{"v1.0.99999999999999999999", "v1.0.1", Unknown},
		{"v1.0.0-99999999999999999999-gabc1234", "v1.0.0", Unknown},
	} {
		if got := State(tc.mine, tc.theirs); got != tc.want {
			t.Errorf("State(%q,%q) = %s, want %s", tc.mine, tc.theirs, got, tc.want)
		}
	}
}

func TestIsRelease(t *testing.T) {
	for _, tc := range []struct {
		stamp string
		want  bool
	}{
		// Clean release tags: the only stamps worth checking for updates.
		{"v0.1.0", true},
		{"v0.3.6", true},
		{"0.1.0", true}, // un-prefixed tag still a release
		{"v10.20.30", true},
		// Moving targets: dev, bare shas, past-tag describes, dirty trees.
		{"dev", false},
		{"", false},
		{"abc1234", false},                   // bare sha (untagged build)
		{"v0.1.0-5-gabc1234", false},         // commits past the tag
		{"v0.1.0-5-gabc1234-dirty", false},   // describe + dirty
		{"v0.1.0-dirty", false},              // dirty tree on a tag
		{"v0.1", false},                      // incomplete triple
		{"v1.0.0-rc1", false},                // pre-release suffix
		{"v99999999999999999999.0.0", false}, // overflow: not a real stamp
	} {
		if got := IsRelease(tc.stamp); got != tc.want {
			t.Errorf("IsRelease(%q) = %v, want %v", tc.stamp, got, tc.want)
		}
	}
}

// #123: a Docker short container ID (os.Hostname() inside a container) is a
// meaningless peer name that reads like a version hash, so it falls back to
// the generic "llm-relay". ONLY the exact 12-lowercase-hex shape is replaced —
// real hostnames, compose service names, and near-miss hex strings pass
// through untouched.
func TestDisplayInstance(t *testing.T) {
	for _, tc := range []struct {
		hostname string
		want     string
	}{
		// The Docker short container ID: exactly 12 lowercase hex chars.
		{"74fb91dc6c47", "llm-relay"},
		{"000000000000", "llm-relay"},
		{"abcdef012345", "llm-relay"},
		// Real hostnames and compose service names pass through.
		{"web01", "web01"},
		{"hub.internal", "hub.internal"},
		{"llm-relay-hub", "llm-relay-hub"},
		{"relay", "relay"},
		// Near-misses on the hex shape are NOT container IDs: wrong length,
		// uppercase, or a non-hex char all pass through.
		{"74fb91dc6c4", "74fb91dc6c4"},     // 11 hex
		{"74fb91dc6c470", "74fb91dc6c470"}, // 13 hex
		{"74FB91DC6C47", "74FB91DC6C47"},   // uppercase hex
		{"74fb91dc6c4g", "74fb91dc6c4g"},   // non-hex char
		// Empty stays empty: the caller keeps its own "lookup failed" branch.
		{"", ""},
	} {
		if got := DisplayInstance(tc.hostname); got != tc.want {
			t.Errorf("DisplayInstance(%q) = %q, want %q", tc.hostname, got, tc.want)
		}
	}
}

// Scan-3 (#137): the tag part must be a BARE semver triple. A hyphenated
// tag (v1.0.0-rc1) makes git describe emit v1.0.0-rc1-3-gabc1234, which
// must degrade to unknown everywhere rather than parse wrong.
func TestHyphenatedTagIsUnknown(t *testing.T) {
	stamp := "v1.0.0-rc1-3-gabc1234"
	if IsRelease(stamp) {
		t.Error("hyphenated tag must not count as a release")
	}
	if s := State(stamp, "v1.0.1"); s != Unknown {
		t.Errorf("State(%s, v1.0.1) = %s, want unknown", stamp, s)
	}
}
