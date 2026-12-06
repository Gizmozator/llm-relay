// Store-level tests for the My keys list (#148): revoked keys sort last, every
// row carries the hard-delete verdict (has_usage), and PurgeKey removes a key
// row only while usage_log no longer names it — the guard that keeps a key that
// served from blanking its own name in the billing history.
package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func keysDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func serveOnce(t *testing.T, d *sql.DB, user, key int64) {
	t.Helper()
	err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-12-01T10:00:00Z", UserID: user, KeyID: key,
		Endpoint: "chat", ModelRequ: "m1", Prompt: 3, CostTotal: 1, Status: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
}

// keyRows projects a ListKeys result to "name revoked=… usage=…" so a failure
// prints the whole verdict of every row, not just a count.
func keyRows(keys []store.APIKey) []string {
	out := []string{}
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s revoked=%v usage=%v", k.Name, k.RevokedAt != nil, k.HasUsage))
	}
	return out
}

func TestListKeysRevokedLast(t *testing.T) {
	d := keysDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"one", "two", "three"} {
		if _, err := store.CreateKey(d, alice.ID, n, "h-"+n, "sk-"+n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.CreateKey(d, bob.ID, "bobs", "h-b", "sk-b"); err != nil {
		t.Fatal(err)
	}
	// Revoke the FIRST and the LAST of alice's keys: the revoked pair must
	// keep their own creation order (one before three) and both must drop
	// below the still-live "two".
	keys, err := store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]int64{}
	for _, k := range keys {
		byName[k.Name] = k.ID
	}
	if err := store.RevokeKey(d, byName["three"], alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeKey(d, byName["one"], alice.ID); err != nil {
		t.Fatal(err)
	}

	keys, err = store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"two revoked=false usage=false", "one revoked=true usage=false",
		"three revoked=true usage=false"}
	if got := keyRows(keys); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	// The verdict rides the same query: the key that served is the one the
	// purge will refuse.
	serveOnce(t, d, alice.ID, byName["two"])
	keys, err = store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"two revoked=false usage=true", "one revoked=true usage=false",
		"three revoked=true usage=false"}
	if got := keyRows(keys); !slices.Equal(got, want) {
		t.Fatalf("has_usage = %v, want %v", got, want)
	}
}

func TestPurgeKeyDeletesUnused(t *testing.T) {
	d := keysDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	live, err := store.CreateKey(d, alice.ID, "live", "h-live", "sk-live")
	if err != nil {
		t.Fatal(err)
	}
	retired, err := store.CreateKey(d, alice.ID, "retired", "h-ret", "sk-ret")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeKey(d, retired.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// A revoked key that never served: gone.
	if err := store.PurgeKey(d, retired.ID, alice.ID); err != nil {
		t.Fatalf("purge unused: %v", err)
	}
	keys, err := store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Name != "live" {
		t.Fatalf("after purge = %+v, want only live", keys)
	}
	// Gone means gone: the secret no longer resolves either.
	if _, _, err := store.KeyByHash(d, "h-ret"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("purged key still resolves: %v", err)
	}
	// Purging twice is a plain not-found, not a second delete or an error.
	if err := store.PurgeKey(d, retired.ID, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("double purge = %v, want ErrNotFound", err)
	}
	// A live key that never served is the caller's to remove too — the page
	// only offers the button on revoked rows, the store does not add a rule
	// the ticket did not ask for.
	if err := store.PurgeKey(d, live.ID, alice.ID); err != nil {
		t.Fatalf("purge live unused: %v", err)
	}
	keys, err = store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("after purge = %+v, want empty", keys)
	}
}

func TestPurgeKeyRefusesKeyThatServed(t *testing.T) {
	d := keysDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateKey(d, alice.ID, "laptop", "h-lap", "sk-lap")
	if err != nil {
		t.Fatal(err)
	}
	serveOnce(t, d, alice.ID, k.ID)
	if err := store.RevokeKey(d, k.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	if err := store.PurgeKey(d, k.ID, alice.ID); !errors.Is(err, store.ErrKeyHasUsage) {
		t.Fatalf("purge served key = %v, want ErrKeyHasUsage", err)
	}
	keys, err := store.ListKeys(d, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || !keys[0].HasUsage {
		t.Fatalf("served key changed state: %+v", keys)
	}
	// The usage filter (#44) must still resolve the key the refusal protected.
	ok, err := store.KeyBelongsToUser(d, k.ID, alice.ID)
	if err != nil || !ok {
		t.Fatalf("refused key no longer filterable: ok=%v err=%v", ok, err)
	}

	// Once the usage rows are gone (a retention pass, the only way a key
	// stops being named), the same purge succeeds — the guard tracks the
	// ledger, not a stamp on the key row.
	if _, err := d.Exec(`DELETE FROM usage_log WHERE api_key_id=?`, k.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeKey(d, k.ID, alice.ID); err != nil {
		t.Fatalf("purge after usage went away: %v", err)
	}
}

func TestPurgeKeyForeignAndUnknown(t *testing.T) {
	d := keysDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	clean, err := store.CreateKey(d, alice.ID, "clean", "h-clean", "sk-clean")
	if err != nil {
		t.Fatal(err)
	}
	served, err := store.CreateKey(d, alice.ID, "served", "h-served", "sk-served")
	if err != nil {
		t.Fatal(err)
	}
	serveOnce(t, d, alice.ID, served.ID)

	// A foreign id is a not-found, never a "has usage": bob must not learn
	// anything about alice's rows, not even whether they served.
	if err := store.PurgeKey(d, served.ID, bob.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign served key = %v, want ErrNotFound", err)
	}
	if err := store.PurgeKey(d, clean.ID, bob.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign clean key = %v, want ErrNotFound", err)
	}
	if err := store.PurgeKey(d, 9999, alice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id = %v, want ErrNotFound", err)
	}
	for _, id := range []int64{clean.ID, served.ID} {
		if _, err := store.KeyByID(d, id); err != nil {
			t.Fatalf("alice's key %d was touched by a foreign purge: %v", id, err)
		}
	}
}

// The synthetic federation key (api_key_id 0) has no api_keys row; a row
// carrying it must not make every real key undeletable through a sloppy
// EXISTS.
func TestPurgeKeyIgnoresFederationUsage(t *testing.T) {
	d := keysDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateKey(d, alice.ID, "laptop", "h-lap", "sk-lap")
	if err != nil {
		t.Fatal(err)
	}
	serveOnce(t, d, alice.ID, 0)
	if err := store.PurgeKey(d, k.ID, alice.ID); err != nil {
		t.Fatalf("purge with only federation usage: %v", err)
	}
}
