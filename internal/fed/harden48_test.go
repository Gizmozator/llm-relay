// Scan-2 hardening (#34): a failed slug refresh must fail the dial attempt
// exactly like the slug read below it already did (#39) — the old log-only
// path published the channel under a stale (or empty) namespace.
package fed_test

import (
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

func TestDialerFailsAttemptOnSlugRefreshError(t *testing.T) {
	stub, url := newStubHub(t)
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: url.URL, HubToken: "fed-tok", HubPin: pinOf(url),
	}); err != nil {
		t.Fatal(err)
	}
	mgr := fed.NewManager(d, &fed.Options{
		Log:        log.New(io.Discard, "", 0),
		BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	})
	defer mgr.Close()
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	// First dial lands cleanly (the baseline the trigger then breaks).
	recv(t, stub.hellos, "first hello")
	kick := recv(t, stub.kick, "kick channel")
	baseDeadline := time.Now().Add(fedWaitTimeout)
	for connected, _, _ := mgr.SpokeStatus(); !connected; {
		if time.Now().After(baseDeadline) {
			t.Fatal("baseline channel never came up")
		}
		time.Sleep(20 * time.Millisecond)
		connected, _, _ = mgr.SpokeStatus()
	}
	// Force EnsureConnectionSlugs to need an UPDATE (clear the slug), then
	// make every UPDATE on the table fail: the refresh errors while all
	// reads (the row read below it, the handshake) still succeed.
	if _, err := d.Exec(`UPDATE hub_connections SET slug=''`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER blk_upd BEFORE UPDATE ON hub_connections
		BEGIN SELECT RAISE(ABORT, 'test: updates blocked'); END`); err != nil {
		t.Fatal(err)
	}
	close(kick) // redial into the blocked refresh
	recv(t, stub.hellos, "second hello")
	deadline := time.Now().Add(2 * time.Second)
	for connected, _, _ := mgr.SpokeStatus(); connected; {
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
		connected, _, _ = mgr.SpokeStatus()
	}
	if connected, _, _ := mgr.SpokeStatus(); connected {
		t.Fatal("spoke channel stayed up despite the failed slug refresh")
	}
	time.Sleep(400 * time.Millisecond) // several more backoff cycles
	if connected, _, _ := mgr.SpokeStatus(); connected {
		t.Fatal("a later redial published the channel under a stale slug")
	}
	// Lift the block: the next redial re-derives the slug and comes up.
	if _, err := d.Exec(`DROP TRIGGER blk_upd`); err != nil {
		t.Fatal(err)
	}
	upDeadline := time.Now().Add(fedWaitTimeout)
	for connected, _, _ := mgr.SpokeStatus(); !connected; {
		if time.Now().After(upDeadline) {
			t.Fatal("channel never came up after the block was lifted")
		}
		time.Sleep(20 * time.Millisecond)
		connected, _, _ = mgr.SpokeStatus()
	}
}
