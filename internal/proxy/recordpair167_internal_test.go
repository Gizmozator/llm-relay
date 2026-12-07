// Ticket #167, the hub mirror half: record() submits the primary (consumed)
// event and the credit mirror as ONE pair, so the recorder writes both legs
// in a single transaction. The pin: a failed primary leg must not leave the
// stamped credit leg behind — the old two-Submit shape let the mirror survive
// a failed primary, and busyBuckets (fed_credit = 0 only) then read the
// request as zero busy windows.
package proxy

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/pricing"
	"llm-relay/internal/store"
	"llm-relay/internal/usage"
)

func TestRecordSubmitsMirrorPairAtomically(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "recordpair.db"))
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
	be, err := store.CreateBackend(d, "spoke-a-gpu", "http://spoke:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mdl, err := store.CreateModel(d, be.ID, "up", "fed-model")
	if err != nil {
		t.Fatal(err)
	}
	// The primary leg (consumed) fails at the insert seam.
	if _, err := d.Exec(`CREATE TRIGGER fail_primary BEFORE INSERT ON usage_log
		WHEN NEW.fed_direction = 'consumed'
		BEGIN SELECT RAISE(ABORT, 'injected primary failure (#167 test)'); END`); err != nil {
		t.Fatal(err)
	}

	h := &Handler{DB: d, Rec: usage.NewRecorder(d)}
	h.Rec.Start()
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.RemoteAddr = "192.0.2.10:5678"
	p := peer.ID
	h.record(true, time.Now(), consumer, key, r, EpChat, "", mdl, be, "fed-model",
		pricing.Tokens{Prompt: 5, Completion: 2}, pricing.Costs{}, false, false, 200, "",
		&fedAttrib{direction: FedConsumed, peerID: &p,
			mirror: &fedMirror{hostPeer: peer.ID, originPeer: 0, consumer: "alice"}})
	h.Rec.Close(2 * time.Second)

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("record left %d rows after the primary leg failed, want 0 — the mirror pair "+
			"was not submitted atomically and a stamped credit leg survived without its "+
			"primary (#167)", n)
	}
}
