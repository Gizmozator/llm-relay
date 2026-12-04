package updatecheck

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// releasesServer serves a fixed GitHub-releases-shaped payload and counts hits,
// recording the last request's User-Agent so the privacy contract (generic UA,
// no instance data) is pinned, not just asserted by inspection.
func releasesServer(t *testing.T, tag string, status int) (*httptest.Server, *atomic.Int64, *atomic.Value) {
	t.Helper()
	var hits atomic.Int64
	var lastUA atomic.Value
	lastUA.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastUA.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprintf(w, `{"tag_name":%q,"name":"release"}`, tag)
		} else {
			fmt.Fprint(w, `{"message":"nope"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &lastUA
}

// newTestChecker builds a checker pointed at a fake endpoint. The stamp is a
// clean release tag unless a test overrides it.
func newTestChecker(stamp, url string) *Checker {
	c := New(stamp, time.Hour)
	c.url = url
	c.client = &http.Client{Timeout: 2 * time.Second}
	return c
}

// #97: both GitHub addresses derive from the one repoPath constant — the
// endpoint the checker polls and the page the dashboard links to can never
// name different repos. The literal value is pinned where it is consumed
// (api version_test, web updatecheck.test.ts); this pin guards the shape.
func TestReleasesURLsShareRepoPath(t *testing.T) {
	if !strings.Contains(releasesURL, repoPath) {
		t.Errorf("releasesURL %q does not carry repoPath %q", releasesURL, repoPath)
	}
	if !strings.Contains(ReleasesPage, repoPath) {
		t.Errorf("ReleasesPage %q does not carry repoPath %q", ReleasesPage, repoPath)
	}
	// #132: the issues page the drawer links to is the same repo — one
	// constant moves when the project location changes.
	if !strings.Contains(IssuesPage, repoPath) {
		t.Errorf("IssuesPage %q does not carry repoPath %q", IssuesPage, repoPath)
	}
	if got, want := IssuesPage, "https://github.com/"+repoPath+"/issues"; got != want {
		t.Errorf("IssuesPage = %q, want %q", got, want)
	}
	if got := New("v0.1.0", time.Hour).ReleasesURL(); got != ReleasesPage {
		t.Errorf("ReleasesURL() = %q, want the package constant %q", got, ReleasesPage)
	}
}

// A newer tag than this build sets update_available; equal and older do not.
func TestVerdictAgainstReleases(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stamp, tag string
		wantAvail  bool
		wantLatest string
	}{
		{"newer tag → available", "v0.3.6", "v0.3.7", true, "v0.3.7"},
		{"much newer", "v0.3.6", "v1.0.0", true, "v1.0.0"},
		{"equal tag → not available", "v0.3.6", "v0.3.6", false, "v0.3.6"},
		{"older tag → not available", "v0.4.0", "v0.3.9", false, "v0.3.9"},
		// An unparseable remote tag (pre-release) is honest about what it saw
		// but never flags an update (State → Unknown).
		{"unparseable tag → not available", "v0.3.6", "v0.4.0-rc1", false, "v0.4.0-rc1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := releasesServer(t, tc.tag, http.StatusOK)
			c := newTestChecker(tc.stamp, srv.URL)
			c.check(context.Background())
			avail, latest := c.Verdict()
			if avail != tc.wantAvail || latest != tc.wantLatest {
				t.Errorf("Verdict() = (%v,%q), want (%v,%q)", avail, latest, tc.wantAvail, tc.wantLatest)
			}
		})
	}
}

// The outbound request carries a generic User-Agent and nothing that
// identifies this instance (no version, no host) — the privacy sentence in the
// docs is only honest if the request really is anonymous.
func TestRequestCarriesNoInstanceData(t *testing.T) {
	srv, _, lastUA := releasesServer(t, "v9.9.9", http.StatusOK)
	c := newTestChecker("v0.3.6", srv.URL)
	c.check(context.Background())
	ua, _ := lastUA.Load().(string)
	if ua != userAgent {
		t.Errorf("User-Agent = %q, want %q", ua, userAgent)
	}
	// The stamp must not leak into the UA (the whole point of a generic UA).
	if ua != "" && (strings.Contains(ua, "0.3.6") || strings.Contains(ua, "v9.9.9")) {
		t.Errorf("User-Agent leaked a version: %q", ua)
	}
}

// A fetch failure (non-200, transport error, bad JSON) keeps the previous good
// answer and logs at debug only — never a user-visible change.
func TestFailureKeepsPreviousState(t *testing.T) {
	good, _, _ := releasesServer(t, "v0.4.0", http.StatusOK)
	c := newTestChecker("v0.3.6", good.URL)
	c.check(context.Background())
	if avail, latest := c.Verdict(); !avail || latest != "v0.4.0" {
		t.Fatalf("setup: Verdict() = (%v,%q), want (true,v0.4.0)", avail, latest)
	}

	// Capture debug lines to prove failures route to debug, not to users.
	var debugLines []string
	origDebug := debugf
	debugf = func(format string, args ...any) {
		debugLines = append(debugLines, fmt.Sprintf(format, args...))
	}
	t.Cleanup(func() { debugf = origDebug })

	// Non-200.
	bad, _, _ := releasesServer(t, "", http.StatusInternalServerError)
	c.url = bad.URL
	c.check(context.Background())
	if _, latest := c.Verdict(); latest != "v0.4.0" {
		t.Errorf("non-200 clobbered state: latest = %q, want v0.4.0", latest)
	}

	// Malformed JSON (200 but not the shape).
	malformed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `not json`)
	}))
	t.Cleanup(malformed.Close)
	c.url = malformed.URL
	c.check(context.Background())
	if _, latest := c.Verdict(); latest != "v0.4.0" {
		t.Errorf("bad JSON clobbered state: latest = %q, want v0.4.0", latest)
	}

	// Transport error (server gone).
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	c.url = deadURL
	c.check(context.Background())
	if _, latest := c.Verdict(); latest != "v0.4.0" {
		t.Errorf("transport error clobbered state: latest = %q, want v0.4.0", latest)
	}

	if len(debugLines) == 0 {
		t.Error("failures produced no debug log lines (should log at debug level)")
	}
}

// A dev / describe / dirty stamp never runs the checker: no goroutine, no
// request, and Verdict stays empty forever.
func TestDevStampSkipsCheck(t *testing.T) {
	for _, stamp := range []string{"dev", "abc1234", "v0.3.6-5-gabc1234", "v0.3.6-dirty", ""} {
		t.Run("stamp="+stamp, func(t *testing.T) {
			srv, hits, _ := releasesServer(t, "v9.9.9", http.StatusOK)
			c := newTestChecker(stamp, srv.URL)
			origDelay := startupDelay
			startupDelay = 5 * time.Millisecond
			t.Cleanup(func() { startupDelay = origDelay })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.Start(ctx)
			time.Sleep(100 * time.Millisecond)
			if n := hits.Load(); n != 0 {
				t.Errorf("checker hit the endpoint %d times for a non-release stamp", n)
			}
			if avail, latest := c.Verdict(); avail || latest != "" {
				t.Errorf("Verdict() = (%v,%q), want (false,\"\")", avail, latest)
			}
		})
	}
}

// A release stamp does run: after the (shrunk) startup delay the checker
// fetches and the verdict flips.
func TestReleaseStampRuns(t *testing.T) {
	srv, hits, _ := releasesServer(t, "v0.4.0", http.StatusOK)
	c := newTestChecker("v0.3.6", srv.URL)
	origDelay := startupDelay
	startupDelay = 5 * time.Millisecond
	t.Cleanup(func() { startupDelay = origDelay })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if avail, latest := c.Verdict(); avail && latest == "v0.4.0" {
			if hits.Load() < 1 {
				t.Fatal("verdict set but endpoint never hit")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("checker never produced a verdict (hits=%d)", hits.Load())
}

// Verdict on a checker that never fetched reports no update and no tag.
func TestVerdictBeforeAnyFetch(t *testing.T) {
	c := newTestChecker("v0.3.6", "http://127.0.0.1:0")
	if avail, latest := c.Verdict(); avail || latest != "" {
		t.Errorf("fresh Verdict() = (%v,%q), want (false,\"\")", avail, latest)
	}
	// A nil checker (UPDATE_CHECK=0 leaves the field nil) is safe.
	var nilC *Checker
	if avail, latest := nilC.Verdict(); avail || latest != "" {
		t.Errorf("nil Verdict() = (%v,%q), want (false,\"\")", avail, latest)
	}
}

// The interval floor (#86 review): a unitless UPDATE_CHECK_INTERVAL typo
// ("12" → 12ns) must fall back to the default instead of turning the slow
// poll into a hot loop against api.github.com. At and above the floor the
// operator's value stands.
func TestIntervalFloor(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"unitless typo (12ns)", 12, DefaultInterval},
		{"just under the floor", time.Second - time.Nanosecond, DefaultInterval},
		{"zero takes the default", 0, DefaultInterval},
		{"negative takes the default", -3 * time.Hour, DefaultInterval},
		{"exactly the floor stands", time.Second, time.Second},
		{"deliberate sub-hour value stands (#137)", 30 * time.Minute, 30 * time.Minute},
		{"sane shorter interval stands", 6 * time.Hour, 6 * time.Hour},
		{"default stands", DefaultInterval, DefaultInterval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := New("v0.3.6", tc.in).interval; got != tc.want {
				t.Errorf("New(stamp, %v).interval = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// Night scan (a): a release JSON over maxBody truncates and fails Decode
// with "unexpected EOF". That failure must reach the OPERATOR log (one line
// per check), not only the no-op debugf — a silently broken checker is
// indistinguishable from a quiet network otherwise. The state still keeps
// the previous good answer.
func TestOversizedPayloadLogsDecodeFailure(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Valid JSON prefix, then padding past the 64 KiB cap: the LimitReader
		// truncates and the decode fails exactly like a huge real release body.
		fmt.Fprintf(w, `{"tag_name":"v9.9.9","body":"%s"`, strings.Repeat("x", maxBody))
	}))
	t.Cleanup(big.Close)
	c := newTestChecker("v0.3.6", big.URL)

	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prev) })

	c.check(context.Background())
	if _, latest := c.Verdict(); latest != "" {
		t.Errorf("oversized payload stored tag %q, want state untouched", latest)
	}
	if !strings.Contains(logBuf.String(), "decode failed") {
		t.Errorf("decode failure reached no operator log line: %q", logBuf.String())
	}
	if !c.CheckedAt().IsZero() {
		t.Error("failed check must not stamp CheckedAt")
	}
}

// Night scan (b): CheckedAt reports when the last SUCCESSFUL fetch landed —
// the field /api/version surfaces as checked_at so "checked, no update" is
// distinguishable from "never checked".
func TestCheckedAtSurfaces(t *testing.T) {
	c := newTestChecker("v0.3.6", "")
	if !c.CheckedAt().IsZero() {
		t.Error("fresh checker reports a CheckedAt")
	}
	wall := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return wall }
	good, _, _ := releasesServer(t, "v0.4.0", http.StatusOK)
	c.url = good.URL
	c.check(context.Background())
	if got := c.CheckedAt(); !got.Equal(wall) {
		t.Errorf("CheckedAt = %v, want %v", got, wall)
	}
	// A later failure leaves the stamp at the last success.
	bad, _, _ := releasesServer(t, "", http.StatusInternalServerError)
	c.url = bad.URL
	c.check(context.Background())
	if got := c.CheckedAt(); !got.Equal(wall) {
		t.Errorf("CheckedAt moved on failure: %v, want %v", got, wall)
	}
	// nil checker is safe (same contract as Verdict).
	var nilC *Checker
	if !nilC.CheckedAt().IsZero() {
		t.Error("nil checker reported a CheckedAt")
	}
}
