// Store-level tests for the live-window aggregation, using a fixed clock so
// bucket boundaries and labels are exact.
package store_test

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestLiveBucketsFixedClock(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/live.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	seed := func(ts string, prompt, completion, cost int64) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: ts, Endpoint: "chat", Prompt: prompt, Completion: completion,
			CostTotal: cost, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Window anchor 14:03:30, 5 minutes → buckets 13:59 … 14:03.
	now := time.Date(2026, 11, 21, 14, 3, 30, 0, time.UTC)
	seed("2026-11-21T13:58:59Z", 1, 1, 1)    // before the window
	seed("2026-11-21T13:59:00Z", 10, 5, 100) // first bucket, boundary-inclusive
	seed("2026-11-21T13:59:30Z", 1, 1, 10)   // same bucket, must aggregate
	seed("2026-11-21T14:03:59Z", 7, 2, 50)   // last bucket
	seed("2026-11-21T14:04:00Z", 9, 9, 9)    // future minute, outside labels

	buckets, err := store.LiveBuckets(context.Background(), d, &store.UsageFilter{AllUsers: true}, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 5 {
		t.Fatalf("buckets = %d, want 5", len(buckets))
	}
	wantLabels := []string{
		"2026-11-21T13:59", "2026-11-21T14:00", "2026-11-21T14:01",
		"2026-11-21T14:02", "2026-11-21T14:03",
	}
	for i, want := range wantLabels {
		if buckets[i].Minute != want {
			t.Fatalf("bucket %d label = %q, want %q", i, buckets[i].Minute, want)
		}
	}
	first := buckets[0]
	if first.Requests != 2 || first.Prompt != 11 || first.Completion != 6 {
		t.Errorf("first bucket = %+v, want 2 reqs / 11 prompt / 6 completion", first)
	}
	last := buckets[4]
	if last.Requests != 1 {
		t.Errorf("last bucket = %+v, want 1 req", last)
	}
	for _, b := range buckets[1:4] {
		if b.Requests != 0 {
			t.Errorf("middle bucket should be zero-filled: %+v", b)
		}
	}
}

func TestBusyByModelFixedClock(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/busy.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	seed := func(ts string, latency int64, model string) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: ts, Endpoint: "chat", ModelRequ: model, LatencyMS: latency, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Window 13:59 … 14:03 (anchor 14:03:30, 5 minutes).
	now := time.Date(2026, 11, 21, 14, 3, 30, 0, time.UTC)
	seed("2026-11-21T14:00:30Z", 90_000, "m-a")  // spans 13:59 (60 s) + 14:00 (30 s)
	seed("2026-11-21T13:59:30Z", 120_000, "m-a") // starts before the window → clipped to 30 s
	seed("2026-11-21T14:01:00Z", 0, "m-a")       // zero latency contributes nothing
	seed("2026-11-21T14:02:30Z", 30_000, "m-b")  // fully inside 14:02

	busy, err := store.BusyByModel(context.Background(), d, &store.UsageFilter{AllUsers: true}, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(busy) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(busy), busy)
	}
	wantA := []int64{90_000, 30_000, 0, 0, 0}
	wantB := []int64{0, 0, 0, 30_000, 0}
	if busy[0].Model != "m-a" || busy[1].Model != "m-b" {
		t.Fatalf("models = %q, %q, want m-a, m-b", busy[0].Model, busy[1].Model)
	}
	for i := range wantA {
		if busy[0].Values[i] != wantA[i] {
			t.Errorf("m-a[%d] = %d, want %d", i, busy[0].Values[i], wantA[i])
		}
		if busy[1].Values[i] != wantB[i] {
			t.Errorf("m-b[%d] = %d, want %d", i, busy[1].Values[i], wantB[i])
		}
	}
}

func TestBusyByModelScoping(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/busy2.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	u1, err := store.CreateUser(d, "one", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := store.CreateUser(d, "two", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	insert := func(userID int64, model string) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: now.Add(-30 * time.Second).Format(time.RFC3339), UserID: userID,
			Endpoint: "chat", ModelRequ: model, LatencyMS: 10_000, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	insert(u1.ID, "mine")
	insert(u2.ID, "theirs")

	busy, err := store.BusyByModel(context.Background(), d, &store.UsageFilter{UserID: u1.ID}, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(busy) != 1 || busy[0].Model != "mine" {
		t.Fatalf("scoped busy = %+v, want only mine", busy)
	}
}

func TestLiveBucketsScoping(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/live2.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	u1, err := store.CreateUser(d, "one", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := store.CreateUser(d, "two", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	insert := func(userID int64) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: now.Add(-time.Minute).Format(time.RFC3339), UserID: userID,
			Endpoint: "chat", CostTotal: 42, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	insert(u1.ID)
	insert(u2.ID)

	buckets, err := store.LiveBuckets(context.Background(), d, &store.UsageFilter{UserID: u1.ID}, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	var reqs int64
	for _, b := range buckets {
		reqs += b.Requests
	}
	if reqs != 1 {
		t.Errorf("scoped requests = %d, want 1", reqs)
	}
}

// The "model" group-by aggregates by model_requested (COALESCE), so a
// model group's usage rolls up across its members automatically: rows
// served by different member rows (model_id) under one requested name
// must land in ONE bucket. This pins the Usage-page pool rollup — the
// dashboard needs no group-aware query, only the group name in
// model_requested (plan 2026-11-22, task 4).
func TestSummarizeUsageModelGroupRollup(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/rollup.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	seed := func(modelID int64, requested, upstream string, prompt, cost int64) {
		err := store.InsertUsage(d, &store.UsageEvent{
			TS: "2026-11-21T12:00:00Z", Endpoint: "chat",
			ModelID: modelID, ModelRequ: requested, ModelUpstream: upstream,
			Prompt: prompt, CostTotal: cost, Status: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Two members of group "pool" (same requested name, different member
	// rows and upstream ids) plus one standalone model row.
	seed(10, "pool", "qwen:fast", 100, 10)
	seed(11, "pool", "qwen:slow", 50, 5)
	seed(12, "solo", "other:1", 7, 7)

	totals, groups, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{AllUsers: true}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Requests != 3 {
		t.Errorf("totals = %+v, want 3 requests", totals)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %+v, want pool + solo", groups)
	}
	var pool *store.UsageGroup
	for i := range groups {
		if groups[i].Key == "pool" {
			pool = &groups[i]
		}
	}
	if pool == nil || pool.Requests != 2 || pool.Prompt != 150 || pool.CostMicro != 15 {
		t.Errorf("pool group = %+v, want 2 requests / 150 prompt / 15 cost", pool)
	}

	// The detail rows keep the per-request identity: the group name as
	// requested, the member's upstream id for distinguishing members.
	total, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("detail = %d/%d, want 3/3", total, len(rows))
	}
	upstreams := map[string]bool{}
	for _, r := range rows {
		if r.ModelRequ != nil && *r.ModelRequ == "pool" {
			if r.ModelUpstream == nil {
				t.Errorf("pool row %d has no model_upstream", r.ID)
			} else {
				upstreams[*r.ModelUpstream] = true
			}
		}
	}
	if !upstreams["qwen:fast"] || !upstreams["qwen:slow"] {
		t.Errorf("member upstream ids not surfaced: %v", upstreams)
	}
}

// Day buckets split at the viewer's local midnight when TZOffset is set
// (minutes east of UTC): rows near a UTC midnight land in the local day of
// the shifted clock. TZOffset == 0 must keep the plain UTC bucketing and
// bounds byte-identically (callers that do not send an offset are
// unaffected).
func TestSummarizeUsageDayLocalMidnight(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/localday.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	seed := func(ts string) {
		if err := store.InsertUsage(d, &store.UsageEvent{
			TS: ts, Endpoint: "chat", Prompt: 1, CostTotal: 1, Status: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("2026-11-19T23:00:00Z") // local +120: Nov 20 01:00
	seed("2026-11-20T22:30:00Z") // local +120: Nov 21 00:30
	seed("2026-11-21T00:30:00Z") // local +120: Nov 21 02:30 · local -60: Nov 20 23:30
	seed("2026-11-21T01:00:00Z") // local +120: Nov 21 03:00 · local -60: Nov 21 00:00

	byKey := func(f *store.UsageFilter) map[string]int64 {
		t.Helper()
		_, groups, _, err := store.SummarizeUsage(context.Background(), d, f, "day")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int64{}
		for _, g := range groups {
			out[g.Key] = g.Requests
		}
		return out
	}

	// Offset 0: plain UTC days — the 20th holds only the 22:30Z row.
	got := byKey(&store.UsageFilter{AllUsers: true})
	want := map[string]int64{"2026-11-19": 1, "2026-11-20": 1, "2026-11-21": 2}
	if len(got) != len(want) {
		t.Fatalf("offset 0 groups = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("offset 0 day %s = %d, want %d", k, got[k], w)
		}
	}

	// +120 (UTC+2): the 22:30Z and 00:30Z rows join the 01:00Z row on
	// local day Nov 21; the 19th's 23:00Z row becomes local Nov 20.
	got = byKey(&store.UsageFilter{AllUsers: true, TZOffset: 120})
	want = map[string]int64{"2026-11-20": 1, "2026-11-21": 3}
	if len(got) != len(want) {
		t.Fatalf("offset +120 groups = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("offset +120 day %s = %d, want %d", k, got[k], w)
		}
	}

	// -60 (UTC-1): the 00:30Z row falls back to local Nov 20; the exact
	// local-midnight row (01:00Z = 00:00 local) belongs to Nov 21.
	got = byKey(&store.UsageFilter{AllUsers: true, TZOffset: -60})
	want = map[string]int64{"2026-11-19": 1, "2026-11-20": 2, "2026-11-21": 1}
	if len(got) != len(want) {
		t.Fatalf("offset -60 groups = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("offset -60 day %s = %d, want %d", k, got[k], w)
		}
	}

	// From/To bounds follow the same clock: local day Nov 20 at +120 is
	// [Nov 19 22:00Z, Nov 20 22:00Z) — it holds the 23:00Z row but NOT
	// the 22:30Z row, which already belongs to local Nov 21. The same
	// filter at offset 0 holds exactly the opposite row.
	got = byKey(&store.UsageFilter{AllUsers: true, From: "2026-11-20", To: "2026-11-20", TZOffset: 120})
	want = map[string]int64{"2026-11-20": 1}
	if len(got) != 1 || got["2026-11-20"] != 1 {
		t.Errorf("bounded +120 groups = %v, want %v", got, want)
	}
	got = byKey(&store.UsageFilter{AllUsers: true, From: "2026-11-20", To: "2026-11-20"})
	if len(got) != 1 || got["2026-11-20"] != 1 {
		t.Errorf("bounded offset 0 groups = %v, want one Nov 20 row", got)
	}
}

// fedSeed creates the four Key-column cases on one user: a real key (row
// carries its name, as every recorder write does since 0041), a deleted key (a
// key id with no api_keys row and no name on the row — the pre-0041 shape), a
// spoke-origin consumed row (synthetic federation key, api_key_id 0,
// hosting peer known) and a federation served row without a local peer.
// Returns the peer name the consumed row must surface.
func fedSeed(t *testing.T, d *sql.DB) string {
	t.Helper()
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateKey(d, alice.ID, "laptop", "hash-a", "sk-aaaa")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(ev *store.UsageEvent) {
		ev.TS = "2026-11-21T12:00:00Z"
		ev.Endpoint = "chat"
		ev.UserID = alice.ID
		ev.Prompt = 1
		ev.CostTotal = 1
		ev.Status = 200
		if err := store.InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	seed(&store.UsageEvent{KeyID: key.ID, KeyName: "laptop"})
	seed(&store.UsageEvent{KeyID: 4242}) // key row gone and no name recorded: a genuinely deleted key
	// The federation rows carry the name production actually writes on the
	// synthetic key (proxy.record refuses to snapshot it, k.ID != 0) so the
	// markers are pinned against the shape a writer bug would produce, not
	// against an empty fixture that hides it.
	seed(&store.UsageEvent{KeyID: 0, KeyName: "federation", FedDirection: "consumed", FedPeerID: &peer.ID})
	seed(&store.UsageEvent{KeyID: 0, KeyName: "federation", FedDirection: "served", FedUser: "hub-alice"})
	return peer.Name
}

// The by-key grouping must tell a deleted key apart from federation
// traffic (ticket #15): spoke-origin rows carry the synthetic federation
// key (api_key_id 0), never a local key that could have been deleted, so
// they bucket under the federation marker — with the hosting peer's name
// when the row names one — and only rows whose local key row is gone
// print "(deleted key)".
func TestSummarizeUsageKeyGroupOrigins(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/keyorigins.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	peerName := fedSeed(t, d)

	_, groups, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{AllUsers: true}, "key")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"laptop":                   1, // real key keeps its name
		"(deleted key)":            1, // only the row whose key row is gone
		"federation · " + peerName: 1, // spoke-origin names the host
		"federation":               1, // federation row without a local peer
	}
	got := map[string]int64{}
	for _, g := range groups {
		got[g.Key] = g.Requests
	}
	if len(got) != len(want) {
		t.Fatalf("key groups = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("key bucket %q = %d, want %d (buckets: %v)", k, got[k], w, got)
		}
	}
}

// A personal (scoped) by-key summary must NOT name the hosting peer: a
// transit row's fed_peer_id can point at a peer the caller does not own, so
// leaking its name is an information leak. The scoped view collapses every
// federation row to the bare "federation" marker — the same rule the detail
// route enforces by zeroing fed_peer.
func TestSummarizeUsageKeyGroupScopedNoPeerName(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/keyscoped.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	peerName := fedSeed(t, d)

	// Scope to alice (the seeded user). Her rows include a consumed transit
	// row whose fed_peer_id names a peer; the label must stay bare.
	alice, _, err := store.UserByName(d, "alice")
	if err != nil {
		t.Fatal(err)
	}
	_, groups, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{UserID: alice.ID}, "key")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, g := range groups {
		got[g.Key] = g.Requests
	}
	if _, leaked := got["federation · "+peerName]; leaked {
		t.Errorf("scoped key summary leaked peer name %q; buckets: %v", peerName, got)
	}
	// Both federation rows (consumed-with-peer + served-without-peer) bucket
	// as the bare marker; the real key and deleted key are unchanged.
	want := map[string]int64{
		"laptop":        1,
		"(deleted key)": 1,
		"federation":    2,
	}
	if len(got) != len(want) {
		t.Fatalf("scoped key buckets = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("scoped key bucket %q = %d, want %d (buckets: %v)", k, got[k], w, got)
		}
	}
}

// The detail rows expose the same distinction as fields: key_local says
// whether the row ever had a LOCAL key (the deleted-vs-federation signal)
// and fed_peer names the hosting peer, so the frontend never has to
// guess the origin from the username.
func TestUsageDetailKeyOriginSignals(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/keydetail.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	peerName := fedSeed(t, d)

	total, rows, err := store.UsageDetail(context.Background(), d, &store.UsageFilter{AllUsers: true}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(rows) != 4 {
		t.Fatalf("detail = %d/%d, want 4/4", total, len(rows))
	}
	// Newest first: served, consumed, deleted, real key.
	type want struct {
		keyName  string
		keyLocal bool
		fedPeer  *string
	}
	wants := []want{
		{"", false, nil},
		{"", false, &peerName},
		{"", true, nil},
		{"laptop", true, nil},
	}
	for i, r := range rows {
		w := wants[i]
		if r.KeyName != w.keyName || r.KeyLocal != w.keyLocal {
			t.Errorf("row %d = key %q local=%v, want %q local=%v", i, r.KeyName, r.KeyLocal, w.keyName, w.keyLocal)
		}
		switch {
		case w.fedPeer == nil && r.FedPeer != nil:
			t.Errorf("row %d fed_peer = %q, want nil", i, *r.FedPeer)
		case w.fedPeer != nil && (r.FedPeer == nil || *r.FedPeer != *w.fedPeer):
			t.Errorf("row %d fed_peer = %v, want %q", i, r.FedPeer, *w.fedPeer)
		}
	}
}

// Ticket #24 alias fold: a federated model answers to two names — the
// canonical namespaced one and the plain alias old clients still use. Both
// resolve to the SAME model row (model_id), so the by-model rollup must
// fold alias requests into the canonical bucket (one bucket, not two
// forever), the model filter must match both spellings (the History view
// and CSV export drill down through it), and a GROUP request must keep its
// group name (its model_id names the serving member, not the group).
func TestSummarizeUsageAliasFold(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "fed", "hub://c1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "llama-up", "ranta/alice/llama")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET alias='llama' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("x")
	u, err := store.CreateUser(d, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(requested string) {
		if err := store.InsertUsage(d, &store.UsageEvent{
			TS: "2026-11-26T12:00:00Z", Endpoint: "chat", UserID: u.ID,
			ModelID: m.ID, ModelRequ: requested, ModelUpstream: "llama-up",
			Prompt: 10, Completion: 5, CostTotal: 3, Status: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("llama")             // old client, alias
	seed("ranta/alice/llama") // new client, canonical

	// Admin all-users view: ONE merged bucket under the canonical name.
	_, groups, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{AllUsers: true}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Key != "ranta/alice/llama" || groups[0].Requests != 2 ||
		groups[0].Prompt != 20 {
		t.Fatalf("admin by-model = %+v, want one ranta/alice/llama bucket of 2/20", groups)
	}
	// Self view (same aggregation, user-scoped filter): same single bucket.
	_, mine, _, err := store.SummarizeUsage(context.Background(), d, &store.UsageFilter{UserID: u.ID}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].Key != "ranta/alice/llama" || mine[0].Requests != 2 {
		t.Errorf("self by-model = %+v, want one merged bucket", mine)
	}

	// The model filter matches BOTH spellings (History view + export):
	// drilling into the merged bucket must return every row of the model.
	for _, name := range []string{"ranta/alice/llama", "llama"} {
		n, err := store.CountUsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true, Model: name})
		if err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Errorf("filter model=%q matched %d rows, want 2 (alias-folded)", name, n)
		}
	}

	// A group request keeps its group name: model_id points at the serving
	// member (here the aliased row), but the requested name is the group —
	// the fold must not rename it onto the member.
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-11-26T12:00:00Z", Endpoint: "chat", UserID: u.ID,
		ModelID: m.ID, ModelRequ: "pool", ModelUpstream: "llama-up",
		Prompt: 1, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	_, groups, _, err = store.SummarizeUsage(context.Background(), d, &store.UsageFilter{AllUsers: true}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %+v, want pool + ranta/alice/llama", groups)
	}
	if groups[0].Key != "pool" || groups[1].Key != "ranta/alice/llama" {
		t.Errorf("group bucket renamed by the fold: %+v", groups)
	}
}

// #40: one crafted row must not poison the SUM(cost_total) aggregates.
// Insert clamps every stored cost column into [0, 1e12 micro]: absurd
// values saturate, negatives (corruption) floor to 0, honest rows pass
// through untouched — and a SUM over max-clamped rows stays in int64.
func TestInsertUsageCostClamp(t *testing.T) {
	d := migratedDB(t)
	u, err := store.CreateUser(d, "alice", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(cost int64) *store.UsageEvent {
		return &store.UsageEvent{TS: "2026-11-27T10:00:00Z", UserID: u.ID, KeyID: 1,
			Endpoint: "chat", ModelRequ: "m", CostTotal: cost, Status: 200}
	}
	if err := store.InsertUsage(d, mk(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, mk(-5)); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, mk(1234)); err != nil {
		t.Fatal(err)
	}
	var total int64
	if err := d.QueryRow(`SELECT COALESCE(SUM(cost_total),0) FROM usage_log`).Scan(&total); err != nil {
		t.Fatalf("SUM over clamped rows must stay a plain int64: %v", err)
	}
	want := int64(1_000_000_000_000) + 0 + 1234
	if total != want {
		t.Errorf("SUM(cost_total) = %d, want %d (clamp at 1e12, negative floored)", total, want)
	}
	var neg int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE cost_total < 0`).Scan(&neg); err != nil {
		t.Fatal(err)
	}
	if neg != 0 {
		t.Errorf("negative stored costs = %d, want 0", neg)
	}
}

// #40 (ocr round): the token columns feed the same SUM aggregates as the
// costs and must be clamped at the same choke point — one poisoned row
// (hostile/compromised engine reporting absurd counts) may not poison
// SUM(prompt_tokens) & friends. Absurd values saturate at 1e9, negatives
// floor to 0, honest rows pass through.
func TestInsertUsageTokenClamp(t *testing.T) {
	d := migratedDB(t)
	u, err := store.CreateUser(d, "alice", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-11-27T10:00:00Z", UserID: u.ID, Endpoint: "chat", ModelRequ: "m",
		Prompt: math.MaxInt64, Completion: -7, Cached: 1 << 40, CacheWrite: 5, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "2026-11-27T10:00:00Z", UserID: u.ID, Endpoint: "chat", ModelRequ: "m",
		Prompt: 1234, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	var p, c, ca, cw, sum int64
	if err := d.QueryRow(`SELECT prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens FROM usage_log WHERE prompt_tokens != 1234`).
		Scan(&p, &c, &ca, &cw); err != nil {
		t.Fatal(err)
	}
	if p != 1_000_000_000 || c != 0 || ca != 1_000_000_000 || cw != 5 {
		t.Errorf("stored tokens = %d/%d/%d/%d, want 1e9/0/1e9/5 (clamp at 1e9, negatives floored)", p, c, ca, cw)
	}
	if err := d.QueryRow(`SELECT COALESCE(SUM(prompt_tokens),0) FROM usage_log`).Scan(&sum); err != nil {
		t.Fatalf("SUM over clamped rows must stay a plain int64: %v", err)
	}
	if sum != 1_000_000_000+1234 {
		t.Errorf("SUM(prompt_tokens) = %d, want %d", sum, 1_000_000_000+1234)
	}
}
