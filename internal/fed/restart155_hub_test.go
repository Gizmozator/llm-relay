// Ticket #155 — the HUB half of the restart gate. The fix (SyntheticStaleForRole)
// infers a first start's staleness from the persisted backends' base_url schemes.
// The spoke case is pinned by restart155_test.go; this file pins the HUB case,
// which is the box that matters most: a hub's legitimate forms (peer://<peer>,
// peer://p<link>) must match NEITHER arm of the hub stale check, or every hub
// restart purges and #155 does nothing where it counts.
//
// These run the ACTUAL Manager.Reload first-startup path (a NEW Manager on a DB
// that already holds the synthetic rows) — the store-level tests cannot see the
// gate, only Reload can. A bare DB is enough: usage_log.user_id has no FK, so no
// relay/proxy harness is needed to book a usage row.
package fed_test

import (
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// plant155Synthetic seeds a synthetic backend (baseURL) carrying one model and
// returns the model id. The backend name is derived from the base_url so two
// plants never collide on backends.name (UNIQUE); the model name is the caller's.
func plant155Synthetic(t *testing.T, d *sql.DB, baseURL, name string) int64 {
	t.Helper()
	be, err := store.EnsureSyntheticBackend(d, "seed "+baseURL, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, name+"-up", name)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// book155Usage records one usage row against modelID — the row #155 orphaned on
// every restart. user_id has no FK, so a bare DB needs no user row.
func book155Usage(t *testing.T, d *sql.DB, modelID int64) {
	t.Helper()
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: 1,
		ModelID: modelID, Endpoint: "chat", CostTotal: 1000,
	}); err != nil {
		t.Fatal(err)
	}
}

// restart155 simulates a process restart: a NEW fed.Manager on the same DB. Its
// roleKnown is false, so Reload takes the first-startup path — the exact path the
// #155 staleness gate lives on.
func restart155(t *testing.T, d *sql.DB) *fed.Manager {
	t.Helper()
	opts := quietOpts()
	mgr := fed.NewManager(d, &opts)
	t.Cleanup(mgr.Close)
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	return mgr
}

// assert155Resolves checks the usage row booked against modelID still resolves
// through the fairness ledger's INNER join (the pass #155 made blind).
func assert155Resolves(t *testing.T, d *sql.DB, modelID int64) {
	t.Helper()
	var resolves int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log u
		JOIN models m ON m.id=u.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE u.model_id=?`, modelID).Scan(&resolves); err != nil {
		t.Fatal(err)
	}
	if resolves != 1 {
		t.Fatalf("usage row resolves to %d live models, want 1 — orphaned (#155)", resolves)
	}
}

// TestHubRestartKeepsPeerRows is THE test of the ticket. A hub's legitimate
// backend for one of its spokes is a bare peer://<peerID>; a same-role restart
// must NOT purge it, or every hub restart orphans the usage rows of all
// hub-hosted spoke traffic. The hub stale check (hub://… OR peer://c…) must not
// match peer://<peerID>. Restore the old "purge on every first start" and this
// dies.
func TestHubRestartKeepsPeerRows(t *testing.T) {
	d := migratedDB(t)
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
	base := store.PeerBackendURL(7)
	modelID := plant155Synthetic(t, d, base, "hub/spoke-a/alpha")
	book155Usage(t, d, modelID)

	// --- the restart (#155): a NEW manager, role unchanged (hub) ---
	mgr := restart155(t, d)
	if mgr.Role() != store.FedRoleHub {
		t.Fatalf("role = %q, want hub", mgr.Role())
	}

	var modelID2 int64
	if err := d.QueryRow(`SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url=?`, base).Scan(&modelID2); err != nil {
		t.Fatalf("materialized model gone after the hub restart (%v) — the startup purge ran (#155)", err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the restart: %d → %d — usage rows orphaned (#155)", modelID, modelID2)
	}
	assert155Resolves(t, d, modelID)
}

// TestHubRestartKeepsLinkRows pins the OTHER legitimate hub form: a peering
// link's learned catalog lives on peer://p<link>. The hub stale check must not
// catch it — in particular the peer://c… arm must not be widened to peer://p….
// Widen the hub arm to also match peer://p% and this dies.
func TestHubRestartKeepsLinkRows(t *testing.T) {
	d := migratedDB(t)
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
	base := store.PeerBackendURLLink(3)
	modelID := plant155Synthetic(t, d, base, "partner/alpha")
	book155Usage(t, d, modelID)

	mgr := restart155(t, d)
	if mgr.Role() != store.FedRoleHub {
		t.Fatalf("role = %q, want hub", mgr.Role())
	}

	var modelID2 int64
	if err := d.QueryRow(`SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url=?`, base).Scan(&modelID2); err != nil {
		t.Fatalf("peering-link model gone after the hub restart (%v) — the startup purge ran (#155)", err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the restart: %d → %d — usage rows orphaned (#155)", modelID, modelID2)
	}
	assert155Resolves(t, d, modelID)
}

// TestHubRoleChangeWhileDownPurgesSpokeRows is the teardown half for the hub:
// a box that WAS a spoke (so it holds hub://c<conn> and peer://c<conn>.<peer>
// rows) and whose role changed to hub while the relay was down must purge those
// outgoing-role rows on the first start. The hub stale check matches both forms.
// Remove the first-start cleanup and this dies.
func TestHubRoleChangeWhileDownPurgesSpokeRows(t *testing.T) {
	d := migratedDB(t)
	// The relay was a spoke; these are the rows its dialers materialized.
	plant155Synthetic(t, d, store.HubBackendURL(1), "hubrow")
	plant155Synthetic(t, d, store.PeerBackendURLVia(1, 2), "peerrow")
	// The role changed to hub while the relay was down.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}

	restart155(t, d)

	for _, base := range []string{store.HubBackendURL(1), store.PeerBackendURLVia(1, 2)} {
		if n := countRows(d, `SELECT COUNT(*) FROM backends WHERE base_url=?`, base); n != 0 {
			t.Fatalf("%s survived the spoke→hub role change made while the relay was down — no first-start cleanup (#155)", base)
		}
	}
}

// TestSpokeRoleChangeWhileDownPurgesHubRows is the spoke mirror: a box that WAS
// a hub (so it holds bare peer://<peerID> and peer://p<link> rows) and whose
// role changed to spoke while the relay was down must purge those outgoing-role
// rows. The spoke stale check (peer://… AND NOT peer://c…) matches both. This
// also pins the test-5 analysis: a spoke can NEVER legitimately hold a peering
// link (peering is hub-only), so peer://p<link> under role=spoke is a hub
// leftover and the arm is correct to flag it. Remove the first-start cleanup and
// this dies.
func TestSpokeRoleChangeWhileDownPurgesHubRows(t *testing.T) {
	d := migratedDB(t)
	// The relay was a hub; these are the rows its channels materialized.
	plant155Synthetic(t, d, store.PeerBackendURL(7), "barepeer")
	plant155Synthetic(t, d, store.PeerBackendURLLink(3), "linkpeer")
	// The role changed to spoke while the relay was down.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}

	restart155(t, d)

	for _, base := range []string{store.PeerBackendURL(7), store.PeerBackendURLLink(3)} {
		if n := countRows(d, `SELECT COUNT(*) FROM backends WHERE base_url=?`, base); n != 0 {
			t.Fatalf("%s survived the hub→spoke role change made while the relay was down — no first-start cleanup (#155)", base)
		}
	}
}

// TestSpokeRestartKeepsRelayedRows pins the spoke's legitimate relayed form:
// peer://c<conn>.<peer> (another spoke's catalog relayed via this hub
// connection). A same-role restart must NOT purge it — the spoke stale check's
// `NOT LIKE 'peer://c%'` exclusion is what keeps it. Remove that exclusion and
// the spoke check flags peer://c… as stale and this dies.
func TestSpokeRestartKeepsRelayedRows(t *testing.T) {
	d := migratedDB(t)
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	base := store.PeerBackendURLVia(1, 2)
	modelID := plant155Synthetic(t, d, base, "spoke-b/alpha")
	book155Usage(t, d, modelID)

	mgr := restart155(t, d)
	if mgr.Role() != store.FedRoleSpoke {
		t.Fatalf("role = %q, want spoke", mgr.Role())
	}

	var modelID2 int64
	if err := d.QueryRow(`SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url=?`, base).Scan(&modelID2); err != nil {
		t.Fatalf("relayed model gone after the spoke restart (%v) — the startup purge ran (#155)", err)
	}
	if modelID2 != modelID {
		t.Fatalf("model id changed across the restart: %d → %d — usage rows orphaned (#155)", modelID, modelID2)
	}
	assert155Resolves(t, d, modelID)
}
