// Ticket #213: PeerLinkByID re-stated the SELECT that peerLinkByIDQ already
// owned. Both readers must run one text — and answer identically.
package store

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestPeerLinkByIDQueryIsShared pins #213: the "one link row by id" SELECT
// exists exactly once in peering.go. Two copies is how the write paths and the
// read handlers drift apart — the divergence scanPeerLink was introduced to
// prevent (#136) — and a grep is the only thing that notices a re-duplication.
func TestPeerLinkByIDQueryIsShared(t *testing.T) {
	src, err := os.ReadFile("peering.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	const from = `FROM peering_links p WHERE p.id=?`
	if n := strings.Count(s, from); n != 1 {
		t.Errorf("the link-by-id SELECT appears %d times in peering.go, want 1 — both readers must use the "+
			"shared peerLinkByIDSQL, or a change to one silently leaves the other behind", n)
	}
	for _, fn := range []string{"peerLinkByIDQ", "PeerLinkByID"} {
		i := strings.Index(s, "func "+fn+"(")
		if i < 0 {
			t.Fatalf("func %s not found", fn)
		}
		body := s[i:]
		if end := strings.Index(body, "\n}\n"); end > 0 {
			body = body[:end]
		}
		if !strings.Contains(body, "peerLinkByIDSQL") {
			t.Errorf("%s does not run the shared peerLinkByIDSQL", fn)
		}
	}
}

// The shared text must not change the answer either: the tx-shaped helper and
// the ctx-aware read return the same row for the same id, and a missing id is
// still ErrNotFound on both.
func TestPeerLinkByIDReadsMatch(t *testing.T) {
	d, _ := fedPerf192Open(t)
	// Peering links require the hub role (CreatePeerLink's own guard).
	if err := PutFederationSettings(d, FederationSettings{Role: FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := CreatePeerLink(d, "partner-lab", "https://relay-b.example", "hp-tok1", PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	viaTx, err := peerLinkByIDQ(d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	viaCtx, err := PeerLinkByID(context.Background(), d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(viaTx, viaCtx) {
		t.Errorf("the two readers disagree: tx-shaped %+v, ctx-aware %+v", viaTx, viaCtx)
	}
	if _, err := peerLinkByIDQ(d, link.ID+999); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing link through the tx-shaped reader = %v, want ErrNotFound", err)
	}
	if _, err := PeerLinkByID(context.Background(), d, link.ID+999); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing link through the ctx-aware reader = %v, want ErrNotFound", err)
	}
}
