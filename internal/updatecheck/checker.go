// Package updatecheck asks GitHub, on a slow timer, whether a newer release
// of llm-relay exists (ticket #86). It is deliberately tiny and side-effect
// free: one anonymous GET to the public releases API, the answer kept in
// memory, and a verdict the dashboard reads through /api/version. Nothing is
// persisted, nothing is sent about this instance — the request carries a
// generic User-Agent and no version, so the check cannot fingerprint a hub.
//
// Failure is invisible by design: a fetch error keeps the previous answer and
// logs only at debug level (debugf, off unless a developer enables it), so a
// firewalled box never nags its operator or surfaces an error to users. The
// checker also never runs for a dev/describe/dirty build stamp — those are
// moving targets, so "newer" would be meaningless (version.IsRelease).
package updatecheck

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"llm-relay/internal/version"
)

// Defaults the config envDefault strings are paired against (a config test
// guards the pairing, same idiom as the rate-limit tiers): the package owns
// the sizing, the env block owns the plumbing.
const (
	// DefaultEnabled is the shipped UPDATE_CHECK value.
	DefaultEnabled = true
	// DefaultInterval is how often the check re-runs (UPDATE_CHECK_INTERVAL).
	DefaultInterval = 12 * time.Hour
)

// Fixed shape of the check — not env-tunable, this is protocol, not sizing.
const (
	// repoPath is the GitHub owner/repo this software is published to, and
	// the ONE place the path is written (#97). Every GitHub address the
	// software knows derives from it: the checker's API endpoint below and
	// the human ReleasesPage that /api/version hands to the dashboard. A repo
	// move or fork is a one-line change here; the Go pin (api version_test)
	// and the web source pin (updatecheck.test.ts) turn red together so the
	// two surfaces cannot drift apart silently.
	repoPath = "Gizmozator/llm-relay"
	// releasesURL is the public, unauthenticated "latest release" endpoint
	// for the public mirror. The check needs a GitHub Release object to
	// exist; the release workflow creates one per tag.
	releasesURL = "https://api.github.com/repos/" + repoPath + "/releases/latest"
	// ReleasesPage is the human releases page for repoPath — served on
	// /api/version as releases_url so the dashboard's "new version" link
	// follows this build's configured source instead of a second hardcoded
	// copy of the path in the bundle (#97).
	ReleasesPage = "https://github.com/" + repoPath + "/releases"
	// IssuesPage is the human issues page for repoPath — served on
	// /api/version as issues_url (#132) so the drawer's "Report wrong
	// detection" link points at THIS build's tracker. Same rule as
	// ReleasesPage: it derives from repoPath, so a repo move or fork is
	// still exactly one line, and the bundle carries no copy of the path.
	// Unlike releases_url it is served even when update checking is off —
	// the tracker exists whether or not this box polls GitHub.
	IssuesPage = "https://github.com/" + repoPath + "/issues"
	// userAgent is generic on purpose: no version, no instance data. The
	// endpoint requires a UA header; anything honest and non-identifying
	// works, and this one says only which software is asking.
	userAgent = "llm-relay-update-check"
	// fetchTimeout bounds one GET so a black-holed endpoint never parks the
	// goroutine (the client also carries the same Timeout as a belt).
	fetchTimeout = 10 * time.Second
	// maxBody caps the decoded payload: a release JSON is a few KB, and a
	// hostile or confused endpoint must not be able to balloon our memory.
	maxBody = 64 << 10
	// minInterval floors UPDATE_CHECK_INTERVAL at the typo boundary: a
	// unitless value (the plausible typo "12" where 12h was meant) parses
	// as 12 NANOSECONDS, and an unfloored loop would hammer api.github.com
	// into a rate-limit ban with only debug-level evidence. Anything below
	// a second is unambiguously that typo — the default stands and the
	// operator gets one log line. The floor must not swallow deliberate
	// sub-hour values (30m on a test box, 15m while validating the banner):
	// the docs advertise "any positive Go duration", and an hour floor
	// silently turned those into 12h (#137).
	minInterval = time.Second
)

// startupDelay spaces the first check away from boot so it never competes with
// startup work. A var (not a const) so tests can shrink it and exercise the
// loop without waiting half a minute.
var startupDelay = 30 * time.Second

// debugf is the debug-level sink for check outcomes. It is a no-op by default
// (the ticket: failures log at debug only, never to users); a developer
// debugging a silent check assigns a real logger here. Kept as a var rather
// than a build tag so the seam is testable.
var debugf func(format string, args ...any) = func(string, ...any) {}

// State is the last good answer, kept in memory behind the Checker mutex.
type State struct {
	Latest    string    // tag_name of the newest release seen ("" = none yet)
	CheckedAt time.Time // when the last successful fetch landed
}

// Checker owns the periodic fetch and the in-memory answer. The zero value is
// not usable; construct with New. It implements the api.UpdateSource contract
// via Verdict.
type Checker struct {
	stamp    string        // this build's version stamp
	url      string        // releases endpoint (test seam)
	client   *http.Client  // http client (test seam)
	interval time.Duration // re-check cadence
	now      func() time.Time

	mu    sync.Mutex
	state State
}

// New builds a checker for this build's stamp. A non-positive interval, or
// one below minInterval (a unitless env typo parses as nanoseconds), takes
// DefaultInterval — with a log line for the typo, since the silent default
// would otherwise be a hot loop against the releases endpoint. The returned
// checker is inert until Start, and Start is a no-op for a non-release stamp.
func New(stamp string, interval time.Duration) *Checker {
	if interval <= 0 {
		interval = DefaultInterval
	} else if interval < minInterval {
		log.Printf("updatecheck: UPDATE_CHECK_INTERVAL %s is below the %s floor (a unitless value parses as nanoseconds) — using the %s default",
			interval, minInterval, DefaultInterval)
		interval = DefaultInterval
	}
	return &Checker{
		stamp:    stamp,
		url:      releasesURL,
		client:   &http.Client{Timeout: fetchTimeout},
		interval: interval,
		now:      time.Now,
	}
}

// Start launches the periodic check: one fetch after a short startup delay,
// then one per interval until ctx ends. It returns immediately. A non-release
// stamp (dev, bare sha, past-tag describe, dirty) never starts a goroutine —
// the checker simply stays empty and Verdict reports no update forever.
func (c *Checker) Start(ctx context.Context) {
	if c == nil || !version.IsRelease(c.stamp) {
		return
	}
	go func() {
		timer := time.NewTimer(startupDelay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				c.check(ctx)
				timer.Reset(c.interval)
			}
		}
	}()
}

// check performs one fetch and, on success, replaces the stored answer. Any
// failure (transport, non-200, bad JSON, empty tag) leaves the previous state
// untouched and logs at debug only — the last good answer keeps standing until
// a newer one arrives. Exported behaviour is exercised through Start; tests
// call check directly against a fake server.
func (c *Checker) check(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		debugf("updatecheck: build request failed: %v", err)
		return
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.client.Do(req)
	if err != nil {
		debugf("updatecheck: fetch failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		debugf("updatecheck: endpoint returned %d", resp.StatusCode)
		return
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	// Read then decode (night scan): with a streaming decoder over the
	// LimitReader, a payload over maxBody truncates SILENTLY and Decode
	// fails with a bare "unexpected EOF" that used to land only in the
	// no-op debugf — an operator would never learn the check is broken.
	// A decode failure after a 200 answer is not the firewalled-box case
	// the silent-by-design rule covers (that is transport/status): the
	// endpoint answered, and its answer is unusable. One line per check
	// — the check runs once per interval, so this is inherently deduped.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		debugf("updatecheck: read failed: %v", err)
		return
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		log.Printf("updatecheck: release JSON decode failed (%d bytes read, cap %d): %v",
			len(data), maxBody, err)
		return
	}
	tag := strings.TrimSpace(payload.TagName)
	if tag == "" {
		debugf("updatecheck: payload carried no tag_name")
		return
	}
	c.mu.Lock()
	c.state = State{Latest: tag, CheckedAt: c.now()}
	c.mu.Unlock()
	debugf("updatecheck: latest release is %s", tag)
}

// Verdict reports whether a newer release is known than this build, plus the
// newest tag seen ("" until the first successful fetch). This is the whole
// contract the api layer reads (api.UpdateSource): update_available is true
// only when the stored tag parses strictly newer than this stamp; an equal,
// older, or unparseable tag reports false while still surfacing the tag so the
// UI can be honest about what it saw.
func (c *Checker) Verdict() (available bool, latest string) {
	if c == nil {
		return false, ""
	}
	c.mu.Lock()
	latest = c.state.Latest
	c.mu.Unlock()
	if latest == "" {
		return false, ""
	}
	return version.State(c.stamp, latest) == version.Newer, latest
}

// CheckedAt is when the last successful fetch landed (zero time = never).
// Surfaced on GET /api/version as checked_at (night scan: the field was
// written but never read, so "checked, no update" was indistinguishable
// from "never checked" — a silently broken checker looked identical to a
// quiet network).
func (c *Checker) CheckedAt() time.Time {
	if c == nil {
		return time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.CheckedAt
}

// ReleasesURL is the human releases page for the repo this checker polls
// (ReleasesPage — derived from the same repoPath as the API endpoint, so the
// polled source and the linked page can never name different repos). Static:
// no fetch needed, no state read, safe on a nil checker. Served on
// /api/version as releases_url so the web bundle carries no second copy of
// the repo path (#97).
func (c *Checker) ReleasesURL() string { return ReleasesPage }
