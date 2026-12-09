// Internal (package fed) regression tests for #236: the four conn-scoped
// materializer mutators — connPeerOnline, connPeerLinkOnline, connOffline,
// connOnline — wrote backends.enabled rows WITHOUT the materializer mutex,
// while their siblings setPeerOnline (#37) and linkOffline (#138) take it
// and hubFrame/linkFrame hold it across materialize + the trailing
// SetBackendEnabled(true). The dialer goroutine's death path
// (dialer.go's connOnline / deferred connOffline) therefore runs
// concurrently with a pump goroutine's locked enable on the SAME rows: a
// channel dying mid-materialize can persist enabled=1 with the channel down
// (UI lies; routing selects dead tunnels), or a reconnect's enable can be
// overwritten by the dying attempt's late disable (rows offline while the
// channel is up).
//
// Shape mirrors #138's accepted pin (scan3_materialize_internal_test.go):
// the test stands in for a stalled frame applier by holding m.mu, fires the
// mutator, and asserts it CANNOT run while the lock is held — then releases
// the lock and asserts the flip actually landed (a mutator that took the
// lock but wrote the wrong row would pass the first half and die here).
// Pre-fix every case completes inside the hold (RED); post-fix each blocks
// until release (GREEN). The bounded wait is the #138 idiom verbatim: its
// only timing sensitivity is a scheduler-starved pre-fix run masking the
// defect (a false GREEN, never a false RED), and `make ci` races this
// package on top.
package fed

import (
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// mustBackendEnabled reads backends.enabled for one synthetic URL.
func mustBackendEnabled(t *testing.T, d *sql.DB, url string) int {
	t.Helper()
	var enabled int
	if err := d.QueryRow(`SELECT enabled FROM backends WHERE base_url=?`, url).
		Scan(&enabled); err != nil {
		t.Fatalf("backend %s not materialized by the seed frame: %v", url, err)
	}
	return enabled
}

func TestConnStateMutatorsTakeMaterializerLock(t *testing.T) {
	const (
		connID = 7
		peerID = 42
		linkID = 5
	)
	cases := []struct {
		name  string
		seed  int64 // catalog frame origin whose row the wrapper flips
		url   string
		setup func(t *testing.T, m *materializer, d *sql.DB) // pre-state tweak
		want  int
	}{
		{
			name: "connOffline", seed: 0,
			url:  store.HubBackendURL(connID),
			want: 0,
		},
		{
			name: "connOnline", seed: 0,
			url: store.HubBackendURL(connID),
			setup: func(t *testing.T, m *materializer, d *sql.DB) {
				t.Helper()
				if err := store.SetConnSyntheticBackendsEnabled(d, connID, false); err != nil {
					t.Fatalf("pre-disable the seed row: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "connPeerOnline_off", seed: peerID,
			url:  store.PeerBackendURLVia(connID, peerID),
			want: 0,
		},
		{
			name: "connPeerLinkOnline_off", seed: -linkID,
			url:  store.PeerBackendURLViaLink(connID, linkID),
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := scanDB(t)
			var logs []string
			m := &materializer{db: d, logf: capturingLogf(&logs)}

			// Seed: one frame materializes the target row, enabled=1.
			m.hubFrame(connID, "hub7", &Catalog{Origin: tc.seed, Models: []CatalogModel{
				{Name: "m1", UpstreamModel: "u1", Owner: "alice"},
			}})
			if got := mustBackendEnabled(t, d, tc.url); got != 1 {
				t.Fatalf("seed left %s enabled=%d, want 1 (logs: %v)", tc.url, got, logs)
			}
			if tc.setup != nil {
				tc.setup(t, m, d)
				if got := mustBackendEnabled(t, d, tc.url); got == 1 {
					t.Fatalf("setup left %s enabled=1, want the opposite", tc.url)
				}
			}

			// The pin: the test holds the materializer lock — the exact
			// state a pump stalled inside hubFrame/linkFrame leaves the
			// serialization point in. The mutator must NOT be able to
			// write enabled while it is held.
			m.mu.Lock()
			done := make(chan struct{})
			go func() {
				defer close(done)
				switch tc.name {
				case "connOffline":
					m.connOffline(connID)
				case "connOnline":
					m.connOnline(connID)
				case "connPeerOnline_off":
					m.connPeerOnline(connID, peerID, false)
				case "connPeerLinkOnline_off":
					m.connPeerLinkOnline(connID, linkID, false)
				}
			}()
			select {
			case <-done:
				m.mu.Unlock()
				t.Fatalf("%s ran WITHOUT the materializer lock — it interleaves with a frame applier's trailing re-enable (the #37/#138 rule)", tc.name)
			case <-time.After(150 * time.Millisecond):
			}
			m.mu.Unlock()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s never ran after the lock was released", tc.name)
			}

			// The flip landed, serialized after the release.
			if got := mustBackendEnabled(t, d, tc.url); got != tc.want {
				t.Errorf("%s left %s enabled=%d, want %d (logs: %v)", tc.name, tc.url, got, tc.want, logs)
			}
		})
	}
}
