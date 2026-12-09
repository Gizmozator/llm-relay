// Store-level tests for the borrowed-row admin control (ticket #116): the
// peer allowlist table, the single visibility verdict every gate shares
// (FedBorrowVisible), the name-based forward lookup (FedNameWithheldForPeer),
// the narrow admin PATCH (UpdateFedBorrowedPatch), and the persistence rule —
// a provider re-push must never undo the admin's flags on a materialized row.
package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

func borrowDB(t *testing.T) *sql.DB {
	t.Helper()
	d := testfixture.Migrated(t, "borrow.db")
	return d
}

// borrowPeer creates a user + peer registration and returns the peer id.
func borrowPeer(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	u, err := store.CreateUser(d, name, "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, name, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// borrowRow seeds a hub-side materialized row: a synthetic peer:// backend
// plus a model on it (CreateModel defaults: enabled, public, fed_visibility
// 'off' — the tests set the flags they care about).
func borrowRow(t *testing.T, d *sql.DB, backend, name string) *store.Model {
	t.Helper()
	be, err := store.CreateBackend(d, backend, backend, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up-"+name, name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func setFlags(t *testing.T, d *sql.DB, modelID int64, enabled int, vis string) {
	t.Helper()
	if _, err := d.Exec(`UPDATE models SET enabled=?, fed_visibility=? WHERE id=?`,
		enabled, vis, modelID); err != nil {
		t.Fatal(err)
	}
}

func allowPeer(t *testing.T, d *sql.DB, modelID, peerID int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO fed_peer_allowlist(model_id, peer_id) VALUES(?,?)`,
		modelID, peerID); err != nil {
		t.Fatal(err)
	}
}

func TestFedBorrowVisibleMatrix(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	origin := borrowPeer(t, d, "origin")
	m := borrowRow(t, d, store.PeerBackendURL(origin), "shared")

	cases := []struct {
		name    string
		enabled int
		vis     string
		allow   bool
		want    bool
	}{
		{"all+enabled", 1, "all", false, true},
		{"off+enabled", 1, "off", false, false},
		{"allowlist+listed", 1, "allowlist", true, true},
		{"allowlist+unlisted", 1, "allowlist", false, false},
		{"all+disabled", 0, "all", false, false},
		{"allowlist+listed+disabled", 0, "allowlist", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := d.Exec(`DELETE FROM fed_peer_allowlist WHERE model_id=?`, m.ID); err != nil {
				t.Fatal(err)
			}
			setFlags(t, d, m.ID, tc.enabled, tc.vis)
			if tc.allow {
				allowPeer(t, d, m.ID, dest)
			}
			got, err := store.FedBorrowVisible(d, m.ID, dest)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("FedBorrowVisible = %v, want %v", got, tc.want)
			}
		})
	}
	// A gone row is ErrNotFound, not a silent "withheld".
	if _, err := store.FedBorrowVisible(d, 9999, dest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing row = %v, want ErrNotFound", err)
	}
}

func TestFedNameWithheldForPeer(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	origin := borrowPeer(t, d, "origin")

	// A namespaced row: canonical name + the provider's wire name. Both must
	// resolve to the same verdict (the forward path peeks whatever the
	// client typed).
	m := borrowRow(t, d, store.PeerBackendURL(origin), "peerA/alice/m1")
	if _, err := d.Exec(`UPDATE models SET fed_wire_name='m1', fed_visibility='off' WHERE id=?`,
		m.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"peerA/alice/m1", "m1"} {
		found, withheld, err := store.FedNameWithheldForPeer(d, name, dest)
		if err != nil {
			t.Fatal(err)
		}
		if !found || !withheld {
			t.Errorf("%q: found=%v withheld=%v, want withheld 'off' row", name, found, withheld)
		}
	}
	// enabled=1 + all → not withheld.
	setFlags(t, d, m.ID, 1, "all")
	if found, withheld, _ := store.FedNameWithheldForPeer(d, "m1", dest); !found || withheld {
		t.Errorf("visible row reported withheld (found=%v)", found)
	}
	// A disabled row is STILL FOUND (the gate must see it — ResolveTarget
	// would not) and withheld.
	setFlags(t, d, m.ID, 0, "all")
	if found, withheld, _ := store.FedNameWithheldForPeer(d, "m1", dest); !found || !withheld {
		t.Errorf("disabled row: found=%v withheld=%v, want found+withheld", found, withheld)
	}
	// allowlist: listed → not withheld; unlisted → withheld.
	setFlags(t, d, m.ID, 1, "allowlist")
	if found, withheld, _ := store.FedNameWithheldForPeer(d, "m1", dest); !found || !withheld {
		t.Errorf("unlisted allowlist: found=%v withheld=%v, want withheld", found, withheld)
	}
	allowPeer(t, d, m.ID, dest)
	if found, withheld, _ := store.FedNameWithheldForPeer(d, "m1", dest); !found || withheld {
		t.Errorf("listed allowlist: found=%v withheld=%v, want visible", found, withheld)
	}
	// Names that name no borrowed row: found=false, the caller's rules apply.
	borrowRow(t, d, "http://engine:8080", "local-model")
	if found, _, err := store.FedNameWithheldForPeer(d, "local-model", dest); err != nil || found {
		t.Errorf("local model: found=%v err=%v, want found=false", found, err)
	}
	if found, _, err := store.FedNameWithheldForPeer(d, "no-such-model", dest); err != nil || found {
		t.Errorf("unknown name: found=%v err=%v, want found=false", found, err)
	}
	// Spoke-side forms never carry hub admin flags: the conn form and hub://.
	spokeSide := borrowRow(t, d, store.PeerBackendURLVia(3, origin), "via-conn")
	if found, _, _ := store.FedNameWithheldForPeer(d, "via-conn", dest); found {
		t.Error("peer://c… row resolved as a borrowed row — spoke-side form must be excluded")
	}
	hubSide := borrowRow(t, d, "hub://federation", "hub-row")
	if found, _, _ := store.FedNameWithheldForPeer(d, "hub-row", dest); found {
		t.Error("hub:// row resolved as a borrowed row — spoke-side form must be excluded")
	}
	_ = spokeSide
	_ = hubSide
}

func TestFedPeerAllowlistHelpers(t *testing.T) {
	d := borrowDB(t)
	p1 := borrowPeer(t, d, "p1")
	p2 := borrowPeer(t, d, "p2")
	m := borrowRow(t, d, store.PeerBackendURL(p2), "row")

	// MissingPeerIDs: batched, deduped, order-preserving.
	missing, err := store.MissingPeerIDs(d, []int64{p2, 4242, 4242, p1, 777})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 2 || missing[0] != 4242 || missing[1] != 777 {
		t.Errorf("missing = %v, want [4242 777]", missing)
	}
	if missing, err := store.MissingPeerIDs(d, []int64{p1, p2}); err != nil || missing != nil {
		t.Errorf("all-present = %v/%v, want nil/nil", missing, err)
	}

	// SetFedPeerAllowlistTx: wholesale replace, dedup, unknown id refuses.
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetFedPeerAllowlistTx(tx, m.ID, []int64{p1, p1, p2}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	list, err := store.FedPeerAllowlist(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0] != p1 || list[1] != p2 {
		t.Errorf("allowlist = %v, want [%d %d]", list, p1, p2)
	}
	tx, err = d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetFedPeerAllowlistTx(tx, m.ID, []int64{9999}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown peer = %v, want ErrNotFound", err)
	}
	tx.Rollback()
	tx, err = d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetFedPeerAllowlistTx(tx, m.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if list, _ := store.FedPeerAllowlist(d, m.ID); len(list) != 0 {
		t.Errorf("empty commit must clear, got %v", list)
	}
}

func TestUpdateFedBorrowedPatch(t *testing.T) {
	d := borrowDB(t)
	p1 := borrowPeer(t, d, "p1")
	p2 := borrowPeer(t, d, "p2")
	m := borrowRow(t, d, store.PeerBackendURL(p2), "patchable")

	// Enum: 'owner' is user-derived — never valid on a borrowed row. An
	// unknown value is refused the same way (the gates have no case for it —
	// fail closed at the write, the CHECK constraint is the last line).
	if _, err := store.UpdateFedBorrowedPatch(d, m.ID,
		store.FedBorrowedPatch{FedVisibility: "owner"}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("owner = %v, want ErrFedConfig", err)
	}
	if _, err := store.UpdateFedBorrowedPatch(d, m.ID,
		store.FedBorrowedPatch{FedVisibility: "sideways"}); !errors.Is(err, store.ErrFedConfig) {
		t.Errorf("unknown vis = %v, want ErrFedConfig", err)
	}
	// #116 ocr: 'allowlist' with no list is legal at the store too — the
	// door no longer pairs them (empty = "nobody yet", fail-closed).
	if _, err := store.UpdateFedBorrowedPatch(d, m.ID,
		store.FedBorrowedPatch{FedVisibility: "allowlist"}); err != nil {
		t.Errorf("allowlist without peers = %v, want ok (empty list = nobody yet)", err)
	}
	peers := []int64{p1}
	got, err := store.UpdateFedBorrowedPatch(d, m.ID, store.FedBorrowedPatch{
		FedVisibility: "allowlist", FedPeerIDs: &peers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "allowlist" || len(got.FedPeerIDs) != 1 || got.FedPeerIDs[0] != p1 {
		t.Errorf("after allowlist patch: %s %v", got.FedVisibility, got.FedPeerIDs)
	}
	// Switching to off/all CLEARS the list on purpose: a stale list under a
	// mode that ignores it is a lie the UI could re-apply.
	got, err = store.UpdateFedBorrowedPatch(d, m.ID, store.FedBorrowedPatch{FedVisibility: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if got.FedVisibility != "off" || len(got.FedPeerIDs) != 0 {
		t.Errorf("after off: %s %v, want off + empty list", got.FedVisibility, got.FedPeerIDs)
	}
	// enabled + visibility + alias ride the same tx.
	off := false
	pub := "public"
	alias := "friendly"
	got, err = store.UpdateFedBorrowedPatch(d, m.ID, store.FedBorrowedPatch{
		Enabled: &off, Visibility: &pub, Alias: &alias,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Visibility != "public" || got.Alias != "friendly" {
		t.Errorf("patch = %+v, want disabled/public/friendly", got)
	}
	if _, err := store.UpdateFedBorrowedPatch(d, m.ID,
		store.FedBorrowedPatch{Visibility: strptr("private")}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("bad visibility = %v, want ErrInvalid", err)
	}
}

func strptr(s string) *string { return &s }

// The persistence rule (#116): the materializer's UPDATE arms must never
// overwrite the admin's fields — only the INSERT takes defaults. A provider
// re-push (same prices AND gated repricing) must leave enabled, visibility,
// fed_visibility and the peer allowlist exactly as the admin left them.
func TestMaterializeKeepsAdminFlags(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	origin := borrowPeer(t, d, "origin")
	be, err := store.CreateBackend(d, store.PeerBackendURL(origin), store.PeerBackendURL(origin), "")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "peerA/alice/m1", UpstreamModel: "m1",
		Alias: "m1", PriceIn: 10, PriceOut: 20}

	// First materialization: the row is born fed_visibility='all' (inherit).
	// (#124: and born price-gated — accept so the flag tests below see a
	// serving row; the re-push arms are unchanged by the gate.)
	if _, err := store.UpsertFedModelGated(d, be.ID, in); err != nil {
		t.Fatal(err)
	}
	acceptBirthGate(t, d, "peerA/alice/m1")
	m, _, err := store.ModelByName(d, "peerA/alice/m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.FedVisibility != "all" || !m.Enabled || m.Visibility != "public" {
		t.Errorf("fresh materialization = %s enabled=%v vis=%s, want all/true/public",
			m.FedVisibility, m.Enabled, m.Visibility)
	}

	// The admin overrides everything the door owns.
	peers := []int64{dest}
	disabled := false
	internal := "internal"
	if _, err := store.UpdateFedBorrowedPatch(d, m.ID, store.FedBorrowedPatch{
		Enabled: &disabled, Visibility: &internal,
		FedVisibility: "allowlist", FedPeerIDs: &peers,
	}); err != nil {
		t.Fatal(err)
	}

	// Re-push with the SAME prices: the plain UPDATE arm.
	if _, err := store.UpsertFedModelGated(d, be.ID, in); err != nil {
		t.Fatal(err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Visibility != "internal" || got.FedVisibility != "allowlist" {
		t.Errorf("re-push undid the admin: enabled=%v vis=%s fed=%s",
			got.Enabled, got.Visibility, got.FedVisibility)
	}
	if list, _ := store.FedPeerAllowlist(d, m.ID); len(list) != 1 || list[0] != dest {
		t.Errorf("re-push undid the allowlist: %v", list)
	}

	// Re-push with DIFFERENT prices: the #59 gated UPDATE arm must hold the
	// line just the same.
	gated := in
	gated.PriceIn = 99
	if _, err := store.UpsertFedModelGated(d, be.ID, gated); err != nil {
		t.Fatal(err)
	}
	got, err = store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Visibility != "internal" || got.FedVisibility != "allowlist" {
		t.Errorf("gated re-push undid the admin: enabled=%v vis=%s fed=%s",
			got.Enabled, got.Visibility, got.FedVisibility)
	}
	if list, _ := store.FedPeerAllowlist(d, m.ID); len(list) != 1 || list[0] != dest {
		t.Errorf("gated re-push undid the allowlist: %v", list)
	}
	// The row is still the SAME row (no delete+insert sneaking defaults in).
	if got.ID != m.ID {
		t.Errorf("row id moved %d → %d", m.ID, got.ID)
	}
}

func TestFedBorrowedAdminSnapshot(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	origin := borrowPeer(t, d, "origin")
	other := borrowPeer(t, d, "other")

	// Hub-side borrowed rows on origin's backend (ONE backend: the rows
	// share it, like real materialization).
	be, err := store.CreateBackend(d, store.PeerBackendURL(origin), store.PeerBackendURL(origin), "")
	if err != nil {
		t.Fatal(err)
	}
	newModel := func(name string) *store.Model {
		m, err := store.CreateModel(d, be.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	offRow := newModel("off-row")
	setFlags(t, d, offRow.ID, 1, "off")
	disRow := newModel("dis-row")
	setFlags(t, d, disRow.ID, 0, "all")
	alRow := newModel("al-row")
	setFlags(t, d, alRow.ID, 1, "allowlist")
	allowPeer(t, d, alRow.ID, dest)
	// A wire-named row: the snapshot must key BOTH names.
	wireRow := newModel("peerA/alice/wire")
	setFlags(t, d, wireRow.ID, 1, "off")
	if _, err := d.Exec(`UPDATE models SET fed_wire_name='wire' WHERE id=?`, wireRow.ID); err != nil {
		t.Fatal(err)
	}
	// #249: a wire/canonical collision between two ENABLED rows of one
	// origin — row A (lower id) carries the admin's veto (fed_visibility
	// 'off') and its WIRE name is the collision key W; row B (higher id)
	// is plain 'all' and its canonical name is W. The merged entry for W
	// must keep the stricter restriction: row order must never decide
	// visibility.
	vetoRow := newModel("veto-row")
	setFlags(t, d, vetoRow.ID, 1, "off")
	if _, err := d.Exec(`UPDATE models SET fed_wire_name='collide' WHERE id=?`, vetoRow.ID); err != nil {
		t.Fatal(err)
	}
	allRow := newModel("collide")
	setFlags(t, d, allRow.ID, 1, "all")
	// Rows that must NOT enter the snapshot: local + spoke-side conn form.
	borrowRow(t, d, "http://engine:8080", "local")
	borrowRow(t, d, store.PeerBackendURLVia(3, origin), "spoke-side")

	snap, err := store.FedBorrowedAdmin(d)
	if err != nil {
		t.Fatal(err)
	}
	byOrigin := snap[origin]
	if byOrigin == nil {
		t.Fatalf("origin %d missing from snapshot: %v", origin, snap)
	}
	if len(snap) != 1 {
		t.Errorf("snapshot has extra origins: %v", snap)
	}
	if f := byOrigin["off-row"]; f == nil || f.WithheldFor(dest) != true {
		t.Error("off-row not withheld")
	}
	if f := byOrigin["dis-row"]; f == nil || f.WithheldFor(dest) != true {
		t.Error("disabled row not withheld")
	}
	if f := byOrigin["al-row"]; f == nil || f.WithheldFor(dest) != false {
		t.Error("allowlisted row withheld from listed peer")
	}
	if f := byOrigin["al-row"]; f.WithheldFor(other) != true {
		t.Error("allowlisted row relayed to unlisted peer")
	}
	// Dual keying: canonical AND wire name resolve to the same flags.
	for _, k := range []string{"peerA/alice/wire", "wire"} {
		if f := byOrigin[k]; f == nil || f.WithheldFor(dest) != true {
			t.Errorf("wire row key %q missing or not withheld", k)
		}
	}
	// #249: the collision key W resolves to the STRICTER restriction — the
	// admin's off on the lower-id row outranks the higher-id row's 'all',
	// for EVERY destination. Fails pre-fix: the merge ranked only
	// pending/disabled/enabled, so the two enabled rows tied and the later
	// (higher-id) row won — the vetoed name relayed on the stranger's
	// 'all'.
	if f := byOrigin["collide"]; f == nil {
		t.Fatal("collision key missing")
	} else if f.WithheldFor(dest) != true || f.WithheldFor(other) != true {
		t.Errorf("admin veto on the lower-id row was overridden (survivor vis %q): collision entry relayed", f.Vis)
	}
	// The veto row's own canonical key still resolves to itself.
	if f := byOrigin["veto-row"]; f == nil || f.WithheldFor(dest) != true {
		t.Error("veto row's canonical key missing or not withheld")
	}
	// A nil entry (frame raced materialization) relays.
	var none *store.FedRowAdmin
	if none.WithheldFor(dest) {
		t.Error("missing row must relay, not withhold")
	}
}

// #249: inside the enabled band the collision merge ranks fed_visibility
// — allowlist outranks all (fail-closed, matching fedBorrowVisible's
// default arm) — a disabled row outranks every enabled band, and rows
// FULLY tied keep the deterministic id-order fallback (the scan is
// ORDER BY m.id, so the HIGHER id wins an equality: an accepted residual
// for e.g. two allowlists with different peer sets — both candidates are
// equally restrictive, no veto is lost, only the peer-set pick is order).
func TestFedBorrowedAdminCollisionRankTiers(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	other := borrowPeer(t, d, "other")
	origin := borrowPeer(t, d, "origin")
	be, err := store.CreateBackend(d, store.PeerBackendURL(origin), store.PeerBackendURL(origin), "")
	if err != nil {
		t.Fatal(err)
	}
	newModel := func(name string) *store.Model {
		m, err := store.CreateModel(d, be.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	setWire := func(modelID int64, wire string) {
		t.Helper()
		if _, err := d.Exec(`UPDATE models SET fed_wire_name=? WHERE id=?`, wire, modelID); err != nil {
			t.Fatal(err)
		}
	}

	// Tier: an allowlist row (lower id, NO peers listed) collides with an
	// 'all' row (higher id) on the allowlist row's wire name. The stricter
	// restriction must win the key: withheld from every destination, not
	// relayed on the stranger's 'all'.
	alRow := newModel("tier-al")
	setFlags(t, d, alRow.ID, 1, store.FedVisAllowlist)
	setWire(alRow.ID, "tier-key")
	allRow := newModel("tier-key")
	setFlags(t, d, allRow.ID, 1, store.FedVisAll)

	// Band: a disabled row (lower id, 'all') collides with an enabled
	// allowlist row (higher id) that LISTS dest. Disabled outranks every
	// enabled band: the key stays withheld even for the listed peer.
	disRow := newModel("band-dis")
	setFlags(t, d, disRow.ID, 0, store.FedVisAll)
	setWire(disRow.ID, "band-key")
	listedRow := newModel("band-key")
	setFlags(t, d, listedRow.ID, 1, store.FedVisAllowlist)
	allowPeer(t, d, listedRow.ID, dest)

	// Fallback: two allowlist rows with DIFFERENT peer sets, fully tied on
	// rank. The higher id (later in the scan) must win deterministically —
	// the lower row's listing is the accepted residual, not a leak.
	lowRow := newModel("tie-low")
	setFlags(t, d, lowRow.ID, 1, store.FedVisAllowlist)
	allowPeer(t, d, lowRow.ID, dest)
	setWire(lowRow.ID, "tie-key")
	highRow := newModel("tie-key")
	setFlags(t, d, highRow.ID, 1, store.FedVisAllowlist)
	allowPeer(t, d, highRow.ID, other)

	snap, err := store.FedBorrowedAdmin(d)
	if err != nil {
		t.Fatal(err)
	}
	byOrigin := snap[origin]
	if byOrigin == nil {
		t.Fatalf("origin %d missing from snapshot: %v", origin, snap)
	}
	if f := byOrigin["tier-key"]; f == nil {
		t.Fatal("tier collision key missing")
	} else if f.WithheldFor(dest) != true || f.WithheldFor(other) != true {
		t.Errorf("allowlist tier must outrank 'all' (survivor vis %q): unlisted key relayed", f.Vis)
	}
	if f := byOrigin["band-key"]; f == nil {
		t.Fatal("band collision key missing")
	} else if f.WithheldFor(dest) != true {
		t.Error("disabled row must outrank the enabled allowlist row even for a listed peer")
	}
	if f := byOrigin["tie-key"]; f == nil {
		t.Fatal("tie collision key missing")
	} else {
		if f.WithheldFor(other) != false {
			t.Error("the higher-id row must win the full tie (its peer set decides)")
		}
		if f.WithheldFor(dest) != true {
			t.Error("the lower-id row's listing must NOT survive the full tie (accepted residual)")
		}
	}
}

// The group-member filter's preload must see borrowed allowlist rows too
// (memberVisible's allow map), not just the user-side arms.
func TestPeerSharedModelIDsBorrowedArm(t *testing.T) {
	d := borrowDB(t)
	dest := borrowPeer(t, d, "dest")
	origin := borrowPeer(t, d, "origin")
	m := borrowRow(t, d, store.PeerBackendURL(origin), "group-member")
	setFlags(t, d, m.ID, 1, "allowlist")
	allowPeer(t, d, m.ID, dest)
	set, err := store.PeerSharedModelIDs(d, dest)
	if err != nil {
		t.Fatal(err)
	}
	if !set[m.ID] {
		t.Errorf("borrowed allowlist row missing from PeerSharedModelIDs: %v", set)
	}
	other, err := store.PeerSharedModelIDs(d, origin)
	if err != nil {
		t.Fatal(err)
	}
	if other[m.ID] {
		t.Error("row shared to dest must not appear for another peer")
	}
}

func TestModelSyntheticRef(t *testing.T) {
	d := borrowDB(t)
	p := borrowPeer(t, d, "p")
	m := borrowRow(t, d, store.PeerBackendURL(p), "ref-row")
	ref, ok, err := store.ModelSyntheticRef(d, m.ID)
	if err != nil || !ok || ref.Kind != store.FedSchemePeer || ref.ConnID != 0 || ref.PeerID != p {
		t.Errorf("borrowed ref = %+v ok=%v err=%v", ref, ok, err)
	}
	local := borrowRow(t, d, "http://engine:8080", "ref-local")
	if _, ok, err := store.ModelSyntheticRef(d, local.ID); err != nil || ok {
		t.Errorf("local ref = ok=%v err=%v, want false/nil", ok, err)
	}
	if _, _, err := store.ModelSyntheticRef(d, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing model = %v, want ErrNotFound", err)
	}
}
