// Notice sync over the federation channel (ticket #51): frame codec, the
// hub→spoke full-set push (channel-up resync, create/delete propagation,
// set-replace semantics), the null-frame guard, and the no-upward rule for
// spoke notices. Uses the two-relay in-process harness from
// federation_test.go.
package fed_test

import (
	"encoding/json"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

func TestNoticesFrameCodec(t *testing.T) {
	in := &fed.Notices{T: fed.TNotices, Notices: []fed.Notice{
		{ID: 3, Title: "Maintenance", Body: "b", Severity: "warn",
			CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2026-01-02T00:00:00Z"},
	}}
	raw, err := fed.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	f, err := fed.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := f.(*fed.Notices)
	if !ok || len(out.Notices) != 1 || out.Notices[0].ID != 3 || out.Notices[0].ExpiresAt != "2026-01-02T00:00:00Z" {
		t.Fatalf("round trip wrong: %+v (%T)", f, f)
	}
	// The set field must serialize as [] when empty, never null: [] is
	// "hub shares nothing" (clears the cache), null is "no data" (keeps it).
	empty, err := fed.Encode(&fed.Notices{T: fed.TNotices, Notices: []fed.Notice{}})
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(empty, &probe); err != nil {
		t.Fatal(err)
	}
	if string(probe["notices"]) != "[]" {
		t.Fatalf("empty set must ride as [], got %s", probe["notices"])
	}
	// Encode refuses a mistagged frame (ticket #39 rule).
	if _, err := fed.Encode(&fed.Notices{T: "catalog"}); err == nil {
		t.Fatal("mistagged notices frame must not encode")
	}
	// Unknown type tags are a codec-level error — the read pump's contract
	// for ignoring a NEWER peer's frames (old peers never die on unknown
	// types, see conn.go's pump).
	if _, err := fed.Decode([]byte(`{"t":"notices_v2","notices":[]}`)); err == nil {
		t.Fatal("unknown frame type must error at the codec")
	}
}

// waitForNotices polls one relay's active set until it has want rows.
func waitForNotices(t *testing.T, r *relay, want int) []store.Notice {
	t.Helper()
	deadline := time.Now().Add(fedWaitTimeout)
	for {
		ns, err := store.ListActiveNotices(r.db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ns) == want {
			return ns
		}
		if time.Now().After(deadline) {
			t.Fatalf("relay %s: active notices settled at %d, want %d: %+v", r.name, len(ns), want, ns)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNoticesHubToSpokeSync(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()

	// A notice that exists BEFORE the spoke ever connects must land via
	// the channel-up push alone (no admin edit afterwards): this is the
	// offline-spoke catch-up path.
	if _, _, err := store.CreateNotice(hub.db, "pre-existing", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}

	spoke := newRelay(t, "spoke")
	_, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)

	ns := waitForNotices(t, spoke, 1)
	if ns[0].Source != "hub" || ns[0].Title != "pre-existing" || ns[0].HubNoticeID == 0 {
		t.Fatalf("channel-up push wrong: %+v", ns[0])
	}

	// Create while connected: the hub's NoticesChanged hook (the API
	// handler's call) delivers within the debounce window.
	n2, _, err := store.CreateNotice(hub.db, "live edit", "b", store.NoticeWarn, "")
	if err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	ns = waitForNotices(t, spoke, 2)
	var found bool
	for _, n := range ns {
		if n.HubNoticeID == n2.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("live create not pushed: %+v", ns)
	}

	// Delete propagates through the SET, not as a delta: the hub deletes
	// "pre-existing", the next full push simply lacks it, and the spoke's
	// set-replace drops it.
	var victim int64
	for _, n := range waitForNotices(t, hub, 2) {
		if n.Title == "pre-existing" {
			victim = n.ID
		}
	}
	if err := store.DeleteNotice(hub.db, victim); err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	ns = waitForNotices(t, spoke, 1)
	if ns[0].Title != "live edit" {
		t.Fatalf("set-replace kept a deleted notice: %+v", ns[0])
	}

	// Expiry: a hub notice whose expires_at passes is gone from the
	// spoke's SERVED set immediately (lazy filter on the spoke too),
	// even before any sweep or push touches it. RFC3339 has second
	// granularity, so the window is a couple of seconds, not sub-second.
	short, _, err := store.CreateNotice(hub.db, "blink", "b", store.NoticeInfo,
		time.Now().UTC().Add(2*time.Second).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 2)
	deadline := time.Now().Add(fedWaitTimeout)
	for {
		ns, err := store.ListActiveNotices(spoke.db)
		if err != nil {
			t.Fatal(err)
		}
		gone := true
		for _, n := range ns {
			if n.HubNoticeID == short.ID {
				gone = false
			}
		}
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expired hub notice still served on the spoke: %+v", ns)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The empty set is a legitimate push: hub deletes everything, the
	// spoke's cache must clear to zero (deletion propagation edge case).
	all, err := store.ListLocalActiveNotices(hub.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range all {
		if err := store.DeleteNotice(hub.db, n.ID); err != nil {
			t.Fatal(err)
		}
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 0)
}

func TestNoticesNeverTravelUp(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()
	spoke := newRelay(t, "spoke")
	_, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)
	waitForNotices(t, spoke, 0) // channel up, empty set landed

	// The spoke posts its own notice and fires its own change hook (what
	// its admin API does). Nothing may reach the hub: spoke notices are
	// for the spoke's own users only.
	if _, _, err := store.CreateNotice(spoke.db, "spoke-local", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.NoticesChanged()
	// Negative assertion — deliberately short: the hub's notice store and
	// its hub-cache stay empty.
	time.Sleep(300 * time.Millisecond)
	if ns, err := store.ListActiveNotices(hub.db); err != nil || len(ns) != 0 {
		t.Fatalf("spoke notice reached the hub: %+v (%v)", ns, err)
	}
	// And the spoke's own users still see it (local row, source=local).
	ns := waitForNotices(t, spoke, 1)
	if ns[0].Source != "local" {
		t.Fatalf("spoke notice lost its local tag: %+v", ns[0])
	}
}

func TestNoticesNullFrameKeepsCache(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()
	spoke := newRelay(t, "spoke")
	p, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)

	if _, _, err := store.CreateNotice(hub.db, "real", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 1)

	// A malformed frame (notices: null = "no data") must NOT clear the
	// spoke's cache — the Catalog null-vs-empty rule, same defense: one
	// broken frame must never wipe good data.
	if err := hub.mgr.Send(p.ID, &fed.Notices{T: fed.TNotices, Notices: nil}); err != nil {
		t.Fatal(err)
	}
	// Negative assertion — deliberately short: nothing should change.
	time.Sleep(300 * time.Millisecond)
	if ns, err := store.ListActiveNotices(spoke.db); err != nil || len(ns) != 1 {
		t.Fatalf("null frame wiped the cache: %+v (%v)", ns, err)
	}
	// A real empty set DOES clear it.
	if err := hub.mgr.Send(p.ID, &fed.Notices{T: fed.TNotices, Notices: []fed.Notice{}}); err != nil {
		t.Fatal(err)
	}
	waitForNotices(t, spoke, 0)
}

// A spoke that stops being one has no dialer left whose frames could clear
// its hub cache — the rows would serve a former hub's banners forever. The
// Reload role-transition sweep must drop them, same rule as PurgeSynthetic
// for materialized models (#51 ocr M2).
func TestNoticesPurgedOnRoleChange(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()
	spoke := newRelay(t, "spoke")
	_, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)

	if _, _, err := store.CreateNotice(hub.db, "from hub", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 1)
	// The spoke's OWN notice must survive the purge — only hub-tagged rows
	// are materialized data.
	if _, _, err := store.CreateNotice(spoke.db, "spoke own", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}

	if err := store.PutFederationSettings(spoke.db, store.FederationSettings{Role: store.FedRoleStandalone}); err != nil {
		t.Fatal(err)
	}
	if err := spoke.mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	ns, err := store.ListActiveNotices(spoke.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 1 || ns[0].Title != "spoke own" || ns[0].Source != "local" {
		t.Fatalf("role change did not purge the hub cache (or ate local rows): %+v", ns)
	}
}

// A frame repeating an id, or carrying a non-positive one, must install one
// row per honest id (last occurrence wins) and nothing else: duplicate rows
// share a dismissal key, so dismissing one banner would silently hide the
// others (#51 ocr).
func TestNoticesFrameDedupAndBadIDs(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()
	spoke := newRelay(t, "spoke")
	p, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)

	// Settle the channel through the normal push path first: the debounced
	// channel-up push must not still be in flight when the manual frame
	// lands, or the two set-replaces race each other.
	anchor, _, err := store.CreateNotice(hub.db, "anchor", "b", store.NoticeInfo, "")
	if err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 1)
	if err := store.DeleteNotice(hub.db, anchor.ID); err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 0)

	if err := hub.mgr.Send(p.ID, &fed.Notices{T: fed.TNotices, Notices: []fed.Notice{
		{ID: 5, Title: "first five", Severity: "info", CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: 0, Title: "no identity", Severity: "info", CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: -2, Title: "negative", Severity: "info", CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: 5, Title: "last five", Severity: "warn", CreatedAt: "2026-01-01T00:00:00Z"},
	}}); err != nil {
		t.Fatal(err)
	}
	ns := waitForNotices(t, spoke, 1)
	if ns[0].Title != "last five" || ns[0].HubNoticeID != 5 {
		t.Fatalf("dedup/last-wins broken: %+v", ns[0])
	}
}

// A frame that carries entries but NONE survive normalization (bad ids, or
// an unparseable expires_at — a hub version/format skew) is a malformed
// frame, not an "nothing to announce" set: it must not wipe the spoke's
// good cache. An honest [] still clears it (#51 attack scan).
func TestNoticesAllBadFrameKeepsCache(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hub.serveConnect()
	spoke := newRelay(t, "spoke")
	p, tok := hub.enroll("spoke")
	spoke.becomeSpoke(hub, tok)

	if _, _, err := store.CreateNotice(hub.db, "good", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	hub.mgr.NoticesChanged()
	waitForNotices(t, spoke, 1)

	// Every entry unusable (unparseable expires_at drops the entry): the
	// cache must survive untouched.
	if err := hub.mgr.Send(p.ID, &fed.Notices{T: fed.TNotices, Notices: []fed.Notice{
		{ID: 9, Title: "skewed", Severity: "info",
			CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "soon"},
	}}); err != nil {
		t.Fatal(err)
	}
	// Negative assertion — deliberately short: nothing should change.
	time.Sleep(300 * time.Millisecond)
	if ns, err := store.ListActiveNotices(spoke.db); err != nil || len(ns) != 1 || ns[0].Title != "good" {
		t.Fatalf("all-bad frame wiped the cache: %+v (%v)", ns, err)
	}
	// A real empty set DOES still clear it.
	if err := hub.mgr.Send(p.ID, &fed.Notices{T: fed.TNotices, Notices: []fed.Notice{}}); err != nil {
		t.Fatal(err)
	}
	waitForNotices(t, spoke, 0)
}
