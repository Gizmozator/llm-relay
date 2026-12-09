// Notice expiry horizon (ticket #252, B.78): normalizeHubNotice drops an
// entry whose expires_at claims a lifetime past the sanity horizon, exactly
// like the unparseable-drop rule — a peer must not be able to install a
// banner that outlives every practical horizon (9999-12-31 parsed fine and
// sat in the spoke cache until the hub's next set-replace). The pins are
// deliberately SKEW-IMMUNE: the drop arms sit years/days past the horizon and
// the keep arms hours inside it, so every verdict is stable under any
// inter-clock delay — the decision path needs no injectable clock, and the
// #266 seam is deliberately NOT applied (disclosed in the ticket report;
// the boundary-exact verdict a seam would enable is not this ticket's law).
package fed

import (
	"database/sql"
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestNormalizeHubNoticeFarFutureExpiryDropped(t *testing.T) {
	// The hostile case verbatim: a well-formed date far past any sane
	// horizon. Pre-fix this parsed and installed; post-fix the entry drops
	// exactly like an unparseable expires_at.
	if _, ok := normalizeHubNotice(Notice{ID: 1, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "9999-12-31T23:59:59Z"}); ok {
		t.Fatal("expires_at 9999-12-31 must drop the entry (past the sanity horizon)")
	}
	// Horizon overflow computed from the real clock with DAY-scale slack:
	// the verdict cannot flip under any inter-clock delay, so this pin never
	// straddles the boundary and needs no clock seam.
	far := time.Now().UTC().Add(400 * 24 * time.Hour).Format(time.RFC3339)
	if _, ok := normalizeHubNotice(Notice{ID: 2, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: far}); ok {
		t.Fatalf("expires_at %s (now + 400d) must drop the entry", far)
	}
	// Instant-based, not string-based: the same far-future instant written
	// with a non-UTC offset drops too — the horizon verdict sees the parsed
	// instant, before UTC canonicalization.
	if _, ok := normalizeHubNotice(Notice{ID: 3, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "9999-12-31T23:59:59+14:00"}); ok {
		t.Fatal("far-future expiry with a non-UTC offset must drop too")
	}
}

// TestNormalizeHubNoticeNearFutureExpiryKept is the CONTROL (green pre-fix
// by design): the horizon refuses ONLY far-future claims. An ordinary
// scheduled window (hours out) normalizes and installs, and an expiry-less
// entry is untouched by any horizon.
func TestNormalizeHubNoticeNearFutureExpiryKept(t *testing.T) {
	near := time.Now().UTC().Add(2 * time.Hour)
	it, ok := normalizeHubNotice(Notice{ID: 7, Title: "t", Severity: "warn",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: near.Format(time.RFC3339)})
	if !ok {
		t.Fatal("a now+2h expiry must survive normalization")
	}
	if it.ExpiresAt != near.Format(time.RFC3339) {
		t.Fatalf("expiry not canonicalized: got %q", it.ExpiresAt)
	}
	it, ok = normalizeHubNotice(Notice{ID: 8, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z"})
	if !ok || it.ExpiresAt != "" {
		t.Fatalf("expiry-less entry changed: %+v ok=%v", it, ok)
	}
}

// spokeWithFakeConn returns a spoke-role manager over a migrated DB with one
// identity-only channel registered for connID 7. onNotices only pointer-
// compares the channel (the replaced-channel guard) and never writes to it,
// and Manager.Close does not touch the spoke registry (spoke channels belong
// to dialers, and this manager has none), so the bare Conn is teardown-safe.
func spokeWithFakeConn(t *testing.T) (*Manager, *sql.DB, *Conn) {
	t.Helper()
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	t.Cleanup(mgr.Close)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleSpoke}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	conn := &Conn{}
	mgr.setSpokeConn(7, conn, "Hub One", "test/1.0", "hub-one")
	return mgr, d, conn
}

// TestOnNoticesFarFutureBannerInstallsNoRow is the observable B.78 arm: one
// frame, one entry claiming 9999-12-31. Pre-fix the banner INSTALLS (the
// defect); post-fix the entry drops, the frame carries no usable entries, and
// the cache-kept rule leaves the spoke with NO row.
func TestOnNoticesFarFutureBannerInstallsNoRow(t *testing.T) {
	mgr, d, conn := spokeWithFakeConn(t)
	mgr.onNotices(conn, 7, &Notices{T: TNotices, Notices: []Notice{
		{ID: 1, Title: "eternal banner", Severity: "error",
			CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "9999-12-31T23:59:59Z"},
	}})
	ns, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 0 {
		t.Fatalf("far-future expiry installed a row: %+v", ns)
	}
}

// TestOnNoticesMixedHorizonFrameInstallsOnlySaneEntry pins that the horizon
// drop is PER-ENTRY and composes with the half-truth rule: a frame carrying
// one past-horizon entry and one ordinary window installs exactly the sane
// one. Pre-fix this is RED too (both entries install); it also kills the
// wrong fix shape "any past-horizon entry rejects the WHOLE frame" (which
// would install 0 and fail here).
func TestOnNoticesMixedHorizonFrameInstallsOnlySaneEntry(t *testing.T) {
	mgr, d, conn := spokeWithFakeConn(t)
	near := time.Now().UTC().Add(48 * time.Hour)
	mgr.onNotices(conn, 7, &Notices{T: TNotices, Notices: []Notice{
		{ID: 1, Title: "past horizon", Severity: "warn",
			CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "9999-12-31T23:59:59Z"},
		{ID: 2, Title: "ordinary window", Severity: "info",
			CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: near.Format(time.RFC3339)},
	}})
	ns, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 1 || ns[0].Title != "ordinary window" || ns[0].HubNoticeID != 2 {
		t.Fatalf("want exactly the sane entry, got: %+v", ns)
	}
}
