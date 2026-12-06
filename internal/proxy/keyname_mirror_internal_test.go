// The hub's double-entry mirror (#152): the mirrored served row credits the
// hosting peer's owner with the primary row's counts, and it must NOT inherit
// the consumer's key identity. Since the name is snapshotted per row (0041), a
// copied name would both mislabel the credit row and put one account's key name
// on another account's ledger.
package proxy

import (
	"path/filepath"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestFedMirrorRowCarriesNoKeyName(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	host, err := store.CreateUser(d, "host", "", "h-host", "user")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := store.CreateUser(d, "alice", "", "h-alice", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateKey(d, consumer.ID, "laptop", "h-key", "sk-key")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", host.ID)
	if err != nil {
		t.Fatal(err)
	}

	h := &Handler{DB: d}
	ev := &store.UsageEvent{TS: "2026-12-01T10:00:00Z", UserID: consumer.ID,
		KeyID: key.ID, KeyName: key.Name, Endpoint: "chat", Prompt: 1, Status: 200}
	mir := h.fedMirrorRow(&fedMirror{hostPeer: peer.ID, originPeer: 0, consumer: consumer.Username}, ev)
	if mir == nil {
		t.Fatal("mirror row is nil, want the credited served row")
	}
	if mir.KeyID != 0 {
		t.Errorf("mirror key id = %d, want 0 (the synthetic federation key)", mir.KeyID)
	}
	if mir.KeyName != "" {
		t.Errorf("mirror key name = %q, want empty — the consumer's key name must not ride onto "+
			"the host's credit row (#152)", mir.KeyName)
	}
	if mir.UserID != host.ID || mir.FedDirection != FedServed {
		t.Errorf("mirror = user %d dir %q, want the host's served row", mir.UserID, mir.FedDirection)
	}
	// The primary keeps its own name (the mirror is a copy, not a move).
	if ev.KeyName != "laptop" {
		t.Errorf("primary key name = %q, want laptop", ev.KeyName)
	}
}
