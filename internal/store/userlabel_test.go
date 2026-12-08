// Store-level tests for the ONE user-label vocabulary of usage rows (#150):
// every non-user ledger identity in usage_log.user_id must read by its real
// name wherever a usage view names its user, and "(deleted user)" must stay
// reserved for a user_id ≥ 1 whose users row is gone.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// fedIdentities is the seeded set behind every label test: one hub connection
// (named by the hub), one peering link, and one real local account.
type fedIdentities struct {
	connID int64
	linkID int64
	userID int64
}

// labelSeed creates the identities the labels resolve against and one usage
// row per identity the user_id column can hold:
//
//	alice (real account, 2 rows) · a deleted account (two dangling ids ≥ 1)
//	0 (this box serving the federation) · -1 (the plain Federation account)
//	-1-conn (one federation) · -1e9-link (one peering partner) · NULL
//
// It returns the want-map every view must produce: label → request count.
func labelSeed(t *testing.T, d *sql.DB) fedIdentities {
	t.Helper()
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Order matters: the settings PUT clears the hub dial list (a hub does
	// not dial), so the connection has to be created after it.
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "relay-a",
	}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "partner-lab", "https://relay-b.example", "hp-partnertoken", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.CreateHubConnection(d, "backup", "https://hub-b.example.fi", "fed-t", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetHubConnectionName(d, conn.ID, "Big Hub"); err != nil {
		t.Fatal(err)
	}
	insert := func(userID int64, connID, linkID *int64) {
		t.Helper()
		ev := store.UsageEvent{
			TS: "2026-11-21T12:00:00Z", Endpoint: "chat", UserID: userID,
			Prompt: 10, CostTotal: 5, Status: 200,
			FedConnID: connID, FedLinkID: linkID,
		}
		if err := store.InsertUsage(d, &ev); err != nil {
			t.Fatal(err)
		}
	}
	cid, lid := conn.ID, link.ID
	insert(alice.ID, nil, nil)
	insert(alice.ID, nil, nil)
	insert(4242, nil, nil) // dangling: a genuinely deleted account
	insert(4343, nil, nil) // dangling: a second one — same label, one bucket
	insert(0, &cid, nil)
	insert(store.FedVirtualUserID, nil, nil)
	insert(store.FedConnVirtualID(conn.ID), &cid, nil)
	insert(store.PeerLinkVirtualID(link.ID), nil, &lid)
	// A NULL user_id (the shape fedstats treats as box-level traffic too)
	// must not 500 the grouped query, and lands on the spoke identity.
	if _, err := d.Exec(`INSERT INTO usage_log(ts, user_id, endpoint, prompt_tokens, cost_total, status_code)
		VALUES('2026-11-21T12:00:00Z', NULL, 'chat', 10, 5, 200)`); err != nil {
		t.Fatal(err)
	}
	return fedIdentities{connID: conn.ID, linkID: link.ID, userID: alice.ID}
}

// wantLabels is what every view that names a usage row's user must say.
func wantLabels() map[string]int64 {
	return map[string]int64{
		"alice":                2,
		store.DeletedUserLabel: 2, // and only the two dangling ids ≥ 1
		store.SpokeFedUser:     2, // user_id 0 and the NULL row
		"Federation":           1, // -1
		"Federation - Big Hub": 1, // -1-conn, named by the hub's own name
		"Peer: partner-lab":    1, // -1e9-link, named by the link
	}
}

// The labeler itself: each band resolves through the ledger's own helpers, and
// a name the tables do not have falls back to the id-shaped "hub N"/"link N".
func TestUserLabelerBands(t *testing.T) {
	d := migratedDB(t)
	id := labelSeed(t, d)
	l := store.NewUserLabeler(context.Background(), d)
	cases := []struct {
		userID   int64
		username string
		want     string
	}{
		{id.userID, "alice", "alice"},
		{4242, "", store.DeletedUserLabel},
		{store.SpokeFedUserID, "", store.SpokeFedUser},
		{store.FedVirtualUserID, "", "Federation"},
		{store.FedConnVirtualID(id.connID), "", "Federation - Big Hub"},
		{store.FedConnVirtualID(99), "", "Federation - hub 99"},
		{store.PeerLinkVirtualID(id.linkID), "", "Peer: partner-lab"},
		{store.PeerLinkVirtualID(99), "", "Peer: link 99"},
	}
	for _, c := range cases {
		if got := l.Label(c.userID, c.username); got != c.want {
			t.Errorf("Label(%d, %q) = %q, want %q", c.userID, c.username, got, c.want)
		}
	}
	// The band inverses must round-trip, or the labeler names the wrong hub.
	if store.FedConnVirtualConnID(store.FedConnVirtualID(id.connID)) != id.connID {
		t.Error("FedConnVirtualConnID is not the inverse of FedConnVirtualID")
	}
	if store.PeerLinkVirtualLinkID(store.PeerLinkVirtualID(id.linkID)) != id.linkID {
		t.Error("PeerLinkVirtualLinkID is not the inverse of PeerLinkVirtualID")
	}
	// A real id never falls through to a federation label, and a non-user id
	// never borrows the username of the row it was scanned with.
	if got := l.Label(1, "bob"); got != "bob" {
		t.Errorf("real id with a name = %q, want bob", got)
	}
	if got := l.Label(store.FedVirtualUserID, "someone"); got != "Federation" {
		t.Errorf("virtual id must not take a passed-through username, got %q", got)
	}
}

// The by-user breakdown (the ticket's "Breakdown by user"): every identity
// reads by name, and the deleted bucket holds only genuine deletions.
func TestSummarizeUsageUserLabels(t *testing.T) {
	d := migratedDB(t)
	labelSeed(t, d)

	totals, groups, truncated, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Error("truncated on a six-bucket query")
	}
	want := wantLabels()
	if totals.Requests != 9 {
		t.Errorf("totals = %d requests, want 9", totals.Requests)
	}
	got := map[string]int64{}
	for _, g := range groups {
		got[g.Key] = g.Requests
		if g.Label != g.Key {
			t.Errorf("bucket %q: label %q must equal the key", g.Key, g.Label)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("user buckets = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("user bucket %q = %d, want %d (buckets: %v)", k, got[k], w, got)
		}
	}
	// Buckets come back sorted by label, like every other dimension.
	for i := 1; i < len(groups); i++ {
		if groups[i-1].Key > groups[i].Key {
			t.Errorf("buckets not sorted by label: %q before %q", groups[i-1].Key, groups[i].Key)
		}
	}
	// The aggregates survive the Go-side fold: 9 rows × 10 prompt tokens.
	if totals.Prompt != 90 || totals.CostMicro != 45 {
		t.Errorf("totals = prompt %d cost %d, want 90/45", totals.Prompt, totals.CostMicro)
	}
}

// The regression the ticket is about: a genuinely deleted account must NOT
// start reading as a federation identity, and the federation identities must
// not read as a deletion.
func TestSummarizeUsageDeletedUserStaysDeleted(t *testing.T) {
	d := migratedDB(t)
	if _, err := store.CreateUser(d, "ghost", "", "hash", "user"); err != nil {
		t.Fatal(err)
	}
	ghost, _, err := store.UserByName(d, "ghost")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM users WHERE id=?`, ghost.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-11-21T12:00:00Z", Endpoint: "chat", UserID: ghost.ID,
		Prompt: 1, CostTotal: 1, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	_, groups, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Key != store.DeletedUserLabel {
		t.Fatalf("deleted account buckets = %+v, want one %q", groups, store.DeletedUserLabel)
	}
}

// A personal (scoped) by-user summary keeps working exactly as before: the
// caller's own name, nothing else.
func TestSummarizeUsageUserScoped(t *testing.T) {
	d := migratedDB(t)
	id := labelSeed(t, d)
	_, groups, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{UserID: id.userID}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Key != "alice" || groups[0].Requests != 2 {
		t.Fatalf("scoped buckets = %+v, want one alice/2", groups)
	}
}

// The same row must not read "Federation" in one view and "(deleted user)" in
// another: the per-request list (detail table, History page, CSV export) uses
// the same labels as the breakdown, and carries the raw id so a view never
// has to parse a label to know what it is.
func TestUsageRowsUseTheSameLabels(t *testing.T) {
	d := migratedDB(t)
	labelSeed(t, d)
	want := wantLabels()

	_, rows, err := store.UsageRequests(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, r := range rows {
		got[r.Username]++
		if r.Username == "" {
			t.Errorf("row %d has an empty user label", r.ID)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("request labels = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("request row labelled %q = %d, want %d", k, got[k], w)
		}
	}
	// The raw id rides beside the label (the seam #151 builds on).
	for _, r := range rows {
		if r.UserID == 4242 && r.Username != store.DeletedUserLabel {
			t.Errorf("dangling id %d labelled %q", r.UserID, r.Username)
		}
	}

	// The CSV export streams through the same scan.
	streamed := map[string]int64{}
	if _, err := store.StreamUsageRequests(context.Background(), d,
		&store.UsageFilter{AllUsers: true}, 0, func(r *store.UsageRow) error {
			streamed[r.Username]++
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	for k, w := range want {
		if streamed[k] != w {
			t.Errorf("export labelled %q = %d, want %d", k, streamed[k], w)
		}
	}
}

// The identity labels must not be registrable usernames (#150): the by-user
// breakdown groups by id and folds same-label buckets, so a live account named
// `federation` or `Peer: <x>` would merge into that identity's row while the
// id-keyed fairness ledger kept them apart. api.validateUsername refuses these
// at every username writer; this pins the vocabulary it consults.
func TestReservedUserLabel(t *testing.T) {
	reserved := []string{
		"federation",           // SpokeFedUser (user_id 0)
		"Federation",           // FedVirtualUser (-1)
		"Federation - Big Hub", // FedConnVirtualUser
		"Federation - ",        // the family prefix, whatever a hub turns out to be named
		"Peer: partner-lab",    // PeerLinkVirtualUser
		"Peer: ",               // ditto, whatever a link turns out to be named
		"(deleted user)",       // DeletedUserLabel
	}
	for _, n := range reserved {
		if !store.ReservedUserLabel(n) {
			t.Errorf("ReservedUserLabel(%q) = false, want true", n)
		}
	}
	// Look-alikes stay free: exact match for the fixed markers, and the two
	// prefixed families need their space (a label always carries it).
	free := []string{
		"alice", "federation2", "my-federation", "FEDERATION", "federations",
		"Federation -", "Federation-x", "Peer:", "peer: partner", "(deleted)",
	}
	for _, n := range free {
		if store.ReservedUserLabel(n) {
			t.Errorf("ReservedUserLabel(%q) = true, want false", n)
		}
	}
}

// The labeler must never query the same *sql.DB while a row cursor is open —
// #150's lazy load did exactly that. An open *sql.Rows holds its pooled
// connection for the whole loop, so a name load from inside the loop is a
// hold-and-wait rather than mere contention: with the production pool of 4
// (internal/db/db.go) four concurrent usage views can each take a cursor and
// then all four block in loadNames waiting for a fifth connection that nobody
// will release, because each is still holding its own.
//
// Pinned at the extreme — a ONE-connection pool, where even a single view
// hangs — across every entry point that labels under a cursor.
//
// Fail-first: put NewUserLabeler back at any of these sites and the matching
// case stops completing. The two name loads are ctx-aware now (#187), but this
// test hands every entry point context.Background() on purpose — it pins
// hold-and-wait under an open cursor, not cancellation — so a regression here
// still shows up as a timeout rather than a context.Canceled, and the handle is
// deliberately left open on that path because sql.DB.Close waits for in-flight
// queries and would block forever.
func TestCursorLabelingNeverQueriesUnderAnOpenCursor(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cursor.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	// Every non-user band the labeler has to resolve by name: a hub connection
	// and a peering link, so loadNames has real work to do.
	labelSeed(t, d)

	cases := []struct {
		name string
		run  func() error
	}{
		{"UsageDetail", func() error {
			_, _, err := store.UsageDetail(context.Background(), d,
				&store.UsageFilter{AllUsers: true}, 1, 50)
			return err
		}},
		{"UsageRequests", func() error {
			_, _, err := store.UsageRequests(context.Background(), d,
				&store.UsageFilter{AllUsers: true}, 1, 50)
			return err
		}},
		{"StreamUsageRequests", func() error {
			_, err := store.StreamUsageRequests(context.Background(), d,
				&store.UsageFilter{AllUsers: true}, 0, func(*store.UsageRow) error { return nil })
			return err
		}},
		{"SummarizeUsage by-user", func() error {
			_, _, _, err := store.SummarizeUsage(context.Background(), d,
				&store.UsageFilter{AllUsers: true}, "user")
			return err
		}},
		{"FedUserTotals", func() error {
			_, err := store.FedUserTotals(context.Background(), d, "2026-11-01T00:00:00Z", "", 0)
			return err
		}},
	}

	hung := false
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- c.run() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s over a one-connection pool: %v", c.name, err)
				}
			case <-time.After(10 * time.Second):
				hung = true
				t.Fatalf("%s blocked: the user labeler queried the same *sql.DB "+
					"while its row cursor was open", c.name)
			}
		})
	}
	if !hung {
		d.Close()
	}
}
