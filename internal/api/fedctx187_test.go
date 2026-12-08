// #187, handler side (3): every federation read these handlers run must be
// handed r.Context().
//
// The store-side runtime pin proves a read honours the ctx it is GIVEN; it
// cannot see what the handler hands it. The cancelled-request pins cannot
// tell one detached call site from none either: AdminFedStats runs a dozen
// reads, so eleven honest ones still stop the payload and a single
// context.Background() hiding among them passes them — it proves "not every
// read is detached", not "each read is request-bound".
//
// The only thing that catches it is reading the source: every one of these
// calls must name r.Context() as its first argument. And every store call in
// these files is classified — a ctx-aware read, or a call that is not a
// federation read a reader waits on (a write, a pure helper, or a read in a
// store file this ticket does not own, each with its reason). A store call
// that is in neither list fails here, so the claim cannot rot by addition,
// and a listed name that is no longer called fails too, so the lists cannot
// rot by subtraction.
package api_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// fedCtxReads are the store reads these handlers wait on. Each must be called
// with r.Context() — not context.Background(), not context.TODO(), not a ctx
// built for shape.
var fedCtxReads = []string{
	"FedLedger", "FedPeerTotals", "FedOwnUsageHub", "FedOwnUsageSpoke",
	"FedServerOwnedUsageHub", "FedServerOwnedUsageSpoke", "FedUserSpend",
	"FedServedBySource", "FedConsumedSlice", "FedPerf",
	"ListHubConnections", "HubConnectionByID", "GetHubFedName",
	"ListPeerLinks", "PeerLinkByID", "PeerLinkShare", "PeerLinkShareCandidates",
	"PeerLinkSharedRows",
}

// fedOtherCalls classifies every other store call in these files: it is not
// a federation read a reader waits on, so it takes no ctx. Each reason is a
// claim — "outside this ticket's file set" is a to-do with a name, not a
// permanent no.
var fedOtherCalls = map[string]string{
	// writes: the mutation side of the admin API (#76 covers usage writes).
	"CreateHubConnection":   "write",
	"UpdateHubConnection":   "write",
	"DeleteHubConnection":   "write",
	"CreatePeer":            "write",
	"DeletePeer":            "write",
	"SetPeerEnabled":        "write",
	"RotatePeer":            "write",
	"CreatePeerLink":        "write",
	"UpdatePeerLink":        "write",
	"DeletePeerLink":        "write",
	"RotatePeerLinkToken":   "write",
	"SetPeerLinkSharePatch": "write",
	"PutFederationSettings": "write",
	"SpokePublishReport":    "write",
	// pure: no query at all.
	"FedPerfLatencyStats": "pure helper",
	"PeerLinkSlug":        "pure helper",
	"ISOWeekStart":        "pure helper",
	// reads in store files this ticket does not own (federation.go, peers.go,
	// settings). Single-row or small-list reads, so none of them is the
	// multi-second aggregate that starves the pool — converting them is the
	// next ticket, not a silent hole.
	"GetFederationSettings": "single-row settings read in internal/store/federation.go — outside this ticket's file set",
	"GetSetting":            "generic settings read — not a federation read",
	"ListPeers":             "spoke list read in internal/store/peers.go — outside this ticket's file set",
	"ListPeersByOwner":      "spoke list read in internal/store/peers.go — outside this ticket's file set",
	"PeerByID":              "spoke row read in internal/store/peers.go — outside this ticket's file set",
	"GetPeerByKeyHash":      "spoke handshake read in internal/store/peers.go — outside this ticket's file set",
}

// fedHandlerFiles are the files this pin sweeps: the federation stats, perf
// and peering handlers.
var fedHandlerFiles = []string{"federation.go", "fedperf.go", "peering.go"}

var storeCallRe = regexp.MustCompile(`store\.([A-Za-z0-9_]+)\(`)

func TestFederationHandlersReadOnTheRequestContext(t *testing.T) {
	ctxReads := map[string]bool{}
	for _, n := range fedCtxReads {
		ctxReads[n] = true
	}
	called := map[string]bool{}

	for _, file := range fedHandlerFiles {
		file := file
		t.Run(file, func(t *testing.T) {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			text := string(src)
			for _, m := range storeCallRe.FindAllStringSubmatchIndex(text, -1) {
				fn := text[m[2]:m[3]]
				called[fn] = true
				// The first argument: everything after "(" up to the first
				// "," or ")" at depth 0 (r.Context() has its own parens).
				arg, ok := firstArg(text, m[1])
				if !ok {
					continue
				}
				switch {
				case ctxReads[fn]:
					if arg != "r.Context()" {
						t.Errorf("%s:%d calls store.%s with %q as its context, not r.Context(): a "+
							"detached ctx compiles, looks converted and cancels nothing, and the "+
							"cancelled-request pins cannot see one among a handler's other reads (#187)",
							file, lineOf(text, m[0]), fn, arg)
					}
				case fedOtherCalls[fn] != "":
					// classified, nothing to check
				default:
					t.Errorf("%s:%d calls store.%s, which this pin has not classified — it is either a "+
						"federation read a reader waits on (give it a ctx in the store and add it to "+
						"fedCtxReads) or it is not (name it in fedOtherCalls with a reason) (#187)",
						file, lineOf(text, m[0]), fn)
				}
			}
		})
	}
	for _, n := range fedCtxReads {
		if !called[n] {
			t.Errorf("fedCtxReads lists %s but no handler calls it any more — the list is stale (#187)", n)
		}
	}
	for n := range fedOtherCalls {
		if !called[n] {
			t.Errorf("fedOtherCalls lists %s but no handler calls it any more — the list is stale (#187)", n)
		}
	}
}

// firstArg returns the first argument of a call whose "(" ends at index
// open, trimmed, and false when the call has no arguments. Depth starts at
// one: the call's own paren is the boundary, so a nested r.Context() does not
// end the argument.
func firstArg(text string, open int) (string, bool) {
	depth := 1
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				s := strings.TrimSpace(text[open:i])
				return s, s != ""
			}
		case ',':
			if depth == 1 {
				return strings.TrimSpace(text[open:i]), true
			}
		}
	}
	return "", false
}

// lineOf counts the line a byte offset falls on (1-based).
func lineOf(text string, off int) int {
	return 1 + strings.Count(text[:off], "\n")
}
