// Hub connections (ticket #24): the spoke's LIST of hubs it dials. Before
// #24 the spoke's dial-in config was three settings keys naming exactly one
// hub; a row here is one entry of that list — label + URL + fed- token +
// optional pin + enable toggle — plus the per-federation identity the
// namespacing needs (slug) and the hub's last reported federation name
// (hub_name, ticket #23's key, now per connection).
//
// Token discipline: the fed- token is a secret this relay stores as entered
// (the spoke must present it verbatim, so it cannot be hashed at rest — same
// rule the old hub_token key had), but the API never echoes it back: it is
// returned exactly once by CreateHubConnection, and every read path reports
// only whether one is set. That is the invite-code / peer-token discipline
// applied to the spoke's own credentials.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/tlscert"
)

// HubConnection is one spoke→hub dial target.
type HubConnection struct {
	ID      int64  `json:"id"`
	Label   string `json:"label"`
	HubURL  string `json:"hub_url"`
	HubPin  string `json:"hub_pin"`
	Enabled bool   `json:"enabled"`
	// Slug is the namespace segment materialized names are built from
	// ("<slug>/<owner>/<model>"). Stable per connection identity: it changes
	// when the hub reports a different federation name or the label/URL is
	// edited, and the materializer moves the displaced name to models.alias
	// so old clients keep resolving.
	Slug string `json:"slug"`
	// HubName is the last federation name the hub reported in its hello_ack
	// (empty = never reported or cleared). Display only: the fairness label
	// and the status table.
	HubName string `json:"hub_name"`
	// TokenSet reports a stored fed- token without revealing it.
	TokenSet  bool   `json:"token_set"`
	CreatedAt string `json:"created_at"`
	// token is the stored fed- token, populated only for the dialer (the
	// spoke must present it verbatim). It is deliberately unexported so it
	// never serializes: every JSON read path reports TokenSet instead.
	token string
}

const hubConnCols = `id, label, hub_url, hub_pin, enabled, slug,
	COALESCE(hub_name,''), (fed_token != ''), created_at`

// hubConnDialCols is hubConnCols plus the raw token, for the dialer's list
// only (ListDialableHubConnections). The token never rides the public cols.
const hubConnDialCols = `id, label, hub_url, hub_pin, enabled, slug,
	COALESCE(hub_name,''), (fed_token != ''), created_at, fed_token`

func scanHubConn(row interface{ Scan(...any) error }) (*HubConnection, error) {
	c := &HubConnection{}
	var en int
	if err := row.Scan(&c.ID, &c.Label, &c.HubURL, &c.HubPin, &en, &c.Slug,
		&c.HubName, &c.TokenSet, &c.CreatedAt); err != nil {
		return nil, err
	}
	c.Enabled = en != 0
	return c, nil
}

// scanHubConnDial is scanHubConn plus the raw token (dialer path only).
func scanHubConnDial(row interface{ Scan(...any) error }) (*HubConnection, error) {
	c := &HubConnection{}
	var en int
	if err := row.Scan(&c.ID, &c.Label, &c.HubURL, &c.HubPin, &en, &c.Slug,
		&c.HubName, &c.TokenSet, &c.CreatedAt, &c.token); err != nil {
		return nil, err
	}
	c.Enabled = en != 0
	return c, nil
}

// Token returns the stored fed- token for the dialer (never serialized).
func (c *HubConnection) Token() string { return c.token }

// ListHubConnections lists every connection in id order — the first row is
// the legacy "primary" one (the auto-migrated single-hub config), which the
// legacy settings view keeps mirroring.
//
// ctx (#187): the connection list is an admin read on the request path
// (GET /api/admin/federation/connections), so a viewer who navigates away
// mid-load releases its pooled connection instead of holding it through a
// scan of a table the page will never render.
func ListHubConnections(ctx context.Context, db *sql.DB) ([]HubConnection, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+hubConnCols+` FROM hub_connections ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HubConnection{}
	for rows.Next() {
		c, err := scanHubConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ListDialableHubConnections lists the enabled connections the manager must
// keep a dialer for. This is the ONLY read path that carries the raw fed-
// token (the dialer must present it verbatim); every other path reports
// TokenSet only.
func ListDialableHubConnections(db *sql.DB) ([]HubConnection, error) {
	rows, err := db.Query(`SELECT ` + hubConnDialCols + ` FROM hub_connections WHERE enabled=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HubConnection{}
	for rows.Next() {
		c, err := scanHubConnDial(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ctx (#187): one indexed row, but it is read from an HTTP handler
// (GET/PUT /api/admin/federation/connections/{id}) and from the dialer, so
// it takes the caller's ctx like every other read on this path.
func HubConnectionByID(ctx context.Context, db *sql.DB, id int64) (*HubConnection, error) {
	c, err := scanHubConn(db.QueryRowContext(ctx, `SELECT `+hubConnCols+` FROM hub_connections WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// HubConnectionCount counts the rows (role validation: a spoke with no
// connection cannot be saved through the legacy single-hub form).
func HubConnectionCount(q rowQuerier) (int, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM hub_connections`).Scan(&n)
	return n, err
}

// validateHubDial canonicalizes and checks one connection's dial-in triple:
// https URL (hard TLS rule, plan 2026-11-24-remote-tls-v1), non-empty token,
// optional normalized pin. Shared by the connection CRUD and the legacy
// settings block so both doors enforce the same rules.
func validateHubDial(hubURL, token, pin string) (string, string, string, error) {
	hubURL = strings.TrimRight(strings.TrimSpace(hubURL), "/")
	u, err := url.Parse(hubURL)
	// Hostname() alongside Host: url.Parse("https://:443") yields a non-empty
	// Host (":443") with an EMPTY hostname — the dialer would have been aimed
	// at nothing (#227 C.51). peering.go's twin check carries the same rule.
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" {
		return "", "", "", fmt.Errorf("%w: spoke requires an https:// hub_url — federation connections require TLS", ErrFedConfig)
	}
	// Reject userinfo (#71): `https://legithub.example@attacker.tld/`
	// parses as a perfectly valid https URL whose Host is attacker.tld —
	// the dialer would dial the attacker and present the fed- token there,
	// while the UI and the audit trail echo the URL's friendly-looking
	// front. The dial target is scheme/host[:port][/path]; userinfo is
	// never part of a legitimate hub address.
	if u.User != nil {
		return "", "", "", fmt.Errorf("%w: hub_url must not carry userinfo", ErrFedConfig)
	}
	// Canonicalize the scheme to lowercase: url.Parse lowercases for the
	// check above but the raw string keeps its case, and the dialer's
	// case-sensitive https:// prefix check would reject "HTTPS://…".
	if i := strings.Index(hubURL, "://"); i >= 0 {
		hubURL = "https://" + hubURL[i+len("://"):]
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", "", fmt.Errorf("%w: spoke requires the hub server token", ErrFedConfig)
	}
	pin = strings.TrimSpace(pin)
	if pin != "" {
		normalized, err := tlscert.ParsePin(pin)
		if err != nil {
			return "", "", "", fmt.Errorf("%w: hub_pin: %w", ErrFedConfig, err)
		}
		pin = normalized
	}
	return hubURL, token, pin, nil
}

// CreateHubConnection adds one connection and returns it. The fed- token is
// the ONLY place the plaintext leaves this layer: every later read reports
// TokenSet.
func CreateHubConnection(db *sql.DB, label, hubURL, token, pin string, enabled bool) (*HubConnection, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := insertHubConnection(tx, label, hubURL, token, pin, enabled)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

// insertHubConnection is CreateHubConnection's body on an open executor, so
// the legacy settings path (upsertPrimaryConnection → PutFederationSettings)
// can create the primary row inside its own tx instead of committing beside
// it. CONTRACT: q is the caller's executor — both callers run it inside a tx
// (CreateHubConnection's own, PutFederationSettings' settings block), and
// the #96 cross-check runs BEFORE the row is inserted, so a refusal leaves
// no row behind even if a future caller ran this autocommit.
func insertHubConnection(q dbExec, label, hubURL, token, pin string, enabled bool) (*HubConnection, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil, fmt.Errorf("%w: connection label required", ErrFedConfig)
	}
	if utf8.RuneCountInString(label) > FedNameMaxLen {
		return nil, fmt.Errorf("%w: connection label must be at most %d characters", ErrFedConfig, FedNameMaxLen)
	}
	hubURL, token, pin, err := validateHubDial(hubURL, token, pin)
	if err != nil {
		return nil, err
	}
	// Mint the slug and run the #96 cross-check BEFORE the row exists (the
	// create-time allocator takes no exclude id, so nothing here needs the
	// insert): minting a slug a peering link already namespaces under is a
	// teardown cross-sweep waiting to happen, and the refusal now leaves
	// nothing to roll back instead of relying on the caller's tx.
	slug, err := uniqueSlug(q, 0, slugSource(hubURL, label, ""))
	if err != nil {
		return nil, err
	}
	if err := checkConnSlugFree(q, slug); err != nil {
		return nil, err
	}
	res, err := q.Exec(`INSERT INTO hub_connections(label,hub_url,fed_token,hub_pin,enabled,slug,hub_name,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, label, hubURL, token, pin, b2i(enabled), slug, "", now())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return scanHubConn(q.QueryRow(`SELECT `+hubConnCols+` FROM hub_connections WHERE id=?`, id))
}

// HubConnectionPatch is a partial edit: a nil field is left alone. FedToken
// replaces the stored token silently (it is never echoed, so a client that
// wants to change it just sends the new one).
type HubConnectionPatch struct {
	Label    *string
	HubURL   *string
	FedToken *string
	HubPin   *string
	Enabled  *bool
}

// UpdateHubConnection applies a partial edit. #136: the merged intent is
// built on the IN-TX re-read, not a pre-transaction snapshot — with the
// defaults taken from `cur` a PATCH that commits between the snapshot and
// Begin() was silently reverted (a label-only PATCH wrote back a stale
// hub_url/hub_pin, and the stale values even fed the slug re-derivation).
// BEGIN IMMEDIATE (DSN _txlock) serializes writers, so the in-tx read sees
// every write that committed before the lock — the #72 rule extended from
// hub_name to the whole row.
func UpdateHubConnection(db *sql.DB, id int64, p HubConnectionPatch) (*HubConnection, error) {
	token := "" // "" = keep the stored token (it is never read back out)
	if p.FedToken != nil {
		// #40: an explicitly SENT token must never collapse into the ""
		// keep-sentinel — that silently dropped a replace (and a
		// whitespace-only value) behind a success response. The contract
		// is now strict: OMIT the field to keep the stored token; SEND it
		// with a real value to replace; send it empty or whitespace-only
		// and the call is refused (400). "Clear the token" is not a
		// representable state — the dial triple requires a token (create
		// enforces it), and disabling a connection is what `enabled` is
		// for — so the honest answer to an empty send is an error, not a
		// silent keep.
		token = strings.TrimSpace(*p.FedToken)
		if token == "" {
			return nil, fmt.Errorf("%w: fed_token cannot be empty — omit the field to keep the stored token", ErrFedConfig)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Re-read the row INSIDE the tx (#72 + #136): the pre-tx snapshot is
	// stale the moment any other writer commits, and writing the snapshot
	// back wholesale silently reverted the live values — hub_name is a
	// slugSource, so the revert could also re-derive the whole namespace
	// from the wrong base (the #40 churn). Map a concurrent delete to the
	// ErrNotFound sentinel every other read here uses (#136): a row gone
	// between the door and the lock is a 404, not a 500.
	live, err := scanHubConn(tx.QueryRow(`SELECT `+hubConnCols+` FROM hub_connections WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	label, hubURL, pin := live.Label, live.HubURL, live.HubPin
	if p.Label != nil {
		label = strings.TrimSpace(*p.Label)
		if label == "" {
			return nil, fmt.Errorf("%w: connection label required", ErrFedConfig)
		}
		if utf8.RuneCountInString(label) > FedNameMaxLen {
			return nil, fmt.Errorf("%w: connection label must be at most %d characters", ErrFedConfig, FedNameMaxLen)
		}
	}
	if p.HubURL != nil {
		hubURL = *p.HubURL
	}
	if p.HubPin != nil {
		pin = *p.HubPin
	}
	if p.HubURL != nil || p.HubPin != nil || p.FedToken != nil {
		// The stored token is deliberately unreadable, so a URL/pin-only edit
		// validates the pair against a stand-in: the URL and pin rules are
		// what can fail here, and an existing row's token is non-empty by
		// construction (CreateHubConnection enforces it).
		probe := token
		if probe == "" {
			probe = "unchanged"
		}
		h, _, pinOut, err := validateHubDial(hubURL, probe, pin)
		if err != nil {
			return nil, err
		}
		hubURL, pin = h, pinOut
	}
	// Re-pointing at a different hub invalidates the last-known hub name
	// (mirror of upsertPrimaryConnection): the previous hub's label must not
	// decorate the new hub's row — neither the display name nor the slug
	// source — until the new handshake reports the truth. #136: compare the
	// CANONICAL forms — the freshly validated hubURL against the raw stored
	// value made a cosmetic stored difference (a trailing slash or uppercase
	// scheme left by the 0022 migration) look like a re-point, silently
	// clearing hub_name and re-deriving the whole namespace for an edit that
	// re-pointed at nothing.
	hubName := live.HubName
	if normHubDialURL(hubURL) != normHubDialURL(live.HubURL) {
		hubName = ""
		// #151: the hub-side owner name follows the same rule. A stale one
		// would make the NEW hub's self-use comparison match against an
		// identity the old hub echoed, silently dropping that hub's real
		// consumption from the ledger until the next handshake.
		if _, err := tx.Exec(`UPDATE hub_connections SET hub_owner_name=NULL WHERE id=?`, id); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(`UPDATE hub_connections SET label=?, hub_url=?, hub_pin=?, hub_name=?, enabled=? WHERE id=?`,
		label, hubURL, pin, hubName, b2i(boolOr(p.Enabled, live.Enabled)), id)
	if err != nil {
		return nil, err
	}
	// #136: the row was read a moment ago on this same executor — a zero-row
	// UPDATE means it vanished under us (mirror of upsertPrimaryConnection's
	// guard): never let a vanished row commit as a success.
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, fmt.Errorf("%w: connection %d vanished mid-write", ErrNotFound, id)
	}
	if token != "" {
		if _, err := tx.Exec(`UPDATE hub_connections SET fed_token=? WHERE id=?`, token, id); err != nil {
			return nil, err
		}
	}
	// The slug follows the identity inputs: a renamed hub or label moves the
	// namespace, and the materializer aliases the displaced names. A URL
	// re-point feeds the slug the URL fallback (hubName was just cleared).
	// #40 (ocr round): the SAME stability rule as EnsureConnectionSlugs —
	// re-derive only when the row's own slug stopped being a variant of
	// its own base (identity moved) or was never set. Re-deriving
	// unconditionally let a sibling's delete/rename snatch the freed base
	// through an unrelated PATCH — the exact untouched-row churn the
	// slug-stability rule forbids, just reachable via this path.
	slug := live.Slug
	if slug == "" || !slugIsOwnVariant(slug, slugSource(hubURL, label, hubName)) {
		slug, err = uniqueSlug(tx, id, slugSource(hubURL, label, hubName))
		if err != nil {
			return nil, err
		}
		// #96: the re-derived namespace must not be one a peering link
		// already owns. Only this branch mints a new slug — a PATCH that
		// leaves the slug alone moves no namespace and is not re-checked
		// (a pre-existing collision must stay PATCH-able so the operator
		// can rename the row OUT of it).
		if err := checkConnSlugFree(tx, slug); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE hub_connections SET slug=? WHERE id=?`, slug, id); err != nil {
			return nil, err
		}
	}
	c, err := scanHubConn(tx.QueryRow(`SELECT `+hubConnCols+` FROM hub_connections WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

func boolOr(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

func DeleteHubConnection(db *sql.DB, id int64) error {
	res, err := db.Exec(`DELETE FROM hub_connections WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteHubConnections drops every connection (the spoke→other-role sweep:
// the dial-in list belongs to the spoke role, same rule the old settings
// keys followed). Takes dbExec so PutFederationSettings can delete inside the
// same tx that writes the role key.
func DeleteHubConnections(q dbExec) error {
	_, err := q.Exec(`DELETE FROM hub_connections`)
	return err
}

// SetHubConnectionName persists the federation name a hub reported in its
// hello_ack (ticket #23, now per connection). Empty clears it (an ack with no
// name means the hub has none). Bounded like the hub's own write so a hostile
// hub cannot stuff the row through the handshake.
func SetHubConnectionName(db *sql.DB, id int64, name string) error {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > FedNameMaxLen {
		name = string([]rune(name)[:FedNameMaxLen])
	}
	_, err := db.Exec(`UPDATE hub_connections SET hub_name=? WHERE id=?`, name, id)
	return err
}

// SetHubConnectionOwnerName persists the hub-side username a hub reported in
// its hello_ack for THIS connection's token (#151) — the account the hub
// meters this spoke's traffic against. Empty stores NULL: an old hub sends
// nothing, and a hub that stops sending it must not leave a stale identity
// behind (the last handshake is the truth, same rule as hub_name). NULL is
// the "behave as today" state: the self-use comparison can never match it.
//
// It is deliberately NOT part of hubConnCols: it is a comparison input for the
// fairness folds, not a display field, and keeping it out of the read paths
// means no API surface starts echoing another box's username by accident.
func SetHubConnectionOwnerName(db *sql.DB, id int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		_, err := db.Exec(`UPDATE hub_connections SET hub_owner_name=NULL WHERE id=?`, id)
		return err
	}
	if utf8.RuneCountInString(name) > FedNameMaxLen {
		name = string([]rune(name)[:FedNameMaxLen])
	}
	_, err := db.Exec(`UPDATE hub_connections SET hub_owner_name=? WHERE id=?`, name, id)
	return err
}

// HubConnectionOwnerName reads back one connection's stored hub-side owner
// name ("" when unset or never learned). Test/diagnostic read — the fairness
// folds compare the column inside SQL and never load it.
func HubConnectionOwnerName(db *sql.DB, id int64) (string, error) {
	var v sql.NullString
	err := db.QueryRow(`SELECT hub_owner_name FROM hub_connections WHERE id=?`, id).Scan(&v)
	if err != nil {
		return "", err
	}
	return v.String, nil
}

// PrimaryHubConnectionID is the lowest-id connection — the row the legacy
// single-hub settings API mirrors (the auto-migrated original). ok=false
// when the spoke has no connections.
func PrimaryHubConnectionID(db *sql.DB) (int64, bool) {
	var id int64
	err := db.QueryRow(`SELECT id FROM hub_connections ORDER BY id LIMIT 1`).Scan(&id)
	if err != nil {
		return 0, false
	}
	return id, true
}

// GetHubFedName returns the primary connection's last-known hub federation
// name ("" when there is no connection or it never reported one). A read
// failure reads as "no name": the value only decorates a label.
//
// ctx (#187): this decorates a label inside AdminFedStats' spoke branch,
// between two ctx-aware reads — an uncancellable row read there still holds
// the pooled connection of a reader who has already gone. The error
// contract is unchanged: a failed read (cancellation included) reads as
// "no name", because the value only decorates a label.
func GetHubFedName(ctx context.Context, db *sql.DB) string {
	var v string
	err := db.QueryRowContext(ctx, `SELECT COALESCE(hub_name,'') FROM hub_connections ORDER BY id LIMIT 1`).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	return v
}

// HubConnectionNames maps connection id → display name (hub-reported name,
// else the label, else the slug) for the fairness labels and status table.
//
// ctx (#187): this is a federation read like any other — it takes a pooled
// connection, so the labeler that warms itself with it must be able to give
// that connection back when the reader goes away.
func HubConnectionNames(ctx context.Context, db *sql.DB) (map[int64]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(hub_name,''), NULLIF(label,''), slug, '')
		FROM hub_connections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- slugs

// slugMaxLen bounds a slug: it prefixes every materialized model name, so it
// stays short enough that the names stay readable.
const slugMaxLen = 24

// slugSource picks the slug input: the hub's reported federation name wins
// (that is the name the operator sees), then the admin's label, then the hub
// hostname (the always-available fallback).
func slugSource(hubURL, label, hubName string) string {
	for _, cand := range []string{hubName, label, hostOf(hubURL)} {
		if s := sanitizeSlug(cand); s != "" {
			return s
		}
	}
	return "hub"
}

// hostOf extracts the hostname of a hub URL (port stripped) for the last
// fallback slug.
func hostOf(hubURL string) string {
	u, err := url.Parse(hubURL)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	return host
}

// sanitizeSlug lowercases and collapses every run of non-alphanumerics to a
// single '-', trimming the result. Anything left empty (a name of pure
// punctuation) yields "" and the caller falls through to the next source.
func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				b.WriteRune('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if utf8.RuneCountInString(out) > slugMaxLen {
		out = strings.Trim(string([]rune(out)[:slugMaxLen]), "-")
	}
	return out
}

// rowQuerier is the QueryRow shape *sql.DB and *sql.Tx both satisfy, so the
// slug allocator has one body whether it runs on the open DB or inside a
// write transaction.
type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// dbExec is the read+write shape *sql.DB and *sql.Tx both satisfy: the
// connection helpers run either standalone or inside a caller's transaction
// (PutFederationSettings folds its connection changes into the settings tx,
// so role and dial-in list commit as one logical block). Query is here so
// the #96 cross-table slug check runs on the SAME executor as the write it
// guards (an uncommitted settings tx must be judged against the link rows
// the tx itself can still roll back, and never against a stale snapshot).
type dbExec interface {
	rowQuerier
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

// uniqueSlug reserves a slug for one connection (excludeID 0 = none),
// suffixing -2, -3 … past a collision. Two hubs whose names sanitize alike
// must still get distinct namespaces, and the unique index is the backstop
// if two writers race.
func uniqueSlug(q rowQuerier, excludeID int64, base string) (string, error) {
	if base == "" {
		base = "hub"
	}
	for n := 1; ; n++ {
		cand := base
		if n > 1 {
			cand = base + "-" + strconv.Itoa(n)
		}
		var taken int
		err := q.QueryRow(`SELECT COUNT(*) FROM hub_connections WHERE slug=? AND id != ?`,
			cand, excludeID).Scan(&taken)
		if err != nil {
			return "", err
		}
		if taken == 0 {
			return cand, nil
		}
		if n > 1000 {
			return "", fmt.Errorf("%w: no free slug for %q", ErrFedConfig, base)
		}
	}
}

// checkConnSlugFree is the #96 cross-namespace rule on the hub-connection
// side: federated rows from BOTH federated tables — hub connections here on
// a spoke, peering links on a hub — mint <slug>/… names into ONE flat
// namespace (models.name, model_groups.name), and each teardown prune
// (connRemoved / linkRemoved → DeleteFederatedGroupsNotIn) sweeps a whole
// <slug>/ prefix. Two owners of one namespace therefore delete each other's
// groups the moment either side is torn down, until the survivor's next
// catalog frame re-materializes them. The unique index on hub_connections
// never saw across the tables, so the check lives here at the write doors:
// a slug this mint would land on a peering link's namespace (PeerLinkSlug
// of the partner's handshake-reported federation name — the literal
// "partner" while no handshake has landed, exactly what linkRemoved sweeps)
// is refused with an honest error naming the slug and the link holding it.
func checkConnSlugFree(q dbExec, slug string) error {
	rows, err := q.Query(`SELECT id, name, COALESCE(partner_name,'') FROM peering_links`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name, pname string
		if err := rows.Scan(&id, &name, &pname); err != nil {
			return err
		}
		if PeerLinkSlug(pname) == slug {
			return fmt.Errorf("%w: slug %q is already the namespace of peering link %d (%s) — hub connections and peering links share one federated <slug>/ namespace",
				ErrFedConfig, slug, id, name)
		}
	}
	return rows.Err()
}

// HubOwnSlug is the hub's OWN federation slug — the prefix the hub stamps on
// every canonical name it builds for spoke-origin rows (hub-side global
// naming). It is the same sanitizeSlug the spoke-side connection slugs use,
// fed with the hub's federation name; spokes derive their connection slug
// from the name the hub reports in hello_ack, so with FedName set both sides
// land on the same slug. With FedName unset the hub falls back to "hub" and
// relayed global names carry that prefix — spokes use global names verbatim,
// so hub and spokes still agree on every string.
func HubOwnSlug(db *sql.DB) (string, error) {
	name, err := GetSetting(db, SettingFedName)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	if s := sanitizeSlug(name); s != "" {
		return s, nil
	}
	return "hub", nil
}

// slugIsOwnVariant reports whether an existing slug is consistent with a
// connection's own identity base: the bare base, or base with a uniquifying
// suffix (-2, -3 …) as uniqueSlug would have minted it. Such a slug needs
// no re-derivation no matter what OTHER rows did — see EnsureConnectionSlugs.
func slugIsOwnVariant(slug, base string) bool {
	if slug == base {
		return true
	}
	rest, ok := strings.CutPrefix(slug, base+"-")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// EnsureConnectionSlugs fills any empty slug (rows created by the 0022
// migration predating the slug column's population) and re-derives a
// non-empty one ONLY when its own identity inputs moved (#40). Re-running
// uniqueSlug for every row on every spoke reconcile used to let a
// SIBLING's delete or rename re-shuffle an untouched connection's slug
// (the freed "hub" base got snatched from its "-2" holder), rewriting the
// namespace segment of every materialized name that connection serves —
// churn the slug-stability rule (materialized names must not move under
// the consumer's feet) forbids. A slug that is still a variant of its own
// base is therefore left alone even when a collision-free better form
// exists; a hub that gains a federation name (slugSource changes) still
// re-derives, which is what this call exists for.
//
// #96 note: this backfill is deliberately NOT cross-checked against peering
// link namespaces — it runs at dial/reconcile time and its input can be the
// hello_ack-reported hub name (remote-influenced), so refusing here would
// let a remote's naming break the spoke's dialer instead of answering at
// the honest admin door. The guarded doors are create/PATCH
// (insertHubConnection / UpdateHubConnection); the handshake-name residual
// is documented in peering.md.
//
// ctx (#187): the ctx bounds the connection list this helper reads before it
// writes anything; the callers are the dialer (its own lifecycle ctx) and
// the manager's reconcile (no request to hang one on).
func EnsureConnectionSlugs(ctx context.Context, db *sql.DB) error {
	conns, err := ListHubConnections(ctx, db)
	if err != nil {
		return err
	}
	for _, c := range conns {
		base := slugSource(c.HubURL, c.Label, c.HubName)
		if c.Slug != "" && slugIsOwnVariant(c.Slug, base) {
			continue
		}
		want, err := uniqueSlug(db, c.ID, base)
		if err != nil {
			return err
		}
		if want != c.Slug {
			if _, err := db.Exec(`UPDATE hub_connections SET slug=? WHERE id=?`, want, c.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
