// keyBucket matrix (ticket #34 review): the bucket follows the federation
// identity ONLY when handle() would actually run that identity (the shared
// fedIdentityActive predicate — one copy, so the call sites cannot drift),
// and a fed-marked frame that forgot to stamp its connection-derived id
// degrades LOUDLY to the shared key bucket instead of silently collapsing
// tenants into it.
package proxy

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestKeyBucketMatrix(t *testing.T) {
	key := &store.APIKey{ID: 0, Name: "federation"}
	user := &store.User{ID: 5, Username: "owner"}

	// The shared predicate: complete identity only (User AND Key non-nil).
	if fedIdentityActive(nil) || fedIdentityActive(&FedServe{User: user}) ||
		fedIdentityActive(&FedServe{Key: key}) {
		t.Error("fedIdentityActive true for an incomplete identity")
	}
	full := &FedServe{User: user, Key: key, FedDirection: FedConsumed, OriginPeer: 7}
	if !fedIdentityActive(full) {
		t.Fatal("fedIdentityActive false for a complete identity")
	}

	cases := []struct {
		name string
		fs   *FedServe
		want string
	}{
		{"hub arm: per peer", full, "p:7"},
		{"spoke arm: per connection",
			&FedServe{User: user, Key: key, FedDirection: FedServed, FedConnID: 3}, "c:3"},
		// Incomplete identity: handle() would NOT use the tunnel identity,
		// so the bucket must follow the resolved key — the predicate keeps
		// the two call sites in lockstep.
		{"identity without Key falls back to the key bucket",
			&FedServe{User: user, FedDirection: FedConsumed, OriginPeer: 7}, "k:0"},
		{"no fed identity: local traffic", nil, "k:0"},
	}
	for _, tc := range cases {
		if got := keyBucket(tc.fs, key); got != tc.want {
			t.Errorf("%s: keyBucket = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := keyBucket(nil, &store.APIKey{ID: 42}); got != "k:42" {
		t.Errorf("local key bucket = %q, want k:42", got)
	}
}

func TestKeyBucketLoudFallback(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	key := &store.APIKey{ID: 0}
	user := &store.User{ID: 5, Username: "owner"}

	// FedConsumed with no origin peer: shared bucket, but the warning names
	// the arm and the missing stamp.
	if got := keyBucket(&FedServe{User: user, Key: key, FedDirection: FedConsumed}, key); got != "k:0" {
		t.Fatalf("unstamped consumed bucket = %q, want k:0", got)
	}
	if !strings.Contains(buf.String(), "consumed-direction") ||
		!strings.Contains(buf.String(), "no origin peer") {
		t.Errorf("consumed fallback not logged loudly: %q", buf.String())
	}
	buf.Reset()

	// FedServed with no hub-connection id: same treatment.
	fs := &FedServe{User: user, Key: key, FedDirection: FedServed, FedUser: "hubname"}
	if got := keyBucket(fs, key); got != "k:0" {
		t.Fatalf("unstamped served bucket = %q, want k:0", got)
	}
	if !strings.Contains(buf.String(), "served-direction") ||
		!strings.Contains(buf.String(), "no hub-connection id") {
		t.Errorf("served fallback not logged loudly: %q", buf.String())
	}
	buf.Reset()

	// A complete identity with an unknown/missing direction: also a stamping
	// failure, also loud.
	fs = &FedServe{User: user, Key: key}
	if got := keyBucket(fs, key); got != "k:0" {
		t.Fatalf("unknown-direction bucket = %q, want k:0", got)
	}
	if !strings.Contains(buf.String(), "unknown direction") {
		t.Errorf("unknown direction not logged loudly: %q", buf.String())
	}
	buf.Reset()

	// The healthy arms (and plain local traffic) stay silent — the warning
	// is an invariant break, not routine noise.
	keyBucket(&FedServe{User: user, Key: key, FedDirection: FedConsumed, OriginPeer: 1}, key)
	keyBucket(&FedServe{User: user, Key: key, FedDirection: FedServed, FedConnID: 1}, key)
	keyBucket(nil, &store.APIKey{ID: 42})
	if buf.String() != "" {
		t.Errorf("healthy paths logged: %q", buf.String())
	}
}
