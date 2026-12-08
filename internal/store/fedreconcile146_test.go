// Ticket #146: on a hub, one account's Usage total and the fairness ledger's
// `consumed` are different quantities, and the panel showed only the second —
// so the same user looked like two different amounts of money on two pages.
//
// Two things are pinned here.
//
//  1. The repro fixture (hub, backend owned by user A, user B with his own
//     key AND his own spoke, direct + forwarded traffic to the SAME backend)
//     shows which row shapes the ledger books. Both reported legs are booked
//     correctly — the gap was never a missing leg.
//  2. The Total column (store.FedUserSpend) is the Usage page's own number,
//     and the reconciliation identity ties it back to the ledger columns.
package store_test

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// hub146 is the reported deployment at store level: a backend owned by user A
// (the hub admin) with a model and a single-member group on it, and user B who
// has both his own API key on the hub and a peer (spoke) registration.
//
// NOTE (#152): every seed here stamps `KeyID: h.keyB` and no `KeyName`, so
// since usage rows started carrying their own key-name snapshot these rows have
// a key id with an empty name — the by-key column renders them as
// "(deleted key)". That is harmless for everything this file pins (the cost and
// token folds, the ledger passes and the Total column never read the key
// column), but do NOT reuse these fixtures for a key-name assertion: set
// KeyName on the event first, the way the proxy fixtures that do check the key
// column do.
type hub146 struct {
	d      *sql.DB
	ownerA int64 // the hub admin: owns the serving backend
	userB  int64 // the consumer: own key + owns the spoke
	keyB   int64 // B's own API key id (direct traffic) — see the NOTE above
	peerB  int64 // B's spoke registration on the hub
	model  int64 // plain model on A's backend
	group  int64 // group whose only member is `model`
	member int64 // the group member's concrete models row
}

func setupHub146(t *testing.T) hub146 {
	t.Helper()
	d := migratedDB(t)
	h := hub146{d: d}
	h.ownerA = fedUser(t, d, "host")
	h.userB = fedUser(t, d, "spender")
	k, err := store.CreateKey(d, h.userB, "laptop-key", "hash", "sk-")
	if err != nil {
		t.Fatal(err)
	}
	h.keyB = k.ID
	peer, _, err := store.CreatePeer(d, "spender-spoke", h.userB)
	if err != nil {
		t.Fatal(err)
	}
	h.peerB = peer.ID
	be, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &h.ownerA)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	h.model = m.ID
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	h.group = g.ID
	if _, err := store.UpdateGroup(d, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: m.ID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}
	h.member = m.ID
	return h
}

// The reported pair, in micro-units of EUR: 0.611 direct + 1.97 forwarded
// against a 2.59 Usage total.
const (
	directMicro    = 611_000
	forwardedMicro = 1_970_000
)

// usageCost is the "All usage" figure for one account: SUM(cost_total) over
// every row carrying his user_id, no join to models/backends, no fed filter.
func usageCost(t *testing.T, d *sql.DB, uid int64, since string) int64 {
	t.Helper()
	tot, _, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{UserID: uid, Since: since}, "user")
	if err != nil {
		t.Fatal(err)
	}
	return tot.CostMicro
}

// spendOf is the new Total column for one account.
func spendOf(t *testing.T, d *sql.DB, uid int64, since, until string) int64 {
	t.Helper()
	rows, truncated, err := store.FedUserSpend(context.Background(), d, since, until, uid, false)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("fixture hit the bucket cap: the column came back empty by design")
	}
	var sum int64
	for _, e := range rows {
		if e.UserID == uid {
			sum += e.Counts.CostMicro
		}
	}
	return sum
}

// consumedOf is the fairness ledger's consumed side for one account.
func consumedOf(t *testing.T, d *sql.DB, uid int64, since string) int64 {
	t.Helper()
	totals, err := store.FedUserTotals(context.Background(), d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range totals {
		if e.UserID == uid {
			return e.Consumed.CostMicro
		}
	}
	return 0
}

// Leg 1 + leg 2 of the report: the same backend, served by its owner's
// hardware, reached two ways. Both rows land in `consumed` — so neither
// reported leg is missing, and the panel's gap was the Net-vs-spend
// confusion, not a dropped row.
func TestLedger146DirectAndForwardedBothBooked(t *testing.T) {
	h := setupHub146(t)
	since := ago(30 * 24 * time.Hour)

	// Leg 1 — direct request on the hub with B's own key: a PLAIN row
	// (fed_direction ''), served by A's backend.
	insertFed(t, h.d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.model, ModelRequ: "hosted", Prompt: 611, CostTotal: directMicro})
	// Leg 2 — the same model reached from B's spoke: the hub meters it against
	// the peer's owner (B) on the synthetic federation key, stamped consumed
	// with no peer to credit (hub hardware served).
	insertFed(t, h.d, &store.UsageEvent{UserID: h.userB, KeyID: 0,
		ModelID: h.model, ModelRequ: "hosted", FedDirection: "consumed",
		Prompt: 1970, CostTotal: forwardedMicro})

	want := int64(directMicro + forwardedMicro)
	if got := usageCost(t, h.d, h.userB, since); got != want {
		t.Fatalf("fixture Usage total = %d, want %d", got, want)
	}
	if got := consumedOf(t, h.d, h.userB, since); got != want {
		t.Errorf("ledger consumed = %d, want %d (short by %d)", got, want, want-got)
	}
}

// The group-routed variant of leg 1: a request that asked for the GROUP name.
// The recorder stamps the concrete member row in model_id (proxy.record gets
// the member that answered), so the ledger's JOIN models/backends still
// resolves it — the group hypothesis is disproved at the write side.
func TestLedger146GroupRoutedDirectBooked(t *testing.T) {
	h := setupHub146(t)
	since := ago(30 * 24 * time.Hour)

	insertFed(t, h.d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.member, ModelRequ: "pool", Prompt: 611, CostTotal: directMicro})

	if got := consumedOf(t, h.d, h.userB, since); got != directMicro {
		t.Errorf("group-routed direct row: ledger consumed = %d, want %d", got, directMicro)
	}
}

// The Total column IS the Usage figure — same source of truth, so the two
// pages cannot disagree, which is the whole point of #146. Checked over a mix
// that includes the traffic the ledger deliberately keeps out of `consumed`
// (self-use, server-owned capacity, a mirrored served row) and a row whose
// model row is gone.
func TestSpend146EqualsUsageFigure(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)

	ownBE, err := store.CreateBackendWithOwner(d, "spender-gpu", "http://spender:8080", "", &h.userB)
	if err != nil {
		t.Fatal(err)
	}
	mOwn, err := store.CreateModel(d, ownBE.ID, "up-own", "spender-model")
	if err != nil {
		t.Fatal(err)
	}
	srvBE, err := store.CreateBackend(d, "relay-gpu", "http://relay:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mSrv, err := store.CreateModel(d, srvBE.ID, "up-srv", "relay-model")
	if err != nil {
		t.Fatal(err)
	}
	peerID := h.peerB

	rows := []store.UsageEvent{
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.model, CostTotal: directMicro},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "consumed",
			CostTotal: forwardedMicro},
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.member, ModelRequ: "pool", CostTotal: 40},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mOwn.ID, CostTotal: 60},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mSrv.ID, CostTotal: 70},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "served",
			FedPeerID: &peerID, CostTotal: 80},
		// model row gone: Usage bills it, every join-based ledger pass cannot.
		{UserID: h.userB, KeyID: h.keyB, ModelID: 999999, CostTotal: 50},
	}
	for i := range rows {
		insertFed(t, d, &rows[i])
	}

	usage := usageCost(t, d, h.userB, since)
	if got := spendOf(t, d, h.userB, since, ""); got != usage {
		t.Errorf("Total column = %d, want the Usage figure %d", got, usage)
	}
	// And it is strictly larger than `consumed`: the ledger is a fairness
	// fold, this is the money.
	if c := consumedOf(t, d, h.userB, since); c >= usage {
		t.Errorf("consumed = %d should be below the spend figure %d (self-use, server-owned and served rows stay out)", c, usage)
	}
}

// The unscoped form covers every account and skips the anonymous bucket (a
// spoke's incoming served rows and other user_id 0/NULL rows belong to no
// account), labelling a deleted user by id like the ledger does.
func TestSpend146AllUsersAndAnonymous(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)

	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.model, Prompt: 10, CostTotal: 100})
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, ModelID: h.model, CostTotal: 5})
	// anonymous (no account) and a deleted user id.
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: h.model, CostTotal: 900})
	insertFed(t, d, &store.UsageEvent{UserID: 4242, ModelID: h.model, CostTotal: 7})

	all, _, err := store.FedUserSpend(context.Background(), d, since, "", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]store.FedSpendEntry{}
	for _, e := range all {
		if e.UserID == 0 {
			t.Errorf("anonymous bucket leaked into the Total column: %+v", e)
		}
		byID[e.UserID] = e
	}
	if byID[h.userB].Counts.CostMicro != 105 {
		t.Errorf("spender spend = %+v, want 105 (both of his rows)", byID[h.userB])
	}
	if byID[h.userB].User != "spender" {
		t.Errorf("spender label = %q, want the username", byID[h.userB].User)
	}
	if byID[4242].User != "(deleted user)" || byID[4242].Counts.CostMicro != 7 {
		t.Errorf("deleted user = %+v, want '(deleted user)' with 7", byID[4242])
	}
	// Scoped form (the personal endpoint's shape) returns exactly one account:
	// a leak here is someone else's spend appearing on my fairness page.
	scoped, _, err := store.FedUserSpend(context.Background(), d, since, "", h.userB, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped) != 1 || scoped[0].UserID != h.userB || scoped[0].Counts.CostMicro != 105 {
		t.Errorf("scoped spend = %+v, want only the spender with 105", scoped)
	}
}

// The window bound: the calendar-month/week presets hand back an exclusive
// upper bound, and the Total column must honour it (the fed window and the
// spend figure have to be the same interval).
func TestSpend146HonoursUpperBound(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB, ModelID: h.model,
		TS: ago(40 * 24 * time.Hour), CostTotal: 100})
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB, ModelID: h.model,
		TS: ago(20 * 24 * time.Hour), CostTotal: 200})
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB, ModelID: h.model,
		TS: ago(2 * 24 * time.Hour), CostTotal: 400})

	since, until := ago(30*24*time.Hour), ago(10*24*time.Hour)
	// Exactly on the bound: exclusive, so it is NOT counted (the ledger's
	// window is [since, until) and the spend figure must match it row for row).
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB, ModelID: h.model,
		TS: until, CostTotal: 5})
	if got := spendOf(t, d, h.userB, since, until); got != 200 {
		t.Errorf("bounded spend = %d, want 200 (only the 20d-ago row; the row exactly on `until` is excluded)", got)
	}
	if got := spendOf(t, d, h.userB, since, ""); got != 605 {
		t.Errorf("open spend = %d, want 605", got)
	}
}

// The reconciliation identity (#146), with no rows the ledger cannot attribute:
//
//	spend == consumed + Own + Local + stampedServed
//
// stampedServed is the account's rows stamped `served`: the CREDIT side of the
// double entry (the hub's mirror of traffic his own spoke hardware served).
// They are not his spend, so they never enter consumed — and the Total column
// counts them, which is exactly the difference the reader used to have to
// guess at.
//
// THREE things this identity is not, each pinned by its own test below:
// it is a HUB identity (on a spoke Own overlaps consumed by design —
// TestReconcile146SpokeOwnOverlapsConsumed); it has two more legitimate
// leftovers besides stampedServed (the dangling row of #155 and the stamped
// self-use row — TestReconcile146LeftoverIs*); and it is a STORE-level check,
// not arithmetic on the panel's columns
// (TestReconcile146ServedColumnIsNotStampedServed).
func TestReconcile146LedgerAccountsForSpend(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)

	ownBE, err := store.CreateBackendWithOwner(d, "spender-gpu", "http://spender:8080", "", &h.userB)
	if err != nil {
		t.Fatal(err)
	}
	mOwn, err := store.CreateModel(d, ownBE.ID, "up-own", "spender-model")
	if err != nil {
		t.Fatal(err)
	}
	srvBE, err := store.CreateBackend(d, "relay-gpu", "http://relay:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mSrv, err := store.CreateModel(d, srvBE.ID, "up-srv", "relay-model")
	if err != nil {
		t.Fatal(err)
	}
	peerID := h.peerB

	// The #177 shape: two backends whose fairness owner was CLEARED after their
	// rows were written (the admin action `SetBackendOwner(..., nil)`, or
	// `DeleteUser` clearing every backend the account held). The rows carry the
	// owner they had at write time as a #173 stamp.
	clearedOwn, err := store.CreateBackendWithOwner(d, "was-spender", "http://was-spender:8080", "", &h.userB)
	if err != nil {
		t.Fatal(err)
	}
	mClearedOwn, err := store.CreateModel(d, clearedOwn.ID, "up-was", "was-spender-model")
	if err != nil {
		t.Fatal(err)
	}
	clearedOther, err := store.CreateBackendWithOwner(d, "was-host", "http://was-host:8080", "", &h.ownerA)
	if err != nil {
		t.Fatal(err)
	}
	mClearedOther, err := store.CreateModel(d, clearedOther.ID, "up-was-host", "was-host-model")
	if err != nil {
		t.Fatal(err)
	}

	rows := []store.UsageEvent{
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.model, CostTotal: directMicro},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "consumed", CostTotal: forwardedMicro},
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.member, ModelRequ: "pool", CostTotal: 40},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mOwn.ID, CostTotal: 60},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mSrv.ID, CostTotal: 70},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "served",
			FedPeerID: &peerID, CostTotal: 80},
		// Stamped self-use on a backend the consumer used to own: OWN's set, via
		// the stamp (#175). Local used to claim it too.
		{UserID: h.userB, KeyID: h.keyB, ModelID: mClearedOwn.ID, CostTotal: clearedStampedSelfMicro,
			ServedOwner: ptrInt64(h.userB)},
		// Same cleared backend, written with no stamp: Local's set, and nobody
		// else's — the counter-case that keeps the #177 exclusion one-sided.
		{UserID: h.userB, KeyID: h.keyB, ModelID: mClearedOwn.ID, CostTotal: clearedUnstampedMicro},
		// Stamped CROSS-user row on the other cleared backend: the ledger's
		// cross-user pass books it (pass 3 reads the stamp, #173). Local used to
		// claim it as well — the older arm of the same split.
		{UserID: h.userB, KeyID: h.keyB, ModelID: mClearedOther.ID, CostTotal: clearedStampedCrossMicro,
			ServedOwner: ptrInt64(h.ownerA)},
	}
	for i := range rows {
		insertFed(t, d, &rows[i])
	}
	if _, err := store.SetBackendOwner(d, clearedOwn.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBackendOwner(d, clearedOther.ID, nil); err != nil {
		t.Fatal(err)
	}

	spend := spendOf(t, d, h.userB, since, "")
	consumed := consumedOf(t, d, h.userB, since)
	own, local, served := contextMicro(t, d, h.userB, since)

	if got := consumed + own + local + served; got != spend {
		t.Errorf("reconciliation broke: consumed(%d) + own(%d) + local(%d) + served(%d) = %d, Total = %d (leftover %d)",
			consumed, own, local, served, got, spend, spend-got)
	}
	// Every bucket non-zero, or the identity passes on an empty fixture
	// instead of proving the fold.
	if consumed == 0 || own == 0 || local == 0 || served == 0 {
		t.Errorf("fixture degenerate: consumed=%d own=%d local=%d served=%d", consumed, own, local, served)
	}
	// Which column owns which row, stated exactly (#177). The identity alone
	// would still pass if the cleared-owner scenario were dropped from the
	// fixture, so the two columns that scenario touches are pinned by value:
	// OWN is the self-use row plus the stamped cleared one, Local is the
	// server-owned row plus the UNSTAMPED cleared one — never the stamped ones.
	if own != 60+clearedStampedSelfMicro {
		t.Errorf("own = %d, want %d (self-use 60 + the stamped cleared-owner row %d)",
			own, 60+clearedStampedSelfMicro, clearedStampedSelfMicro)
	}
	if local != 70+clearedUnstampedMicro {
		t.Errorf("local = %d, want %d (server-owned 70 + the unstamped cleared-owner row %d) — "+
			"a stamped row is not server-owned capacity (#177)",
			local, 70+clearedUnstampedMicro, clearedUnstampedMicro)
	}
}

// The leftover, named — then un-named (#155). A row whose model row was
// hard-deleted is billed in the Total column (Usage bills it) but is invisible
// to every join-based ledger pass, so the columns no longer add up and the
// difference is exactly that row. #155 made this the NORMAL state on a spoke:
// every restart hard-deleted the synthetic backend and its materialized model
// rows (PurgeSynthetic), and the catalog re-push re-INSERTed them with fresh
// autoincrement ids — so every usage_log row on a materialized model was
// orphaned on every restart, billed by Usage but invisible to the fairness
// ledger.
//
// The fix reconciles instead of purging: a restart keeps the rows, and the
// catalog frame upserts each model by (synthetic backend, name), keeping its
// id. This test flips the #146 leftover assertion: the row that used to be a
// leftover is now ATTRIBUTED — the reconciliation identity holds, because the
// federation-consumption pass (pass 4) joins models/backends and books the
// plain row as consumed.
func TestReconcile146RestartAttributesTheMaterializedRow(t *testing.T) {
	d := migratedDB(t)
	// A spoke's materialized model rides the hub connection's synthetic
	// backend (hub://c<conn>) — the exact shape #155 reports.
	b, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{
		Name: "hub/alice/model", UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
	}
	if _, err := store.UpsertFedModelGated(d, b.ID, in); err != nil {
		t.Fatal(err)
	}
	var modelID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=?`, in.Name).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	// The row is born gated (#124); accept so it serves, exactly like the
	// spoke admin accepting the hub's catalog.
	if _, err := store.AcceptFedModelPrice(d, modelID); err != nil {
		t.Fatal(err)
	}
	// Traffic through the materialized model records a usage row on it.
	uid := fedUser(t, d, "spender")
	insertFed(t, d, &store.UsageEvent{UserID: uid, ModelID: modelID, CostTotal: 611})

	// --- the restart path (#155): NO purge — the rows survive — then the
	// catalog re-push upserts each model by (backend, name), keeping its id. ---
	b2, err := store.EnsureSyntheticBackend(d, "federation: hub 1", store.HubBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, b2.ID, in); err != nil {
		t.Fatal(err)
	}
	if err := store.DisableFedModelsNotIn(d, b2.ID, []string{in.Name}); err != nil {
		t.Fatal(err)
	}

	since := ago(30 * 24 * time.Hour)
	spend := spendOf(t, d, uid, since, "")
	consumed := consumedOf(t, d, uid, since)
	own, local, served := spokeContextMicro(t, d, uid, since)

	// The row is ATTRIBUTED, not a leftover: the reconciliation identity holds.
	// The federation-consumption pass (pass 4) joins models/backends and books
	// the plain row as consumed; the Own and Local columns exclude synthetic
	// backends, so nothing double-counts it. Before #155 the restart had
	// hard-deleted the model row, the join found nothing, and the row sat in
	// the Total column alone (leftover 611).
	if got := spend - (consumed + own + local + served); got != 0 {
		t.Errorf("leftover = %d, want 0 — the materialized row is no longer attributed (#155)", got)
	}
	if consumed != 611 {
		t.Errorf("consumed = %d, want 611 — the row should be booked by the federation-consumption pass", consumed)
	}

	// The contrast that made #155 a defect rather than a policy: a row whose
	// model row is GONE for good is still invisible to the plain pass — but a
	// STAMPED one is charged, because pass 1 reads usage_log alone. The restart
	// used to manufacture exactly these plain rows for every materialized
	// model; now it does not.
	orphan := migratedDB(t)
	orph := fedUser(t, orphan, "spender")
	peerID := int64(7)
	insertFed(t, orphan, &store.UsageEvent{UserID: orph, KeyID: 0,
		ModelID: 999999, FedDirection: "consumed", FedPeerID: &peerID, CostTotal: 200})
	insertFed(t, orphan, &store.UsageEvent{UserID: orph, KeyID: 1,
		ModelID: 999999, CostTotal: 300})
	if got := consumedOf(t, orphan, orph, since); got != 200 {
		t.Errorf("stamped vs plain orphan: consumed = %d, want 200 (only the stamped one is charged — the asymmetry)", got)
	}
}

// contextMicro returns the account's Own, Local and stamped-served cost for
// the window — the three figures that sit beside the ledger in the panel.
func contextMicro(t *testing.T, d *sql.DB, uid int64, since string) (own, local, served int64) {
	t.Helper()
	ownRows, err := store.FedOwnUsageHub(context.Background(), d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ownRows {
		own += e.Counts.CostMicro
	}
	localRows, err := store.FedServerOwnedUsageHub(context.Background(), d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range localRows {
		local += e.Counts.CostMicro
	}
	if err := d.QueryRow(`SELECT COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE user_id=? AND fed_direction='served' AND ts >= ?`, uid, since).Scan(&served); err != nil {
		t.Fatal(err)
	}
	return own, local, served
}

// spokeContextMicro is the same three figures read the way the SPOKE panel
// reads them (FedOwnUsageSpoke / FedServerOwnedUsageSpoke).
func spokeContextMicro(t *testing.T, d *sql.DB, uid int64, since string) (own, local, served int64) {
	t.Helper()
	ownRows, err := store.FedOwnUsageSpoke(context.Background(), d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ownRows {
		own += e.Counts.CostMicro
	}
	localRows, err := store.FedServerOwnedUsageSpoke(context.Background(), d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range localRows {
		local += e.Counts.CostMicro
	}
	if err := d.QueryRow(`SELECT COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE user_id=? AND fed_direction='served' AND ts >= ?`, uid, since).Scan(&served); err != nil {
		t.Fatal(err)
	}
	return own, local, served
}

// The identity is a HUB identity. On a spoke the Own column deliberately
// overlaps the cross-user local traffic the ledger already books as consumed
// (fedown.go's hard rule: same rows, shown as context, never double-entered by
// the column itself), so `consumed + Own` counts those rows twice and the
// arithmetic does not hold at all. Pinned so the doc's role qualifier has a
// fixture behind it — and so nobody "fixes" the spoke column into a second
// copy of the ledger and silently changes what Own means.
func TestReconcile146SpokeOwnOverlapsConsumed(t *testing.T) {
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	spender := fedUser(t, d, "spender")
	k, err := store.CreateKey(d, spender, "laptop-key", "hash", "sk-")
	if err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up", "hosted")
	if err != nil {
		t.Fatal(err)
	}
	since := ago(30 * 24 * time.Hour)
	// One row: the spender using another local account's hardware. The spoke
	// ledger books it as his consumed; the spoke Own column lists it too.
	insertFed(t, d, &store.UsageEvent{UserID: spender, KeyID: k.ID, ModelID: m.ID, CostTotal: 1000})

	spend := spendOf(t, d, spender, since, "")
	consumed := consumedOf(t, d, spender, since)
	own, local, served := spokeContextMicro(t, d, spender, since)
	if consumed == 0 || own == 0 {
		t.Fatalf("fixture degenerate on a spoke: consumed=%d own=%d", consumed, own)
	}
	if spend != 1000 {
		t.Fatalf("spoke Total = %d, want 1000", spend)
	}
	// The overlap is exactly Own: one row, booked once by the ledger and once
	// by the column. So the hub identity's sum overshoots by that much here.
	if got := consumed + own + local + served; got != spend+own {
		t.Errorf("spoke sum = %d, want spend(%d)+own(%d)=%d — Own no longer overlaps what consumed books?",
			got, spend, own, spend+own)
	}
}

// The second legitimate leftover (#146 review): a row stamped `consumed` whose
// serving backend is owned by the row's own user. The ledger drops it from
// BOTH sides (fedstats.go's selfUse guard — folding only the consumed half
// would drive Net negative and could cut an account off /v1 for serving
// itself), and it matches neither Own nor Local (both want a plain row) nor
// stampedServed (it is stamped consumed). So it sits in Total and in no ledger
// column. The live path writes exactly this shape: a spoke→hub request served
// on hub hardware the requester owns keeps the consumed stamp and leaves
// fed_peer_id NULL (proxy.go), so this is not a hypothetical row shape.
func TestReconcile146LeftoverIsStampedSelfUse(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)
	selfBE, err := store.CreateBackendWithOwner(d, "spender-gpu", "http://spender:8080", "", &h.userB)
	if err != nil {
		t.Fatal(err)
	}
	mSelf, err := store.CreateModel(d, selfBE.ID, "up-self", "spender-model")
	if err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: 0, ModelID: mSelf.ID,
		FedDirection: "consumed", FedPeerID: nil, CostTotal: 500})

	spend := spendOf(t, d, h.userB, since, "")
	consumed := consumedOf(t, d, h.userB, since)
	own, local, served := contextMicro(t, d, h.userB, since)
	if spend != 500 {
		t.Fatalf("Total = %d, want 500 (the money is the money)", spend)
	}
	if consumed != 0 {
		t.Errorf("selfUse guard: consumed = %d, want 0 (the row moves neither side of the ledger)", consumed)
	}
	if got := spend - (consumed + own + local + served); got != 500 {
		t.Errorf("leftover = %d, want 500 (a stamped self-use row is Total-only)", got)
	}
}

// The identity is a STORE-level check, not arithmetic a reader can do on the
// panel's columns. The table's Served column is credits derived from OTHER
// users' rows (pass 3 books the backend owner's served from the spender's
// plain row), while the identity's stampedServed is only the rows that carry
// this account's own user_id. Same fixture, two different quantities — so the
// doc must never invite the reader to add the columns up.
func TestReconcile146ServedColumnIsNotStampedServed(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)
	// userB spends on ownerA's backend: pass 3 credits ownerA's Served column
	// — but that row carries userB's user_id, so ownerA's stamped-served sum
	// is nothing.
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.model, CostTotal: 400})

	totals, err := store.FedUserTotals(context.Background(), d, since, "", h.ownerA)
	if err != nil {
		t.Fatal(err)
	}
	var servedCol int64
	for _, e := range totals {
		if e.UserID == h.ownerA {
			servedCol = e.Served.CostMicro
		}
	}
	if servedCol != 400 {
		t.Fatalf("panel Served column for the backend owner = %d, want 400 (pass 3)", servedCol)
	}
	var stamped int64
	if err := d.QueryRow(`SELECT COALESCE(SUM(cost_total),0) FROM usage_log
		WHERE user_id=? AND fed_direction='served' AND ts >= ?`, h.ownerA, since).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped != 0 {
		t.Errorf("stampedServed = %d, want 0 — the fixture no longer separates the two quantities", stamped)
	}
}

// The Total column must not invent a second label for an account the ledger
// already names. Every virtual account is a NEGATIVE user id, so a bare
// users-table lookup calls them all "(deleted user)" while the ledger row
// beside them says "Peer: <org>" or "Federation - <hub>" — two labels for one
// account in one table. The column uses the ledger's own helpers instead.
func TestSpend146VirtualAccountLabels(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)
	// Peering links need the box to be a hub with a federation name (#46).
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "partner-org", "https://relay-b.example", "hp-partnertoken", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.CreateHubConnection(d, "alpha-hub", "https://hub.invalid", "fed-tok", "", true)
	if err != nil {
		t.Fatal(err)
	}
	insertFed(t, d, &store.UsageEvent{UserID: store.PeerLinkVirtualID(link.ID),
		ModelID: h.model, CostTotal: 400})
	insertFed(t, d, &store.UsageEvent{UserID: store.FedConnVirtualID(conn.ID),
		ModelID: h.model, CostTotal: 300})
	insertFed(t, d, &store.UsageEvent{UserID: store.FedVirtualUserID,
		ModelID: h.model, CostTotal: 200})

	all, _, err := store.FedUserSpend(context.Background(), d, since, "", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	label := map[int64]string{}
	for _, e := range all {
		label[e.UserID] = e.User
	}
	want := map[int64]string{
		store.PeerLinkVirtualID(link.ID): "Peer: partner-org",
		store.FedConnVirtualID(conn.ID):  "Federation - alpha-hub",
		store.FedVirtualUserID:           "Federation",
	}
	for id, w := range want {
		if label[id] != w {
			t.Errorf("virtual account %d label = %q, want %q (the ledger's own label)", id, label[id], w)
		}
	}
}

// The scope must be STATED (#146 OCR). `userID == 0` used to mean "every
// account", so a personal call site whose session id had gone to zero answered
// with EVERY account's spend instead of failing — the silent widening
// adminUserIDFilter refuses at the API boundary. users.id is AUTOINCREMENT ≥ 1,
// so a zero can only ever be a bug.
func TestFedUserSpendScopeMustBeStated(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.model, CostTotal: 100})

	all, _, err := store.FedUserSpend(context.Background(), d, "", "", 0, true)
	if err != nil || len(all) == 0 {
		t.Fatalf("admin scope: %d rows, err %v, want the ledger's accounts", len(all), err)
	}
	one, _, err := store.FedUserSpend(context.Background(), d, "", "", h.userB, false)
	if err != nil || len(one) != 1 || one[0].UserID != h.userB {
		t.Fatalf("personal scope: %+v, err %v, want exactly the caller", one, err)
	}
	// The widening itself: a zero personal scope must error and return nothing,
	// never every account's spend.
	rows, _, err := store.FedUserSpend(context.Background(), d, "", "", 0, false)
	if err == nil {
		t.Errorf("zero personal scope returned %d rows and no error (the silent widening)", len(rows))
	}
	if len(rows) != 0 {
		t.Errorf("zero personal scope returned %d rows, want none alongside the error", len(rows))
	}
	// The contradiction is refused for the same reason: the two halves of the
	// scope must agree, or a caller can ask for one account and get the box.
	if got, _, err := store.FedUserSpend(context.Background(), d, "", "", h.userB, true); err == nil {
		t.Errorf("allUsers=true with userID=%d returned %d rows and no error", h.userB, len(got))
	}
}

// The buckets come back in the SQL TEXT order of the cast id ("1", "10", "11",
// "2", …), and the panel renders the list in the order it arrives. The store
// sorts by the parsed id so no caller has to remember to (#146 OCR).
func TestFedUserSpendSortedByAccountID(t *testing.T) {
	d := migratedDB(t)
	// Eleven accounts: 1..11, so the text order (1,10,11,2,…) and the numeric
	// order (1,2,…,10,11) genuinely disagree.
	for i := 0; i < 11; i++ {
		u := fedUser(t, d, "spender-"+strconv.Itoa(i))
		insertFed(t, d, &store.UsageEvent{UserID: u, ModelID: 1, CostTotal: int64(10 + i)})
	}
	rows, truncated, err := store.FedUserSpend(context.Background(), d, "", "", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("fixture hit the bucket cap")
	}
	if len(rows) != 11 {
		t.Fatalf("rows = %d, want 11", len(rows))
	}
	for i := 1; i < len(rows); i++ {
		if rows[i-1].UserID >= rows[i].UserID {
			t.Errorf("entries not sorted by id: %d before %d at %d (the SQL text order leaked out)",
				rows[i-1].UserID, rows[i].UserID, i)
		}
	}
	if rows[0].UserID != 1 || rows[1].UserID != 2 || rows[9].UserID != 10 {
		got := make([]int64, 0, len(rows))
		for _, e := range rows {
			got = append(got, e.UserID)
		}
		t.Errorf("order = %v, want 1,2,…,10,11", got)
	}
}
