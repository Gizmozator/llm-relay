// Store-level tests for the by-key usage filter (ticket #44): UsageFilter
// .KeyID narrows every aggregation and the row feeds to one key, composes
// with the user scope, and keeps the no-local-key semantics — rows with
// api_key_id 0 (the synthetic federation key) stay visible with no key
// filter and are excluded the moment a specific key is picked.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestUsageKeyIDFilter(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/keyfilter.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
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
	// nameOf mirrors what a recorder write does: the name comes from the key
	// row in hand at record time and is then frozen on the usage row (0041).
	nameOf := func(id int64) string {
		var n string
		_ = d.QueryRow(`SELECT name FROM api_keys WHERE id=?`, id).Scan(&n)
		return n
	}
	seed := func(user, key int64, model string, prompt int64) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: "2026-11-21T12:00:00Z", UserID: user, KeyID: key, KeyName: nameOf(key),
			Endpoint: "chat", ModelRequ: model, Prompt: prompt, CostTotal: prompt, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	seed(alice.ID, laptop.ID, "m1", 10)
	seed(alice.ID, laptop.ID, "m1", 7)
	seed(alice.ID, phone.ID, "m2", 1)
	seed(alice.ID, 0, "m1", 2) // no local key: federation row
	seed(bob.ID, work.ID, "m1", 4)

	// SummarizeUsage totals: the KeyID narrows the scoped user's rows.
	totals, _, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{UserID: alice.ID}, "day")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Requests != 4 || totals.Prompt != 20 {
		t.Fatalf("alice unfiltered = %+v, want 4 reqs / 20 prompt (incl. the fed row)", totals)
	}
	totals, _, _, err = store.SummarizeUsage(context.Background(), d, &store.UsageFilter{UserID: alice.ID, KeyID: laptop.ID}, "day")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Requests != 2 || totals.Prompt != 17 {
		t.Errorf("alice key=laptop = %+v, want 2 reqs / 17 prompt", totals)
	}
	// A foreign key under a user scope matches nothing (the API rejects the
	// combination earlier; the store just composes the AND).
	totals, _, _, err = store.SummarizeUsage(context.Background(), d, &store.UsageFilter{UserID: alice.ID, KeyID: work.ID}, "day")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Requests != 0 {
		t.Errorf("alice key=bob's = %+v, want empty", totals)
	}
	// AllUsers + KeyID = the admin cross-user key filter.
	totals, _, _, err = store.SummarizeUsage(context.Background(), d, &store.UsageFilter{AllUsers: true, KeyID: work.ID}, "day")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Requests != 1 {
		t.Errorf("all-users key=work = %+v, want 1 req", totals)
	}

	// The row feeds share the semantics: unfiltered keeps the no-local-key
	// row, a picked key excludes it.
	_, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: alice.ID}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("requests unfiltered = %d, want 4", len(rows))
	}
	var fedSeen bool
	for _, r := range rows {
		if !r.KeyLocal {
			fedSeen = true
		}
	}
	if !fedSeen {
		t.Error("no-local-key row missing from the unfiltered feed")
	}
	total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: alice.ID, KeyID: laptop.ID}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("requests key=laptop = %d/%d, want 2/2", total, len(rows))
	}
	for _, r := range rows {
		if r.KeyName != "laptop" {
			t.Errorf("row carries key %q, want laptop", r.KeyName)
		}
	}

	// UsageDetail narrows identically (the Usage page's recent-requests
	// table reads this one).
	total, rows, err = store.UsageDetail(context.Background(), d, &store.UsageFilter{UserID: alice.ID, KeyID: phone.ID}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ModelRequ == nil || *rows[0].ModelRequ != "m2" {
		t.Errorf("detail key=phone = %+v, want the single m2 row", rows)
	}
}

// KeyBelongsToUser is the ownership gate the API routes lean on (#44): own
// key yes (revoked included — its rows stay filterable), foreign key no,
// unknown id no.
func TestKeyBelongsToUser(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/keyowner.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	k, err := store.CreateKey(d, alice.ID, "laptop", "h", "sk-1")
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := store.CreateKey(d, alice.ID, "old", "h2", "sk-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeKey(d, revoked.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	ok, err := store.KeyBelongsToUser(d, k.ID, alice.ID)
	if err != nil || !ok {
		t.Errorf("own key = %v/%v, want true", ok, err)
	}
	ok, err = store.KeyBelongsToUser(d, revoked.ID, alice.ID)
	if err != nil || !ok {
		t.Errorf("revoked own key = %v/%v, want true (its usage rows stay filterable)", ok, err)
	}
	ok, err = store.KeyBelongsToUser(d, k.ID, bob.ID)
	if err != nil || ok {
		t.Errorf("foreign key = %v/%v, want false", ok, err)
	}
	ok, err = store.KeyBelongsToUser(d, 999_999, alice.ID)
	if err != nil || ok {
		t.Errorf("unknown key = %v/%v, want false", ok, err)
	}
}
