// Notices store layer (ticket #51): CRUD, the lazy expiry filter + sweep,
// the cap-10 auto-retire-oldest rule, and the per-hub set-replace cache.
package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func mustCreate(t *testing.T, d *sql.DB, title, sev, expires string) *store.Notice {
	t.Helper()
	n, retired, err := store.CreateNotice(d, title, "body of "+title, sev, expires)
	if err != nil {
		t.Fatalf("CreateNotice(%q): %v", title, err)
	}
	if retired != nil {
		t.Fatalf("CreateNotice(%q): unexpected retirement of %q", title, retired.Title)
	}
	return n
}

func titles(ns []store.Notice) []string {
	out := []string{}
	for _, n := range ns {
		out = append(out, n.Title)
	}
	return out
}

func TestNoticeCRUD(t *testing.T) {
	d := migratedDB(t)

	a := mustCreate(t, d, "Maintenance window", store.NoticeWarn, "")
	if a.ID == 0 || a.Source != "local" || a.Key != fmt.Sprintf("local:%d", a.ID) {
		t.Fatalf("create shape wrong: %+v", a)
	}
	mustCreate(t, d, "Model change", store.NoticeInfo, "")

	active, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	// Newest first: same-second created_at falls to id DESC (the id ASC
	// tiebreak is the OLDEST-first order the cap retire uses).
	if len(active) != 2 || active[0].Title != "Model change" {
		t.Fatalf("active set wrong: %v", titles(active))
	}

	newTitle := "Maintenance window (moved)"
	newSev := store.NoticeError
	got, err := store.UpdateNotice(d, a.ID, &newTitle, nil, &newSev, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != newTitle || got.Severity != newSev || got.Body != "body of Maintenance window" {
		t.Fatalf("patch did not merge: %+v", got)
	}
	// Body untouched by the patch, and the row still reads back patched.
	back, err := store.ListLocalActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 2 {
		t.Fatalf("local list wrong: %v", titles(back))
	}

	if err := store.DeleteNotice(d, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteNotice(d, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete: want ErrNotFound, got %v", err)
	}
	if _, err := store.UpdateNotice(d, a.ID, &newTitle, nil, nil, nil, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update gone row: want ErrNotFound, got %v", err)
	}
}

func TestNoticeExpiryIsLazy(t *testing.T) {
	d := migratedDB(t)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)

	mustCreate(t, d, "already over", store.NoticeInfo, past)
	mustCreate(t, d, "still running", store.NoticeError, future)
	mustCreate(t, d, "no end", store.NoticeWarn, "")

	// Expired rows are never served — by either list, without any sweep.
	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("expired row leaked into the active set: %v", titles(all))
	}
	local, err := store.ListLocalActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(local) != 2 {
		t.Fatalf("expired row leaked into the local set: %v", titles(local))
	}
	if all[0].Title != "no end" {
		t.Fatalf("newest-first broken: %v", titles(all))
	}

	// The sweep deletes them and reports the count; a second sweep is a no-op.
	n, err := store.SweepExpiredNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sweep removed %d rows, want 1", n)
	}
	if n, err = store.SweepExpiredNotices(d); err != nil || n != 0 {
		t.Fatalf("second sweep: %d, %v; want 0, nil", n, err)
	}
	// An expired row is deletable before the sweep (manual delete always
	// available), and clearing an expiry revives a row.
	exp := mustCreate(t, d, "expire me", store.NoticeInfo, past)
	if err := store.DeleteNotice(d, exp.ID); err != nil {
		t.Fatalf("delete of expired-but-unswept row: %v", err)
	}
	doomed := mustCreate(t, d, "doomed", store.NoticeInfo, future)
	revived, err := store.UpdateNotice(d, doomed.ID, nil, nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if revived.ExpiresAt != "" {
		t.Fatalf("clear expires did not clear: %+v", revived)
	}
}

// insertAged plants a local row with an explicit created_at (CreateNotice
// always stamps now(); the cap test needs a spread of ages).
func insertAged(t *testing.T, d *sql.DB, title, createdAt string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO notices(title, body, severity, created_at, source)
		VALUES(?,?, 'info', ?, 'local')`, title, "", createdAt)
	if err != nil {
		t.Fatal(err)
	}
}

func TestNoticeCapAutoRetiresOldest(t *testing.T) {
	d := migratedDB(t)
	// An expired row must not count toward the cap and must not be the
	// retire victim (it is not active). Created FIRST, while the set is
	// empty, so its own create does not trip the cap.
	mustCreate(t, d, "ghost", store.NoticeInfo, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	// Ten active local notices, a day apart, "oldest" first.
	base := time.Now().UTC().Add(-11 * 24 * time.Hour)
	for i := 0; i < store.NoticeCap; i++ {
		insertAged(t, d, fmt.Sprintf("n%02d", i), base.Add(time.Duration(i)*24*time.Hour).Format(time.RFC3339))
	}

	created, retired, err := store.CreateNotice(d, "the new one", "b", store.NoticeInfo, "")
	if err != nil {
		t.Fatal(err)
	}
	if retired == nil || retired.Title != "n00" {
		t.Fatalf("retired = %+v, want the oldest active row n00", retired)
	}
	if created.Title != "the new one" {
		t.Fatalf("new notice wrong: %+v", created)
	}

	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	got := titles(all)
	if len(got) != store.NoticeCap {
		t.Fatalf("active set is %d rows, want exactly the cap: %v", len(got), got)
	}
	for _, want := range []string{"n09", "the new one"} {
		if !strings.Contains(strings.Join(got, ","), want) {
			t.Fatalf("missing %q after retire: %v", want, got)
		}
	}
	if strings.Contains(strings.Join(got, ","), "n00") {
		t.Fatalf("oldest survived the cap: %v", got)
	}
	// The retired row is GONE, not expired-but-present.
	if _, err := store.UpdateNotice(d, retired.ID, ptr("x"), nil, nil, nil, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retired row still exists: %v", err)
	}
}

func TestNoticeHubCacheSetReplace(t *testing.T) {
	d := migratedDB(t)
	mustCreate(t, d, "local one", store.NoticeInfo, "")

	items := func(ids ...int64) []store.HubNoticeItem {
		out := []store.HubNoticeItem{}
		for _, id := range ids {
			out = append(out, store.HubNoticeItem{
				ID: id, Title: fmt.Sprintf("hub %d", id), Body: "b",
				Severity: store.NoticeWarn, CreatedAt: "2026-01-01T00:00:00Z",
			})
		}
		return out
	}
	if err := store.ReplaceHubNotices(d, 1, items(5, 6)); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceHubNotices(d, 2, items(5)); err != nil {
		t.Fatal(err)
	}
	// Set-sync: the second push REPLACES the first — id 6 is gone because
	// the hub no longer advertises it (deletion propagation for free).
	if err := store.ReplaceHubNotices(d, 1, items(7)); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 { // local one + hub1:7 + hub2:5
		t.Fatalf("merged set wrong: %v", titles(all))
	}
	for _, n := range all {
		switch n.Source {
		case "local":
			if n.Key != fmt.Sprintf("local:%d", n.ID) {
				t.Fatalf("local key wrong: %q", n.Key)
			}
		case "hub":
			if n.HubConnID == 0 || n.HubNoticeID == 0 {
				t.Fatalf("hub row lost its tags: %+v", n)
			}
			want := fmt.Sprintf("hub:%d:%d", n.HubConnID, n.HubNoticeID)
			if n.Key != want {
				t.Fatalf("hub key %q, want %q", n.Key, want)
			}
		default:
			t.Fatalf("bad source %q", n.Source)
		}
	}
	// Two hubs' caches are independent namespaces (conn-scoped replace).
	if err := store.ReplaceHubNotices(d, 2, nil); err != nil {
		t.Fatal(err)
	}
	all, _ = store.ListActiveNotices(d)
	if len(all) != 2 {
		t.Fatalf("conn 2 clear touched conn 1: %v", titles(all))
	}

	// Hub rows are served to users but never managed locally.
	var hubID int64
	for _, n := range all {
		if n.Source == "hub" {
			hubID = n.ID
		}
	}
	if _, err := store.UpdateNotice(d, hubID, ptr("x"), nil, nil, nil, false); !errors.Is(err, store.ErrNoticeHubRow) {
		t.Fatalf("update hub row: want ErrNoticeHubRow, got %v", err)
	}
	if err := store.DeleteNotice(d, hubID); !errors.Is(err, store.ErrNoticeHubRow) {
		t.Fatalf("delete hub row: want ErrNoticeHubRow, got %v", err)
	}
	// The local list (admin surface, hub push payload) never shows them.
	local, err := store.ListLocalActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(local) != 1 || local[0].Title != "local one" {
		t.Fatalf("local list leaked hub rows: %v", titles(local))
	}
	// Conn teardown clears exactly that conn's cache.
	if err := store.ReplaceHubNotices(d, 1, items(9)); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteHubNoticesForConn(d, 1); err != nil {
		t.Fatal(err)
	}
	all, _ = store.ListActiveNotices(d)
	if len(all) != 1 {
		t.Fatalf("conn teardown left rows: %v", titles(all))
	}
}

func TestNoticeSeverityEnum(t *testing.T) {
	for _, s := range []string{store.NoticeInfo, store.NoticeWarn, store.NoticeError} {
		if !store.ValidNoticeSeverity(s) {
			t.Fatalf("%q must be valid", s)
		}
	}
	for _, s := range []string{"", "INFO", "fatal", "info "} {
		if store.ValidNoticeSeverity(s) {
			t.Fatalf("%q must be invalid", s)
		}
	}
	// The CHECK constraint is the last line of defense below the handler.
	d := migratedDB(t)
	if _, err := d.Exec(`INSERT INTO notices(title, severity, created_at) VALUES('t','nope','2026-01-01T00:00:00Z')`); err == nil {
		t.Fatal("CHECK accepted a bad severity")
	}
	// And the local/hub tag invariant: a hub row without tags is refused.
	if _, err := d.Exec(`INSERT INTO notices(title, severity, created_at, source) VALUES('t','info','2026-01-01T00:00:00Z','hub')`); err == nil {
		t.Fatal("CHECK accepted a hub row without conn/notice tags")
	}
}

// TestUpdateNoticeAtomic pins the single-UPDATE semantics of UpdateNotice
// (#51 ocr M1): concurrent PATCHes on different fields must never lose an
// update, and a row that vanished before the UPDATE is an honest not-found,
// not a success for a notice that no longer exists.
func TestUpdateNoticeAtomic(t *testing.T) {
	d := migratedDB(t)

	// Delete-mid-patch: the old read-modify-write happily "succeeded" on a
	// row a cap auto-retire or the expiry sweep had already deleted (the
	// UPDATE matched 0 rows and nobody looked). One UPDATE + RowsAffected
	// reports it honestly.
	gone := mustCreate(t, d, "doomed", store.NoticeInfo, "")
	if err := store.DeleteNotice(d, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateNotice(d, gone.ID, ptr("too late"), nil, nil, nil, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update after delete: want ErrNotFound, got %v", err)
	}

	// Lost update: two PATCHes touching DIFFERENT fields race. Each UPDATE
	// names only its own columns, so both changes survive every
	// interleaving; the loop gives the scheduler many attempts at the
	// window the old snapshot-rewrite opened.
	for i := 0; i < 50; i++ {
		n := mustCreate(t, d, fmt.Sprintf("race %d", i), store.NoticeInfo, "")
		title := fmt.Sprintf("title by A %d", i)
		body := fmt.Sprintf("body by B %d", i)
		sev := store.NoticeError
		errs := make(chan error, 2)
		go func() {
			_, err := store.UpdateNotice(d, n.ID, &title, nil, nil, nil, false)
			errs <- err
		}()
		go func() {
			_, err := store.UpdateNotice(d, n.ID, nil, &body, &sev, nil, false)
			errs <- err
		}()
		for j := 0; j < 2; j++ {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: concurrent patch: %v", i, err)
			}
		}
		back, err := store.GetNotice(d, n.ID)
		if err != nil {
			t.Fatalf("round %d: read-back: %v", i, err)
		}
		if back.Title != title || back.Body != body || back.Severity != sev {
			t.Fatalf("round %d: lost update — one PATCH's field was clobbered: %+v", i, back)
		}
		if err := store.DeleteNotice(d, n.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// TestNoticeTagCheck pins the tightened 0028 CHECK. The 0027 formulation
// short-circuited past the hub half: a hub row with a zero tag satisfied
// it, collapsing every such row onto one dismissal key (hub:<conn>:0).
func TestNoticeTagCheck(t *testing.T) {
	d := migratedDB(t)
	// Each zero half of the hub tags is refused on its own.
	if _, err := d.Exec(`INSERT INTO notices(title, created_at, source, hub_conn_id, hub_notice_id)
		VALUES('t','2026-01-01T00:00:00Z','hub',3,0)`); err == nil {
		t.Fatal("CHECK accepted a hub row with hub_notice_id=0")
	}
	if _, err := d.Exec(`INSERT INTO notices(title, created_at, source, hub_conn_id, hub_notice_id)
		VALUES('t','2026-01-01T00:00:00Z','hub',0,5)`); err == nil {
		t.Fatal("CHECK accepted a hub row with hub_conn_id=0")
	}
	// Negative tags are just as identity-less as zero ones.
	if _, err := d.Exec(`INSERT INTO notices(title, created_at, source, hub_conn_id, hub_notice_id)
		VALUES('t','2026-01-01T00:00:00Z','hub',-1,-1)`); err == nil {
		t.Fatal("CHECK accepted negative hub tags")
	}
	// The local half keeps its both-tags-zero rule.
	if _, err := d.Exec(`INSERT INTO notices(title, created_at, source, hub_notice_id)
		VALUES('t','2026-01-01T00:00:00Z','local',5)`); err == nil {
		t.Fatal("CHECK accepted a local row carrying a hub tag")
	}
	// Honest rows of both kinds still fit.
	if err := store.ReplaceHubNotices(d, 3, []store.HubNoticeItem{
		{ID: 1, Title: "ok", Severity: store.NoticeInfo, CreatedAt: "2026-01-01T00:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, d, "local ok", store.NoticeInfo, "")
}

// TestReplaceHubNoticesDedup: a buggy or hostile frame repeating an id, or
// carrying a non-positive one, must not install duplicate cache rows (one
// dismissal key hiding several banners) or identity-less rows. The guard
// lives in the store, independent of which caller produced the items; the
// last entry per id wins.
func TestReplaceHubNoticesDedup(t *testing.T) {
	d := migratedDB(t)
	item := func(id int64, title string) store.HubNoticeItem {
		return store.HubNoticeItem{ID: id, Title: title, Severity: store.NoticeInfo,
			CreatedAt: "2026-01-01T00:00:00Z"}
	}
	if err := store.ReplaceHubNotices(d, 1, []store.HubNoticeItem{
		item(5, "first five"), item(0, "no identity"), item(-2, "negative"),
		item(5, "last five"), item(6, "six"),
	}); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	got := titles(all)
	if len(got) != 2 {
		t.Fatalf("dedup failed, rows: %v", got)
	}
	joined := strings.Join(got, ",")
	if !strings.Contains(joined, "last five") || strings.Contains(joined, "first five") {
		t.Fatalf("last entry per id must win: %v", got)
	}
	if !strings.Contains(joined, "six") {
		t.Fatalf("clean row lost: %v", got)
	}
}

// TestReplaceHubNoticesRejectsBadConnID: a non-positive conn id must fail
// loudly, not silently. The DELETE matches nothing for such an id (0028
// forces hub_conn_id > 0), so without the guard an empty set "succeeded"
// having replaced nothing, and a non-empty one died on a raw CHECK error
// that never named the conn id as the problem.
func TestReplaceHubNoticesRejectsBadConnID(t *testing.T) {
	d := migratedDB(t)
	item := store.HubNoticeItem{ID: 1, Title: "t", Severity: store.NoticeInfo,
		CreatedAt: "2026-01-01T00:00:00Z"}
	if err := store.ReplaceHubNotices(d, 0, nil); err == nil {
		t.Fatal("connID=0 with an empty set must be refused, not a silent no-op")
	}
	if err := store.ReplaceHubNotices(d, -1, []store.HubNoticeItem{item}); err == nil {
		t.Fatal("negative connID must be refused")
	}
	// A positive conn id still works (the guard is not a regression).
	if err := store.ReplaceHubNotices(d, 1, []store.HubNoticeItem{item}); err != nil {
		t.Fatal(err)
	}
}
