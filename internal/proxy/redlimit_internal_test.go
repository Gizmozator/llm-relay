// Internal tests for the red gate's concurrency contract (ticket #26
// review): the caches must never do DB work under the gate mutex, and
// concurrent misses for one user must collapse into ONE ledger walk —
// N simultaneous requests from a red user may not stampede N heavy
// FedUserTotals query families onto the 4-conn pool.
package proxy

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestRedVerdictSingleflight(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/sf.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutFedRedLimitConfig(d, store.FedRedLimitConfig{
		Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: u.ID, ModelID: 1,
		Endpoint: "chat", FedDirection: "consumed", CostTotal: 5_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	user, err := store.UserByID(d, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	h := New(d, nil, false) // the recorder is not on the redCheck path

	// The probe turns the runner's ledger walk into a stall it holds the
	// singleflight slot inside: the first caller announces itself and
	// waits for release. Every other goroutine has already arrived at
	// redCheck by then, so with dedupe intact they all park on the
	// runner's channel and exactly ONE real check ever runs. With dedupe
	// broken every goroutine runs its own check → calls == N.
	const n = 16
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	redCheckProbe = func() {
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
	}
	defer func() { redCheckProbe = nil }()

	var wg sync.WaitGroup
	arrived := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			arrived <- struct{}{}
			retry, blocked := h.redCheck(user)
			if !blocked || retry <= 0 {
				t.Errorf("red user not blocked (retry=%v)", retry)
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-arrived
	}
	<-started // the runner is inside the walk, holding the slot
	close(release)
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("ledger walks = %d, want 1 (stampede: per-user dedupe broken)", got)
	}
	// The published verdict is shared: a later request reads the cache
	// (no new walk) and still sees the block.
	if _, blocked := h.redCheck(user); !blocked {
		t.Fatal("cached verdict must still block")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cached read ran a second walk (calls=%d)", got)
	}
}
