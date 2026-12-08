// #205: the peering serve gate runs on the REQUEST's context, and a
// cancellation must not arrive as a policy answer.
//
// fedShareVisible's contract is that a non-nil err is a DB failure and NOT
// "not shared" — handle() answers 500 for an error and reserves the 403 for a
// real denial. Once the gate reads on the request ctx (store.
// PeerLinkSharesModel, #205), a peer that hangs up mid-request lands in that
// error arm: correct, because there is nobody left to deny, and it is what
// releases the pooled connection instead of finishing a verdict nobody will
// act on. The failure mode this pins is the quiet one — a gate that swallowed
// the cancellation into (false, nil) would answer a disconnect as
// "model is not shared with this peer", the same envelope the operator's own
// revocation produces.
//
// Fail-first: drop the ctx at the proxy call site (pass context.Background()
// into store.PeerLinkSharesModel) and the cancelled case below answers
// (true, nil) — the gate reads a verdict for a caller that is already gone.
package proxy

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestFedShareVisibleLinkGateRunsOnTheCallersContext(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/sharegate205.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "hp-partnertoken", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	const url = "http://engine.example:8080"
	be, err := store.CreateBackend(d, "engine-a", url, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "alpha", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID}, nil); err != nil {
		t.Fatal(err)
	}
	mem := store.GroupMember{Model: &store.Model{ID: m.ID}, Backend: &store.Backend{BaseURL: url}}
	fs := &FedServe{FedDirection: FedConsumed, LinkID: link.ID, LocalOnly: true}

	// Control: the link really is shared the model, so the cancelled case
	// cannot pass by falling back on a denial that would have been true anyway.
	if ok, err := fedShareVisible(context.Background(), d, mem, fs); err != nil || !ok {
		t.Fatalf("control (live ctx) = %v/%v, want true/nil", ok, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, err := fedShareVisible(ctx, d, mem, fs)
	// errors.Is reaches through fedShareVisible's wrap: the caller branches on
	// "is this an error at all" (500, not 403), and a caller that wants to
	// tell "the reader left" from "the DB is broken" still can.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: err = %v, want context.Canceled through the wrap (#205)", err)
	}
	if ok {
		t.Error("cancelled ctx reported the model visible: the gate read a verdict for a " +
			"caller that is already gone (#205)")
	}
}

// TestServeGateCallSitesPassTheRequestContext is the source pin. Behaviour
// cannot catch a detached ctx: nothing in a test cancels a query that is not
// threaded, so a call site that went back to context.Background() would keep
// the signature honest and the bug alive. #187's answer to that was to pin the
// text of the call — the ctx that reaches the gate must be the request's, all
// the way from handle() down to the store read.
func TestServeGateCallSitesPassTheRequestContext(t *testing.T) {
	cases := []struct {
		file string
		call string
		want string
		min  int
	}{
		// The handler hands over r.Context() (the request's own ctx, already
		// carrying the fed identity handle() stamped).
		{"proxy.go", "fedShareVisible(", "r.Context()", 2},
		// The gate forwards ITS ctx — the one it was handed, not a fresh one.
		{"fedserving.go", "store.PeerLinkSharesModel(", "ctx", 1},
	}
	for _, c := range cases {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatalf("read %s: %v", c.file, err)
		}
		src := string(b)
		got := 0
		for i, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "func ") {
				continue // a definition, not a call
			}
			at := strings.Index(line, c.call)
			if at < 0 {
				continue
			}
			got++
			if arg := firstArgAt(line, at+len(c.call)); arg != c.want {
				t.Errorf("%s:%d calls %s with %q as its context — a detached ctx here leaves "+
					"the gate's query holding a pooled connection after the peer hangs up (#205)",
					c.file, i+1, c.call, arg)
			}
		}
		if got < c.min {
			t.Errorf("%s: found %d call(s) to %s, want at least %d — the scan is broken, not "+
				"the code (#205)", c.file, got, c.call, c.min)
		}
	}
}

// firstArgAt returns the first argument of the call whose "(" ends at index
// open: everything up to the first "," at depth 1, so r.Context() is reported
// whole and not cut at its own paren.
func firstArgAt(text string, open int) string {
	depth := 1
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(text[open:i])
			}
		case ',':
			if depth == 1 {
				return strings.TrimSpace(text[open:i])
			}
		}
	}
	return strings.TrimSpace(text[open:])
}
