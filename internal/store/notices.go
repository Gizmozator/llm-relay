// Admin notices (ticket #51): announcements shown to users as dashboard
// banners — maintenance windows, incidents, model changes. Any server mode
// posts them; a hub's set additionally reaches every spoke's users via the
// `notices` fed frame (the spoke keeps a hub-tagged cache in THIS table,
// set-replaced by every push — see internal/fed/notices.go).
//
// Activity is a read-time rule, not a state column: a row is active until
// it is deleted or expires_at has passed (UTC RFC3339 string compare — the
// same convention as invite expiry, and every timestamp here is written by
// this package or normalized to that shape by the handler). The lazy filter
// means an expired row is NEVER served even between sweeps or in a stale
// spoke cache; SweepExpiredNotices then deletes dead rows for hygiene and
// so the hub can re-push the trimmed set on expiry.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Notice severities (the enum the CHECK constraint and the API validation
// share). The dashboard colours banners by these: info = neutral,
// warn = amber, error = red.
const (
	NoticeInfo  = "info"
	NoticeWarn  = "warn"
	NoticeError = "error"
)

// NoticeSources: local rows are this server's own notices; hub rows are the
// spoke-side cache of a hub's active set.
const (
	NoticeSourceLocal = "local"
	NoticeSourceHub   = "hub"
)

// NoticeCap bounds the ACTIVE local notices one server may hold (ticket
// #51, owner decision): creating at the cap AUTO-RETIRES the OLDEST active
// local notice in the same transaction as the insert — the create always
// succeeds, and the retired row is reported back (API `retired` field +
// its own audit line) so the action is visible, never silent. The hub
// cache is not capped: it mirrors a hub set that is itself capped, and
// dropping a hub's push over a local cap would silently fork the two views.
const NoticeCap = 10

// ErrNoticeHubRow: the target row is a hub-cache row — it is managed at the
// hub, not here (delete/edit refuse it rather than silently editing a
// mirror the next push would restore anyway).
var ErrNoticeHubRow = errors.New("hub notices are managed at the hub")

// Length bounds for notice text (runes, not bytes — the fields are free
// text). The API handler validates against these and the fed layer
// truncates hub-supplied text to them, so one number governs both paths.
const (
	NoticeTitleMaxRunes = 200
	NoticeBodyMaxRunes  = 4000
)

// ValidNoticeSeverity is the API-side enum check (mirrors the CHECK
// constraint so a bad value is a clean 400, not a driver error).
func ValidNoticeSeverity(s string) bool {
	return s == NoticeInfo || s == NoticeWarn || s == NoticeError
}

// Notice is one notices row. ExpiresAt is "" when the notice never expires.
// Source is "local" or "hub"; HubConnID/HubNoticeID are 0 for local rows.
// Key is the stable cross-replace identity the browser dismissal keys on:
// "local:<id>" for own rows, "hub:<conn>:<hub id>" for cache rows — two
// hubs may both have a notice id 5, so the conn segment keeps the
// dismissal namespaces apart.
//
// The JSON tags below are the model's shape only; the wire contract every
// notice surface serves is NoticeJSON (one definition, shared by the admin
// API, the user API and /v1/notices, so a field added here appears on all
// three at once).
type Notice struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	Severity    string `json:"severity"`
	CreatedAt   string `json:"created_at"`
	ExpiresAt   string `json:"expires_at"`
	Source      string `json:"source"`
	HubConnID   int64  `json:"hub_conn_id,omitempty"`
	HubNoticeID int64  `json:"hub_notice_id,omitempty"`
	Key         string `json:"key"`
}

// noticeCols is the canonical column order for every read here.
const noticeCols = `id, title, body, severity, created_at, COALESCE(expires_at,''),
	source, hub_conn_id, hub_notice_id`

func scanNotice(row interface{ Scan(...any) error }) (Notice, error) {
	var n Notice
	err := row.Scan(&n.ID, &n.Title, &n.Body, &n.Severity, &n.CreatedAt, &n.ExpiresAt,
		&n.Source, &n.HubConnID, &n.HubNoticeID)
	if err != nil {
		return Notice{}, err
	}
	n.Key = NoticeKey(n.Source, n.HubConnID, n.HubNoticeID, n.ID)
	return n, nil
}

// NoticeKey builds the stable dismissal key (see Notice.Key).
func NoticeKey(source string, connID, hubID, localID int64) string {
	if source == NoticeSourceHub {
		return fmt.Sprintf("hub:%d:%d", connID, hubID)
	}
	return fmt.Sprintf("local:%d", localID)
}

// NoticeJSON is THE wire shape of one notice row: every surface that
// serves notices (admin API, user API, /v1/notices) marshals this, so the
// contract documented in docs/api-contract.md and the agent guide is
// defined exactly once. ExpiresAt is null when the notice never expires.
func NoticeJSON(n Notice) map[string]any {
	var exp any
	if n.ExpiresAt != "" {
		exp = n.ExpiresAt
	}
	return map[string]any{
		"id": n.ID, "title": n.Title, "body": n.Body, "severity": n.Severity,
		"created_at": n.CreatedAt, "expires_at": exp,
		"source": n.Source, "key": n.Key,
	}
}

// NoticesJSON maps a whole set through NoticeJSON (never nil: an empty set
// serves as []).
func NoticesJSON(ns []Notice) []map[string]any {
	out := make([]map[string]any, 0, len(ns))
	for _, n := range ns {
		out = append(out, NoticeJSON(n))
	}
	return out
}

// activeWhere is the whole activity rule: unexpired. The string compare is
// chronological because both sides are UTC RFC3339 (see the file comment).
const activeWhere = `(expires_at IS NULL OR expires_at > ?)`

// ListActiveNotices returns every ACTIVE row — this server's own notices
// plus any hub-cache rows — newest first (created_at DESC, id DESC so two
// rows sharing a timestamp keep a stable order). This is what both user
// surfaces serve (/api/notices and /v1/notices): local store + hub cache
// merged, which is exactly what makes the spoke work while the hub is
// offline — the cache is just rows here.
func ListActiveNotices(db *sql.DB) ([]Notice, error) {
	return listNotices(db, activeWhere)
}

// ListLocalActiveNotices is the admin-facing list (what THIS server can
// manage) and the hub's push payload.
func ListLocalActiveNotices(db *sql.DB) ([]Notice, error) {
	return listNotices(db, activeWhere+` AND source='local'`)
}

func listNotices(db *sql.DB, where string) ([]Notice, error) {
	rows, err := db.Query(`SELECT `+noticeCols+` FROM notices
		WHERE `+where+` ORDER BY created_at DESC, id DESC`, now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notice{}
	for rows.Next() {
		n, err := scanNotice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// CreateNotice inserts one local notice and returns it, plus the notice
// AUTO-RETIRED to make room when the active local set was already at
// NoticeCap (nil when nothing was retired). expiresAt is a normalized UTC
// RFC3339 string or "" for "never"; refusing a past expiry is the caller's
// job (the handler would rather 400 than store an already-dead row).
//
// The cap rule is retire-oldest, not refuse (owner decision on #51): the
// newest announcement always lands, the oldest active local row dies in
// the SAME transaction — count, delete and insert are one atomic unit, so
// concurrent creates serialize on SQLite's write lock and the set never
// exceeds the cap, and a failed insert cannot leave the oldest deleted for
// nothing. "Oldest" is created_at ASC (id ASC as the tiebreaker, matching
// the read order's determinism).
func CreateNotice(db *sql.DB, title, body, severity, expiresAt string) (*Notice, *Notice, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	// ONE clock sample for the whole transaction: the COUNT, the retire
	// SELECT and the inserted created_at must agree on "now". now() is
	// second-granular; sampling per statement let a set that all shared one
	// expires_at (a batch create) fall between the COUNT (active == cap)
	// and the retire SELECT (no active row) — the create then died on a
	// bare sql.ErrNoRows instead of retiring, breaking the documented "the
	// create always succeeds" contract.
	ts := now()
	var active int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM notices
		WHERE source='local' AND `+activeWhere, ts).Scan(&active); err != nil {
		return nil, nil, err
	}
	var retired *Notice
	if active >= NoticeCap {
		r, err := scanNotice(tx.QueryRow(`SELECT `+noticeCols+` FROM notices
			WHERE source='local' AND `+activeWhere+`
			ORDER BY created_at ASC, id ASC LIMIT 1`, ts))
		if err != nil {
			// active >= NoticeCap > 0 guarantees a row; any error here is
			// a real failure (gone row, busy driver), not an empty set.
			return nil, nil, err
		}
		if _, err := tx.Exec(`DELETE FROM notices WHERE id=?`, r.ID); err != nil {
			return nil, nil, err
		}
		retired = &r
	}
	var exp any
	if expiresAt != "" {
		exp = expiresAt
	}
	res, err := tx.Exec(`INSERT INTO notices(title, body, severity, created_at, expires_at, source)
		VALUES(?,?,?,?,?,'local')`, title, body, severity, ts, exp)
	if err != nil {
		return nil, nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &Notice{ID: id, Title: title, Body: body, Severity: severity,
		CreatedAt: ts, ExpiresAt: expiresAt, Source: NoticeSourceLocal,
		Key: NoticeKey(NoticeSourceLocal, 0, 0, id)}, retired, nil
}

// UpdateNotice patches a LOCAL row with ONE UPDATE: each provided field
// contributes exactly one column to the SET list (a nil pointer leaves its
// column out of the statement entirely), so there is no read-modify-write
// window for concurrent PATCHes on different fields to clobber each other
// (#51 ocr: the old snapshot-rewrite lost updates exactly like the
// previously-fixed PutFederationSettings). The DSN's _txlock=immediate
// serializes writers, and the RowsAffected check makes a row that vanished
// mid-flight (cap auto-retire, expiry sweep) an honest ErrNotFound instead
// of a 200 for a notice that no longer exists. clearExpires clears the
// expiry; expiresAt sets it (nil = leave alone). A hub-cache row (or a
// missing id) is refused — ErrNoticeHubRow / ErrNotFound.
func UpdateNotice(db *sql.DB, id int64, title, body, severity *string, expiresAt *string, clearExpires bool) (*Notice, error) {
	sets := []string{}
	args := []any{}
	if title != nil {
		sets = append(sets, "title=?")
		args = append(args, *title)
	}
	if body != nil {
		sets = append(sets, "body=?")
		args = append(args, *body)
	}
	if severity != nil {
		sets = append(sets, "severity=?")
		args = append(args, *severity)
	}
	switch {
	case clearExpires:
		sets = append(sets, "expires_at=NULL")
	case expiresAt != nil:
		sets = append(sets, "expires_at=?")
		args = append(args, *expiresAt)
	}
	if len(sets) == 0 {
		return nil, errors.New("no fields to update")
	}
	// One tx (BEGIN IMMEDIATE via the DSN): the UPDATE, the disambiguation
	// read and the read-back share a snapshot — no other writer can slip
	// between them, so the returned row is exactly what this UPDATE wrote.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	args = append(args, id)
	res, err := tx.Exec(`UPDATE notices SET `+strings.Join(sets, ", ")+`
		WHERE id=? AND source='local'`, args...)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		// Nothing matched: no such row, or a hub-cache row — the same
		// honest disambiguation DeleteNotice does.
		var source string
		err := tx.QueryRow(`SELECT source FROM notices WHERE id=?`, id).Scan(&source)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return nil, ErrNoticeHubRow
	}
	cur, err := scanNotice(tx.QueryRow(`SELECT `+noticeCols+` FROM notices WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &cur, nil
}

// GetNotice returns one row by id (either source), ErrNotFound when absent.
// The delete handler pre-reads with it so its audit line can name what was
// removed: after the delete there is nothing left to resolve the id to
// (0027 keeps no archive — the audit row is the surviving record).
func GetNotice(db *sql.DB, id int64) (*Notice, error) {
	n, err := scanNotice(db.QueryRow(`SELECT `+noticeCols+` FROM notices WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// DeleteNotice removes a LOCAL row (an expired-but-unswept row is still
// deletable). Hub-cache rows are refused: they belong to the hub's set.
func DeleteNotice(db *sql.DB, id int64) error {
	// One tx (BEGIN IMMEDIATE via the DSN), the pattern UpdateNotice
	// established: the DELETE and the disambiguation read must see the same
	// snapshot. As two independent statements, a hub-cache row deleted
	// between them (expiry sweep, conn teardown) turned an honest 409
	// (ErrNoticeHubRow) into a misleading 404 (ErrNotFound).
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM notices WHERE id=? AND source='local'`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return tx.Commit()
	}
	var source string
	err = tx.QueryRow(`SELECT source FROM notices WHERE id=?`, id).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return ErrNoticeHubRow
}

// hubNoticeBatchMax is the STORE-side mirror of the fed layer's inbound
// frame cap (noticesWireMax in internal/fed/notices.go — the single source
// of truth for what one push carries). The store cannot reference it: fed
// imports store, so the dependency would invert into a cycle (and the
// symbol is unexported anyway). The mirror exists because the row-count
// invariant belongs HERE — ReplaceHubNotices' own "the guards live HERE"
// rule: a hostile or buggy caller must not be able to hand the store an
// unbounded batch just because the only known production caller clamps
// first. Keep the two values EQUAL; noticebatch252_test.go hardcodes 32
// and fails loudly in either drift direction.
const hubNoticeBatchMax = 32

// HubNoticeItem is one entry of a hub's `notices` frame, already validated
// and normalized by the fed layer (severity in the enum, timestamps UTC
// RFC3339, lengths bounded). ID is the notice's id AT THE HUB.
type HubNoticeItem struct {
	ID        int64
	Title     string
	Body      string
	Severity  string
	CreatedAt string
	ExpiresAt string // "" = never
}

// ReplaceHubNotices SET-REPLACES one hub connection's cache: every row
// tagged with that conn dies, the frame's rows take their place. Set-sync
// (not incremental) is what makes deletions propagate for free and lets an
// offline spoke catch up completely on reconnect. Scoped per connID so one
// hub's push can never clear another hub's cache (multi-hub spoke, #24).
// One transaction: a half-replaced cache is worse than a stale one. A
// batch larger than hubNoticeBatchMax is refused before anything is
// touched — the store-side mirror of the fed wire cap (#252).
func ReplaceHubNotices(db *sql.DB, connID int64, items []HubNoticeItem) error {
	// The identity guards live HERE, not only in the fed normalizer: a
	// non-positive conn id makes the DELETE match nothing (0028 forces
	// hub_conn_id > 0 on every hub row), so an empty set would "succeed"
	// having replaced nothing and a non-empty one would die on a raw CHECK
	// error that never names the real problem.
	if connID <= 0 {
		return fmt.Errorf("store: hub notice cache needs a positive conn id, got %d", connID)
	}
	// The count bound lives HERE for the same reason (#252): the wire cap
	// in the fed package is a DISTANT caller's discipline, not this
	// function's invariant — a per-row INSERT batch sized by the input
	// alone lets any caller (today, none does; tomorrow, maybe one that
	// should not) hold one immediate tx open for an unbounded number of
	// rows. REFUSED, not clamped, and BEFORE the transaction opens: the
	// fed layer already clamps + logs its wire cap with the frame's own
	// story, a second silent truncation here would fork the two policies
	// and hide the abuse from the log that names it — and a refused push
	// leaves the conn's running cache untouched (reject-before-touch,
	// the connID guard's ordering). The bound counts the INCOMING length,
	// mirroring the wire cap's placement on raw frame entries: repeating
	// ids cannot dress an oversized claim as a legal one.
	if len(items) > hubNoticeBatchMax {
		return fmt.Errorf("store: hub notice batch of %d entries exceeds the cap %d",
			len(items), hubNoticeBatchMax)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM notices WHERE source='hub' AND hub_conn_id=?`, connID); err != nil {
		return err
	}
	// A buggy or hostile frame can repeat an id or carry a non-positive
	// one; both break the identity contract (one dismissal key per notice)
	// and the tightened 0028 CHECK would reject the whole transaction.
	// The guard lives HERE, not only in the fed normalizer, so no caller
	// can install a colliding cache. Last entry per id wins.
	dedup := make(map[int64]HubNoticeItem, len(items))
	order := make([]int64, 0, len(items))
	for _, it := range items {
		if it.ID <= 0 {
			continue
		}
		if _, seen := dedup[it.ID]; !seen {
			order = append(order, it.ID)
		}
		dedup[it.ID] = it
	}
	for _, id := range order {
		it := dedup[id]
		var exp any
		if it.ExpiresAt != "" {
			exp = it.ExpiresAt
		}
		if _, err := tx.Exec(`INSERT INTO notices(title, body, severity, created_at, expires_at,
			source, hub_conn_id, hub_notice_id) VALUES(?,?,?,?,?,'hub',?,?)`,
			it.Title, it.Body, it.Severity, it.CreatedAt, exp, connID, it.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteHubNoticesForConn drops a deleted hub connection's cache rows (the
// dialer is gone, so no future frame will clear them — same teardown moment
// as the materializer's conn cleanup).
func DeleteHubNoticesForConn(db *sql.DB, connID int64) error {
	_, err := db.Exec(`DELETE FROM notices WHERE source='hub' AND hub_conn_id=?`, connID)
	return err
}

// DeleteAllHubNotices drops EVERY hub-cache row regardless of connection.
// The role-change path uses it: a box that stops being a spoke has no
// dialer left whose frames could clear the cache, and the merged read
// would serve a former hub's banners forever — the same rule PurgeSynthetic
// enforces for materialized models (anything left across a role change is
// stale by definition).
func DeleteAllHubNotices(db *sql.DB) error {
	_, err := db.Exec(`DELETE FROM notices WHERE source='hub'`)
	return err
}

// SweepExpiredNotices deletes every expired row (local and hub cache) and
// reports how many went. Correctness never depends on it (the read filter
// already hides expired rows); it bounds the table and gives the hub an
// event to re-push the trimmed set on.
func SweepExpiredNotices(db *sql.DB) (int, error) {
	res, err := db.Exec(`DELETE FROM notices WHERE expires_at IS NOT NULL AND expires_at <= ?`, now())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
