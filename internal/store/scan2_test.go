// Regression tests for the scan-2 Go fix batch (store): the USER_BACKENDS_MAX
// cap enforced inside the INSERT (#18).
package store_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"llm-relay/internal/store"
)

// [18] The cap must be enforced by the INSERT itself: a separate
// CountBackendsByOwner + create is a TOCTOU — the API's create limiter is
// a token bucket that admits bursts, so concurrent POSTs all read "one
// below the cap" and every one of them inserts.
func TestCreateBackendWithOwnerCappedAtomic(t *testing.T) {
	d := migratedDB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBackendWithOwnerCapped(d, "b1", "http://b1", "", alice.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBackendWithOwnerCapped(d, "b2", "http://b2", "", alice.ID, 1); !errors.Is(err, store.ErrCapFull) {
		t.Fatalf("over-cap create = %v, want ErrCapFull", err)
	}
	// limit <= 0 = uncapped.
	if _, err := store.CreateBackendWithOwnerCapped(d, "b3", "http://b3", "", alice.ID, 0); err != nil {
		t.Fatalf("uncapped create = %v", err)
	}

	// The race itself: fresh user, cap 1, eight concurrent creates —
	// exactly one may land.
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var ok int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := store.CreateBackendWithOwnerCapped(
				d, fmt.Sprintf("r%d", i), fmt.Sprintf("http://r%d", i), "", bob.ID, 1); err == nil {
				atomic.AddInt64(&ok, 1)
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("concurrent capped creates: %d succeeded, want exactly 1", ok)
	}
	n, err := store.CountBackendsByOwner(d, bob.ID)
	if err != nil || n != 1 {
		t.Fatalf("backends after race = %d (err %v), want 1", n, err)
	}
}
