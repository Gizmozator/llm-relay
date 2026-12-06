// The recorder is the writer that snapshots the key name onto the row (#152):
// it is asynchronous, so the key row can already be gone by the time its event
// is written — the name must come from the event, not from the database.
package usage

import (
	"context"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestRecorderWritesKeyNameSnapshot(t *testing.T) {
	path := t.TempDir() + "/keyname.db"
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateKey(d, alice.ID, "laptop", "h1", "sk-1")
	if err != nil {
		t.Fatal(err)
	}

	r := NewRecorder(d)
	r.Start()
	ts := time.Now().UTC().Format(time.RFC3339)
	for i := 0; i < 5; i++ {
		r.Submit(&store.UsageEvent{TS: ts, UserID: alice.ID, KeyID: key.ID, KeyName: key.Name,
			Endpoint: "chat", ModelRequ: "m1", Prompt: 1, CostTotal: 1, Status: 200})
	}
	// The delete wins the race: the key row is gone while the events are still
	// queued (this is what a key purge or an account delete does to a request
	// that authenticated before it). The recorder's own key touch fails for the
	// same reason — best-effort, logged, not this test's concern.
	if _, err := d.Exec(`DELETE FROM api_keys WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	r.Close(10 * time.Second)

	_, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("detail rows = %d, want 5 (the drain must have landed them)", len(rows))
	}
	for _, row := range rows {
		if row.KeyName != "laptop" {
			t.Errorf("row %s key_name = %q, want laptop — the name must ride on the event, "+
				"not be read back from a key row that may already be gone (#152)", row.TS, row.KeyName)
		}
	}
}
