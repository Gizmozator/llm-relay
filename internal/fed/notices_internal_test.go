// normalizeHubNotice unit pins (ticket #51): the spoke-side defense against
// hub-supplied notice text — enum fallback, rune truncation, timestamp
// canonicalization and the drop rule for an untrustworthy expires_at.
package fed

import (
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestNormalizeHubNotice(t *testing.T) {
	// Severity fallback + pass-through of the good parts.
	it, ok := normalizeHubNotice(Notice{ID: 1, Title: "T", Body: "B",
		Severity: "apocalyptic", CreatedAt: "2026-01-01T00:00:00Z"})
	if !ok || it.Severity != store.NoticeInfo || it.Title != "T" || it.Body != "B" {
		t.Fatalf("bad severity not normalized: %+v ok=%v", it, ok)
	}

	// Oversized text is rune-truncated to the local bounds (a hostile hub
	// must not grow the cache past what a local admin could even store).
	longTitle := strings.Repeat("ä", store.NoticeTitleMaxRunes+50)
	longBody := strings.Repeat("ö", store.NoticeBodyMaxRunes+50)
	it, ok = normalizeHubNotice(Notice{ID: 2, Title: longTitle, Body: longBody,
		Severity: "warn", CreatedAt: "2026-01-01T00:00:00Z"})
	if !ok {
		t.Fatal("truncation case dropped the entry")
	}
	if len([]rune(it.Title)) != store.NoticeTitleMaxRunes || len([]rune(it.Body)) != store.NoticeBodyMaxRunes {
		t.Fatalf("not truncated: title=%d body=%d", len([]rune(it.Title)), len([]rune(it.Body)))
	}

	// Non-UTC offsets canonicalize to UTC RFC3339 (the store's string
	// compare needs the canonical shape).
	it, ok = normalizeHubNotice(Notice{ID: 3, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T05:00:00+02:00", ExpiresAt: "2026-06-01T00:00:00+02:00"})
	if !ok || it.CreatedAt != "2026-01-01T03:00:00Z" || it.ExpiresAt != "2026-05-31T22:00:00Z" {
		t.Fatalf("offsets not canonicalized: %+v", it)
	}

	// Unreadable created_at degrades to now (content survives); an
	// unreadable expires_at drops the entry (its lifetime claim is a lie).
	it, ok = normalizeHubNotice(Notice{ID: 4, Title: "t", Severity: "info", CreatedAt: "yesterday"})
	if !ok {
		t.Fatal("created_at fallback dropped the entry")
	}
	if _, err := time.Parse(time.RFC3339, it.CreatedAt); err != nil {
		t.Fatalf("created_at not canonical: %q", it.CreatedAt)
	}
	if _, ok := normalizeHubNotice(Notice{ID: 5, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "never"}); ok {
		t.Fatal("unparseable expires_at must drop the entry")
	}
	// Non-positive ids drop too: hub:<conn>:0 is a dismissal-key collision
	// (every zero-id entry shares it) and the 0028 CHECK rejects the row.
	if _, ok := normalizeHubNotice(Notice{ID: 0, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z"}); ok {
		t.Fatal("id=0 must drop the entry")
	}
	if _, ok := normalizeHubNotice(Notice{ID: -3, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z"}); ok {
		t.Fatal("negative id must drop the entry")
	}
}

// [atk2 M1] The hub-side notices push must bound its per-peer queue wait
// (the #29 rule catalogCtl runs): Hub.Send blocks on the Conn's out queue
// with NO deadline, so a slow-but-alive peer whose queue stays full parks
// the pusher goroutine and holds pushMu from every other destination and
// every re-arm. The push must give up after the budget and re-arm instead.
func TestNoticesPushSlowPeerDoesNotWedge(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// A live peer channel whose data lane is full and never drained: a bare
	// Conn (no writer goroutine exists, so no slot ever frees) registered on
	// the hub. Unregistered before Close so the teardown never touches a
	// Conn without a socket.
	conn := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	conn.out <- rawFrame{}
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 7}})
	defer mgr.hub.unregister(7, conn)
	if _, _, err := store.CreateNotice(d, "push me", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	mgr.notifs.sendBudget = 50 * time.Millisecond

	done := make(chan struct{})
	go func() { mgr.notifs.pushAll(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("notices pushAll wedged behind a slow peer's full queue")
	}
	// The dropped send is a failure, not a silent drop: the retry streak
	// armed (retry > 0 is set only by rearmAfterFailure — the channel-up
	// hook's changed() leaves it at 0, so this pins the push's own path).
	mgr.notifs.mu.Lock()
	retry := mgr.notifs.retry
	mgr.notifs.mu.Unlock()
	if retry == 0 {
		t.Fatal("slow-peer push did not re-arm the retry")
	}
}

// [atk2 L2] Manager.Close must cancel the notices loop's pending arm and
// refuse later ones: a debounce/retry timer armed shortly before Close must
// not fire afterwards and push against torn-down channels or a closed
// store — the loop's safety must not depend on the registry timing.
func TestNoticesCtlStopCancelsArms(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	mgr.notifs.changed() // arms the (hour-long) debounce
	mgr.notifs.mu.Lock()
	armed := mgr.notifs.timer != nil
	mgr.notifs.mu.Unlock()
	if !armed {
		t.Fatal("changed() did not arm the timer")
	}
	mgr.Close() // must stop the loop
	mgr.notifs.mu.Lock()
	timerAfter := mgr.notifs.timer
	mgr.notifs.mu.Unlock()
	if timerAfter != nil {
		t.Fatal("Close left a pending notices timer armed")
	}
	// And later arms are refused — changed() and the pushAll failure path
	// alike.
	mgr.notifs.changed()
	mgr.notifs.pushAll()
	mgr.notifs.mu.Lock()
	after, stopped := mgr.notifs.timer, mgr.notifs.stopped
	mgr.notifs.mu.Unlock()
	if after != nil || !stopped {
		t.Fatalf("changed()/pushAll after stop: timer=%v stopped=%v", after, stopped)
	}
}

// [atk2 ocr L3] stop() must wait out a pushAll that already passed the
// stopped check: main closes the sql.DB the moment Close returns, so a push
// still inside ListLocalActiveNotices or SendTimeout at that point is
// post-shutdown DB work. pushAll holds pushMu for its whole run, so stop
// acquires pushMu after setting the flag — when stop() returns, the in-
// flight push's own failure handling has already run.
func TestNoticesCtlStopWaitsInFlightPush(t *testing.T) {
	d := scanDB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour, CatalogDebounce: time.Hour})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "Test Federation"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// Slow peer: the send parks in SendTimeout for the whole budget, so the
	// push is verifiably still in flight when stop() is called.
	conn := &Conn{
		out:    make(chan rawFrame, 1),
		ctrl:   make(chan rawFrame, 4),
		closed: make(chan struct{}),
		opts:   Options{Log: log.New(io.Discard, "", 0)},
	}
	conn.out <- rawFrame{}
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: 7}})
	defer mgr.hub.unregister(7, conn)
	if _, _, err := store.CreateNotice(d, "push me", "b", store.NoticeInfo, ""); err != nil {
		t.Fatal(err)
	}
	mgr.notifs.sendBudget = 500 * time.Millisecond

	pushDone := make(chan struct{})
	go func() { mgr.notifs.pushAll(); close(pushDone) }()
	select {
	case <-pushDone:
		t.Fatal("push finished before it could be observed in flight")
	case <-time.After(50 * time.Millisecond):
	}
	mgr.notifs.stop()
	// stop() returned ⇒ the in-flight push is over: rearmAfterFailure (the
	// last thing pushAll does inside pushMu) already recorded the streak.
	// Without the pushMu wait, stop returns at ~50ms and retry is still 0.
	mgr.notifs.mu.Lock()
	retry := mgr.notifs.retry
	mgr.notifs.mu.Unlock()
	if retry == 0 {
		t.Fatal("stop() returned while the in-flight push was still running")
	}
}
