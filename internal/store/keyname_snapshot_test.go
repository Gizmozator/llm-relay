// Store-level tests for the key-name snapshot on usage_log (migration 0041,
// tickets #152 and #153): a usage row names its key from its own copy of the
// name, so removing the key row — by purge or by account deletion — can no
// longer rewrite billing history.
package store_test

import (
	"context"
	"database/sql"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// openSnapshotDB: a migrated database plus one user with one key.
func openSnapshotDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// keyBuckets returns the by-key buckets of one filter as label → requests.
func keyBuckets(t *testing.T, d *sql.DB, f *store.UsageFilter) map[string]int64 {
	t.Helper()
	_, groups, _, err := store.SummarizeUsage(context.Background(), d, f, "key")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, g := range groups {
		out[g.Key] = g.Requests
	}
	return out
}

// #152 — the recorder inserts asynchronously: the proxy authenticated the
// request while the key existed, and the row can land after the key row is
// already gone (measured 268 orphans in 300 races during the #148 review).
// The name is snapshotted on the event at record time, so the outcome no longer
// depends on which side won the write lock: BOTH the row that landed before the
// delete and the late one that landed after it still name the key.
func TestUsageKeyNameSurvivesKeyPurge(t *testing.T) {
	d := openSnapshotDB(t, "purge.db")
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateKey(d, alice.ID, "laptop", "h1", "sk-1")
	if err != nil {
		t.Fatal(err)
	}
	// The event the recorder built when the request authenticated: it carries
	// the name the key had at that moment.
	ev := func(ts string) *store.UsageEvent {
		return &store.UsageEvent{TS: ts, UserID: alice.ID, KeyID: key.ID, KeyName: "laptop",
			Endpoint: "chat", ModelRequ: "m1", Prompt: 1, CostTotal: 1, Status: 200}
	}
	if err := store.InsertUsage(d, ev("2026-12-01T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	// The purge wins: the key row is gone while a stream is still running…
	if _, err := d.Exec(`DELETE FROM api_keys WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	// …and the recorder's row lands behind it. The event still carries the name.
	if err := store.InsertUsage(d, ev("2026-12-01T10:00:30Z")); err != nil {
		t.Fatal(err)
	}

	total, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("detail = %d/%d, want 2/2", total, len(rows))
	}
	for _, r := range rows {
		if r.KeyName != "laptop" {
			t.Errorf("row %s key_name = %q, want laptop (the name must not depend on the key row)", r.TS, r.KeyName)
		}
		if !r.KeyLocal {
			t.Errorf("row %s key_local = false, want true (it did reference a local key)", r.TS)
		}
	}
	// The by-key rollup agrees with the row list, in both scopes: no bucket
	// collapses to "(deleted key)".
	for name, f := range map[string]*store.UsageFilter{
		"admin":  {AllUsers: true},
		"scoped": {UserID: alice.ID},
	} {
		if got := keyBuckets(t, d, f); len(got) != 1 || got["laptop"] != 2 {
			t.Errorf("%s by-key buckets = %v, want one laptop bucket of 2", name, got)
		}
	}
}

// #153 — DeleteUser removes the account's key rows with no usage guard, so the
// join used to blank the key name across the account's whole history. Every
// past row must keep its name; the account itself still reads as a deleted
// user (that part is unchanged).
func TestUsageKeyNameSurvivesUserDelete(t *testing.T) {
	d := openSnapshotDB(t, "deluser.db")
	alice, err := store.CreateUser(d, "alice", "", "hash-a", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash-b", "user")
	if err != nil {
		t.Fatal(err)
	}
	laptop, err := store.CreateKey(d, alice.ID, "laptop", "h1", "sk-1")
	if err != nil {
		t.Fatal(err)
	}
	phone, err := store.CreateKey(d, alice.ID, "phone", "h2", "sk-2")
	if err != nil {
		t.Fatal(err)
	}
	work, err := store.CreateKey(d, bob.ID, "work", "h3", "sk-3")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(ts string, uid, keyID int64, keyName string) {
		err := store.InsertUsage(d, &store.UsageEvent{TS: ts, UserID: uid, KeyID: keyID, KeyName: keyName,
			Endpoint: "chat", ModelRequ: "m1", Prompt: 1, CostTotal: 1, Status: 200})
		if err != nil {
			t.Fatal(err)
		}
	}
	seed("2026-12-01T10:00:00Z", alice.ID, laptop.ID, "laptop")
	seed("2026-12-01T10:01:00Z", alice.ID, laptop.ID, "laptop")
	seed("2026-12-01T10:02:00Z", alice.ID, phone.ID, "phone")
	seed("2026-12-01T10:03:00Z", bob.ID, work.ID, "work")

	if err := store.DeleteUser(d, alice.ID); err != nil {
		t.Fatal(err)
	}
	// The keys really are gone — this test pins the names surviving the delete,
	// not a delete that quietly kept the rows.
	var keys int
	if err := d.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE user_id=?`, alice.ID).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != 0 {
		t.Fatalf("alice still has %d key rows, want 0 (DeleteUser must still delete them)", keys)
	}

	total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(rows) != 4 {
		t.Fatalf("requests = %d/%d, want 4/4 (the ledger survives the account delete)", total, len(rows))
	}
	want := map[string]int64{"laptop": 2, "phone": 1, "work": 1}
	got := map[string]int64{}
	for _, r := range rows {
		got[r.KeyName]++
		if r.KeyName == "" {
			t.Errorf("row %s lost its key name (username %q)", r.TS, r.Username)
		}
	}
	for name, n := range want {
		if got[name] != n {
			t.Errorf("rows naming key %q = %d, want %d (all: %v)", name, got[name], n, got)
		}
	}
	// The by-key rollup agrees with the row list, and the account itself still
	// buckets as a deleted user (unchanged behaviour).
	if buckets := keyBuckets(t, d, &store.UsageFilter{AllUsers: true}); len(buckets) != 3 ||
		buckets["laptop"] != 2 || buckets["phone"] != 1 || buckets["work"] != 1 {
		t.Errorf("admin by-key buckets = %v, want laptop 2 / phone 1 / work 1", buckets)
	}
	_, userGroups, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, "user")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range userGroups {
		if g.Key == "(deleted user)" && g.Requests == 3 {
			found = true
		}
	}
	if !found {
		t.Errorf("by-user buckets = %v, want a (deleted user) bucket of 3", userGroups)
	}
}

// "(deleted key)" is not retired by this change: a row that carries a local key
// id and no name of its own is exactly what it always meant — the key is gone
// and nothing recorded what it was called. That is every row written before
// 0041 (the backfill can only name rows whose key row still exists — see
// TestMigrate0041KeyNamesSurvive in the db package for that half), and any row
// whose key was already gone when it was recorded.
func TestUsageDeletedKeyMarkerStillRenders(t *testing.T) {
	d := openSnapshotDB(t, "marker.db")
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// A row naming a key id that has no api_keys row and carries no name: the
	// shape a pre-0041 orphan has after the upgrade.
	if err := store.InsertUsage(d, &store.UsageEvent{TS: "2026-12-01T10:00:00Z", UserID: alice.ID,
		KeyID: 4242, Endpoint: "chat", ModelRequ: "m1", Prompt: 1, CostTotal: 1, Status: 200}); err != nil {
		t.Fatal(err)
	}
	_, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("detail rows = %d, want 1", len(rows))
	}
	if rows[0].KeyName != "" || !rows[0].KeyLocal {
		t.Errorf("row = key %q local=%v, want empty name + key_local (the deleted-key signal)",
			rows[0].KeyName, rows[0].KeyLocal)
	}
	if got := keyBuckets(t, d, &store.UsageFilter{AllUsers: true}); got["(deleted key)"] != 1 {
		t.Errorf("by-key buckets = %v, want one (deleted key) bucket", got)
	}
}

// The snapshot is a snapshot, not a live reference: renaming a key does not
// rewrite the rows it already billed (each row keeps the name it was metered
// under), and a row whose key still exists must never fall back to the join.
func TestUsageKeyNameIsSnapshotNotJoin(t *testing.T) {
	d := openSnapshotDB(t, "rename.db")
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateKey(d, alice.ID, "laptop", "h1", "sk-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{TS: "2026-12-01T10:00:00Z", UserID: alice.ID,
		KeyID: key.ID, KeyName: "laptop", Endpoint: "chat", ModelRequ: "m1",
		Prompt: 1, CostTotal: 1, Status: 200}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE api_keys SET name='workstation' WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	_, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("detail rows = %d, want 1", len(rows))
	}
	if rows[0].KeyName != "laptop" {
		t.Errorf("key_name = %q, want the recorded name laptop (the row must not track the key row)", rows[0].KeyName)
	}
	if got := keyBuckets(t, d, &store.UsageFilter{AllUsers: true}); got["laptop"] != 1 {
		t.Errorf("by-key buckets = %v, want the recorded name", got)
	}
}

// A synthetic federation row is federation traffic whatever its name column
// says. proxy.record refuses to snapshot a name for the synthetic key
// (k.ID != 0), and the readers must ignore one that arrives anyway: a name on
// api_key_id 0 would beat the "federation · <peer>" marker in the rollup and
// turn the History badge into plain text (the #152 review finding, pinned here
// at the read boundary as well as at the writer).
func TestUsageSyntheticRowIgnoresAnyKeyName(t *testing.T) {
	d := openSnapshotDB(t, "synthetic.db")
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{TS: "2026-12-01T10:00:00Z", UserID: alice.ID,
		KeyID: 0, KeyName: "stolen-name", FedDirection: "consumed", FedPeerID: &peer.ID,
		Endpoint: "chat", ModelRequ: "m1", Prompt: 1, CostTotal: 1, Status: 200}); err != nil {
		t.Fatal(err)
	}
	_, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("detail rows = %d, want 1", len(rows))
	}
	if rows[0].KeyName != "" {
		t.Errorf("synthetic row reports key_name %q, want empty (the marker, not a key)", rows[0].KeyName)
	}
	if rows[0].KeyLocal {
		t.Error("synthetic row reports key_local=true, want false")
	}
	got := keyBuckets(t, d, &store.UsageFilter{AllUsers: true})
	if got["federation · "+peer.Name] != 1 {
		t.Errorf("admin by-key buckets = %v, want the 'federation · %s' marker", got, peer.Name)
	}
	if _, named := got["stolen-name"]; named {
		t.Errorf("admin by-key buckets = %v, a stray name on a synthetic row must not become the bucket", got)
	}
	if _, bare := got["federation"]; bare {
		t.Errorf("admin by-key buckets = %v, the peer suffix must survive (admin scope names the host)", got)
	}
	// Personal scope has its own by-key expression (keyGroupExprScoped): it
	// must ignore a stray name too, and it must use the BARE marker, because a
	// transit row's fed_peer_id can name a peer the caller does not own.
	// Without this assertion the scoped twin is unpinned (#152 final review).
	scoped := keyBuckets(t, d, &store.UsageFilter{UserID: alice.ID})
	if scoped["federation"] != 1 {
		t.Errorf("scoped by-key buckets = %v, want the bare 'federation' marker", scoped)
	}
	if _, named := scoped["stolen-name"]; named {
		t.Errorf("scoped by-key buckets = %v, a stray name on a synthetic row must not become the bucket", scoped)
	}
	for name := range scoped {
		if name != "federation" {
			t.Errorf("scoped by-key buckets = %v, want exactly one bare marker bucket", scoped)
		}
	}
}
