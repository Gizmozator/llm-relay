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
