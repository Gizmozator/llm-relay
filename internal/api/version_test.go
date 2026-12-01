// Build-version awareness endpoints (plan 2026-11-25-version-awareness):
// the /api/version chip payload, the version_warn setting round-trip, and
// the version_state stamp on peer lists.
package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/store"
	"llm-relay/internal/updatecheck"
)

// fakeUpdate is a fixed UpdateSource for the /api/version update fields.
type fakeUpdate struct {
	avail     bool
	latest    string
	checkedAt time.Time
	releases  string
}

func (f fakeUpdate) Verdict() (bool, string) { return f.avail, f.latest }
func (f fakeUpdate) CheckedAt() time.Time    { return f.checkedAt }
func (f fakeUpdate) ReleasesURL() string     { return f.releases }

// The /api/version update fields (#86): absent checker → false + null; a
// newer release → true + the tag; an equal/older known tag → false but the
// tag is still reported (honest about what it saw, no false alarm).
// checked_at (night scan) carries the last successful check so "checked,
// no update" is distinguishable from "never checked": null until one lands.
// releases_url (#97) is static once a checker is wired — it names the source,
// not a fetch result — and null only when checking is unwired.
func TestVersionUpdateFields(t *testing.T) {
	checked := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		update         *fakeUpdate // nil = leave Server.Update unwired
		wantAvail      bool
		wantLatest     any // string, or nil for JSON null
		wantCheckedAt  any // string, or nil for JSON null
		wantReleasesAt any // string, or nil for JSON null
	}{
		{"unwired", nil, false, nil, nil, nil},
		{"newer release", &fakeUpdate{true, "v9.9.10", checked, "https://example.invalid/releases"}, true, "v9.9.10", "2026-12-01T10:30:00Z", "https://example.invalid/releases"},
		{"known but not newer", &fakeUpdate{false, "v9.9.9", checked, "https://example.invalid/releases"}, false, "v9.9.9", "2026-12-01T10:30:00Z", "https://example.invalid/releases"},
		{"wired, nothing fetched", &fakeUpdate{false, "", time.Time{}, "https://example.invalid/releases"}, false, nil, nil, "https://example.invalid/releases"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, nil)
			if tc.update != nil {
				e.api.Update = *tc.update
			}
			tok := loginAs(t, e, "admin", "adminpass1")
			resp := e.do(t, "GET", "/api/version", "", tok)
			defer resp.Body.Close()
			// Decode into a generic map so a JSON null is distinguishable from
			// an absent key (a typed *string cannot tell them apart).
			var raw map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
				t.Fatal(err)
			}
			if got := raw["update_available"]; got != tc.wantAvail {
				t.Errorf("update_available = %v, want %v", got, tc.wantAvail)
			}
			switch want := tc.wantLatest.(type) {
			case nil:
				if v, ok := raw["latest_version"]; !ok || v != nil {
					t.Errorf("latest_version = %v, want JSON null", raw["latest_version"])
				}
			case string:
				if raw["latest_version"] != want {
					t.Errorf("latest_version = %v, want %q", raw["latest_version"], want)
				}
			}
			switch want := tc.wantCheckedAt.(type) {
			case nil:
				if v, ok := raw["checked_at"]; !ok || v != nil {
					t.Errorf("checked_at = %v, want JSON null (never checked)", raw["checked_at"])
				}
			case string:
				if raw["checked_at"] != want {
					t.Errorf("checked_at = %v, want %q", raw["checked_at"], want)
				}
			}
			switch want := tc.wantReleasesAt.(type) {
			case nil:
				if v, ok := raw["releases_url"]; !ok || v != nil {
					t.Errorf("releases_url = %v, want JSON null (checker unwired)", raw["releases_url"])
				}
			case string:
				if raw["releases_url"] != want {
					t.Errorf("releases_url = %v, want %q", raw["releases_url"], want)
				}
			}
		})
	}
}

// #97 drift guard: the releases link the dashboard follows is the checker's
// own source constant, not a second copy. The REAL checker is wired here (not
// the fake) so the pin binds the response field to the constant the update
// machinery itself polls. Literal-pinned on purpose, same spirit as the web
// source pin in updatecheck.test.ts: moving the repo means changing
// updatecheck.repoPath and turning both pins red in the same change — they
// cannot drift apart silently.
func TestVersionReleasesURLSingleSource(t *testing.T) {
	e := newTestEnv(t, nil)
	e.api.Update = updatecheck.New("v9.9.9", time.Hour)
	tok := loginAs(t, e, "admin", "adminpass1")
	resp := e.do(t, "GET", "/api/version", "", tok)
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	const want = "https://github.com/Gizmozator/llm-relay/releases"
	if raw["releases_url"] != want {
		t.Errorf("releases_url = %v, want %q — updatecheck.repoPath moved; update this pin and the web pin in the same change", raw["releases_url"], want)
	}
}

func TestVersionEndpoint(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := loginAs(t, e, "admin", "adminpass1")
	resp := e.do(t, "GET", "/api/version", "", tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		Version     string `json:"version"`
		Outdated    bool   `json:"outdated"`
		WarnEnabled bool   `json:"warn_enabled"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// The test env stamps v9.9.9; nothing is connected, so not outdated;
	// the warning defaults to on.
	if out.Version != "v9.9.9" || out.Outdated || !out.WarnEnabled {
		t.Errorf("got %+v, want v9.9.9 / not outdated / warn on", out)
	}
}

func TestVersionWarnSettingRoundTrip(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := loginAs(t, e, "admin", "adminpass1")

	// Default on; PUT it off and both the settings pair and /api/version
	// (which drives the banner) must agree.
	resp := e.do(t, "PUT", "/api/admin/settings", `{"currency":"eur","version_warn":false}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status = %d, want 200", resp.StatusCode)
	}
	resp = e.do(t, "GET", "/api/admin/settings", "", tok)
	var s struct {
		VersionWarn bool `json:"version_warn"`
	}
	json.NewDecoder(resp.Body).Decode(&s)
	resp.Body.Close()
	if s.VersionWarn {
		t.Error("settings still report version_warn on after muting")
	}
	resp = e.do(t, "GET", "/api/version", "", tok)
	var v struct {
		WarnEnabled bool `json:"warn_enabled"`
	}
	json.NewDecoder(resp.Body).Decode(&v)
	resp.Body.Close()
	if v.WarnEnabled {
		t.Error("/api/version still reports warn_enabled after muting")
	}
	// Absent in the payload: leaves the muted value alone.
	resp = e.do(t, "PUT", "/api/admin/settings", `{"currency":"usd"}`, tok)
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/settings", "", tok)
	json.NewDecoder(resp.Body).Decode(&s)
	resp.Body.Close()
	if s.VersionWarn {
		t.Error("version_warn reset to default by a PUT that omitted it")
	}
}

// The peer list stamps version_state against this build (v9.9.9 in the
// test env): an older reported version reads "older" — the Federation
// page's small note; an unreported one reads "unknown".
func TestPeerListVersionState(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := loginAs(t, e, "admin", "adminpass1")
	p, _, err := store.CreatePeer(e.db, "old-spoke", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TouchPeer(e.db, p.ID, time.Now().UTC().Format(time.RFC3339), "v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreatePeer(e.db, "never-seen", 1); err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "GET", "/api/admin/peers", "", tok)
	defer resp.Body.Close()
	var out struct {
		Peers []struct {
			Name         string `json:"name"`
			VersionState string `json:"version_state"`
		} `json:"peers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"old-spoke": "older", "never-seen": "unknown"}
	for _, p := range out.Peers {
		if w, ok := want[p.Name]; !ok || p.VersionState != w {
			t.Errorf("peer %s version_state = %q, want %q", p.Name, p.VersionState, want[p.Name])
		}
	}
}
