// Ticket #217 Part 2 — the role door: PutFederationSettings refuses a
// transition to spoke (any from-role) while any local (federated=0) group
// holds a non-local member. Refuse, never clear or mutate: the error names
// every offending group and member; federated=1 groups are exempt (frames
// govern them); only the DESTINATION role matters. The non-local predicate
// is the ONE definition both doors share (store.localGroupNonLocalHoldings)
// — pinned across both here by the peer://garbage fixture, where the SQL
// LIKE pair and Go's ParseSynthetic disagree and both halves must still
// answer non-local.
package store_test

import (
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// TestPutFederationSettingsNonLocalRefusal is #217 Part 2's fail-first
// fixture: on main the switch to spoke SUCCEEDS — the settings block is
// written, the primary connection upserted, and the local group keeping a
// borrowed member is never mentioned. After the fix the switch is
// REFUSED: ErrFedConfig naming every offending group and member, with the
// stored settings and the connection list untouched (the check lives
// inside the settings tx — a refused switch cannot half-write).
func TestPutFederationSettingsNonLocalRefusal(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	// Hub-era data: the group was legal when built (federated members are
	// legitimate pool members on a hub), and nothing re-validates it.
	own, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	borrowed, err := store.CreateModel(d, sb.ID, "up-2", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "hubpool", own.ID, borrowed.ID)

	err = store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example", HubToken: "fed-x",
	})
	if err == nil {
		f, _ := store.GetFederationSettings(d)
		n, _ := store.HubConnectionCount(d)
		t.Fatalf("switch to spoke SUCCEEDED with a local group holding a borrowed member: %+v, %d connections — want refusal", f, n)
	}
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("switch to spoke = %v, want ErrFedConfig", err)
	}
	if !strings.Contains(err.Error(), "hubpool") || !strings.Contains(err.Error(), "borrowed") {
		t.Errorf("refusal = %q, want the offending group and member named", err.Error())
	}
	// Refuse, never mutate: the settings block and the connection list
	// are exactly as they were before the refused PUT.
	if f, _ := store.GetFederationSettings(d); f.Role != store.FedRoleStandalone || f.HubURL != "" {
		t.Errorf("settings after refusal = %+v, want untouched standalone/empty", f)
	}
	if n, _ := store.HubConnectionCount(d); n != 0 {
		t.Errorf("connections after refusal = %d, want 0 — the dial triple must not half-write", n)
	}
}

// TestPutFederationSettingsNonLocalFederatedExempt: the same switch with
// ONLY federated=1 groups holding non-local members is ALLOWED — the
// frame path materializes/prunes those groups on role change
// (migration 0012's machinery); they are not the operator's local
// configuration. A clean local group alongside changes nothing.
func TestPutFederationSettingsNonLocalFederatedExempt(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	fedBorrow, err := store.CreateModel(d, sb.ID, "up-m", "mat-b")
	if err != nil {
		t.Fatal(err)
	}
	insertFederatedGroup(t, d, "matpool", fedBorrow.ID)
	own, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "localpool", own.ID)

	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example", HubToken: "fed-x",
	}); err != nil {
		t.Fatalf("switch to spoke with only federated=1 holders = %v, want allowed", err)
	}
	if f, _ := store.GetFederationSettings(d); f.Role != store.FedRoleSpoke {
		t.Errorf("readback = %+v, want spoke", f)
	}
}

// TestPutFederationSettingsNonLocalDestinationRole: the rule is uniform on
// the DESTINATION role — only "to spoke" is refused. With the very same
// illegal local group in place, standalone→hub and hub→standalone both
// pass: those transitions leave local groups perfectly legal, and
// refusing there would protect nothing.
func TestPutFederationSettingsNonLocalDestinationRole(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	own, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	borrowed, err := store.CreateModel(d, sb.ID, "up-2", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "hubpool", own.ID, borrowed.ID)

	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: "hub", FedName: "Test Federation",
	}); err != nil {
		t.Fatalf("standalone→hub with a local holder = %v, want allowed (destination rule)", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleStandalone,
	}); err != nil {
		t.Fatalf("hub→standalone with a local holder = %v, want allowed (destination rule)", err)
	}
}

// TestNonLocalDefinitionOneAcrossDoorAndFold pins the single definition:
// a hand-made peer://garbage backend — synthetic to the SQL LIKE pair the
// publish fold's WHERE asks, LOCAL to Go's ParseSynthetic the membership
// join guard uses (#201 documented this disagreement on the write side) —
// is non-local for BOTH #217 doors: the publish fold holds the group AND
// the role switch is refused. A definition split (one door asking the Go
// question, the other the SQL question) flips exactly one half here, so
// this fixture is the disagreement's catcher.
func TestNonLocalDefinitionOneAcrossDoorAndFold(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	// CreateBackend does no scheme validation, so a malformed synthetic
	// URL is representable — the exact shape the two definitions diverge on.
	junk, err := store.CreateBackend(d, "weird", "peer://garbage", "")
	if err != nil {
		t.Fatal(err)
	}
	own, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, own.ID)
	garbage, err := store.CreateModel(d, junk.ID, "up-2", "garbage-member")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, garbage.ID)
	gid := newGroup(t, d, "grouppool", own.ID, garbage.ID)

	// The fold side: held whole, reported.
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name == "grouppool" {
			t.Fatalf("grouppool published (%+v), want the whole group held", m)
		}
	}
	if !hasStr(rep.Problems, "grouppool") || !hasStr(rep.Problems, "garbage-member") {
		t.Fatalf("problems = %v, want a line naming grouppool and garbage-member", rep.Problems)
	}
	if st := rep.Groups[gid]; st.Published {
		t.Errorf("grouppool verdict = %+v, want held", st)
	}
	// The door side: refused by the SAME definition.
	err = store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example", HubToken: "fed-x",
	})
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("switch to spoke = %v, want refusal under the shared definition", err)
	}
	if !strings.Contains(err.Error(), "grouppool") || !strings.Contains(err.Error(), "garbage-member") {
		t.Errorf("refusal = %q, want the offending group and member named", err.Error())
	}
}

// TestPutFederationSettingsNonLocalRefusalCoversDisabledGroups pins the
// door's population: EVERY local group, enabled or not. The publish
// report's enabled-only scope is a reporting-surface choice (a disabled
// group publishes nothing, so there is nothing to report); the door
// judges membership legality itself — the #24 join guard polices
// membership writes with no enabled qualifier, and a disabled holder is
// one UpdateGroup away from being a published lie.
func TestPutFederationSettingsNonLocalRefusalCoversDisabledGroups(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	own, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	borrowed, err := store.CreateModel(d, sb.ID, "up-2", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	gid := newGroup(t, d, "dormant", own.ID, borrowed.ID)
	if _, err := store.UpdateGroup(d, gid, nil, ptr(false), nil); err != nil {
		t.Fatal(err)
	}

	err = store.PutFederationSettings(d, store.FederationSettings{
		Role: "spoke", HubURL: "https://hub.example", HubToken: "fed-x",
	})
	if !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("switch to spoke with a DISABLED holder = %v, want refusal (the door judges membership legality, enabled or not)", err)
	}
	if !strings.Contains(err.Error(), "dormant") || !strings.Contains(err.Error(), "borrowed") {
		t.Errorf("refusal = %q, want the disabled group and its member named", err.Error())
	}
}
