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
	"testing"
	"time"

	"llm-relay/internal/store"
)

// hub146 is the reported deployment at store level: a backend owned by user A
// (the hub admin) with a model and a single-member group on it, and user B who
// has both his own API key on the hub and a peer (spoke) registration.
type hub146 struct {
	d      *sql.DB
	ownerA int64 // the hub admin: owns the serving backend
	userB  int64 // the consumer: own key + owns the spoke
	keyB   int64 // B's own API key id (direct traffic)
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
	rows, err := store.FedUserSpend(context.Background(), d, since, until, uid)
	if err != nil {
		t.Fatal(err)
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
	totals, err := store.FedUserTotals(d, since, "", uid)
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

	all, err := store.FedUserSpend(context.Background(), d, since, "", 0)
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
	scoped, err := store.FedUserSpend(context.Background(), d, since, "", h.userB)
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
// stampedServed is the one legitimate exclusion: rows carrying this user's
// user_id that are the CREDIT side of the double entry (the hub's mirror of
// traffic his own spoke hardware served). They are not his spend, so they
// never enter consumed — and the Total column counts them, which is exactly
// the difference the reader used to have to guess at.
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

	rows := []store.UsageEvent{
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.model, CostTotal: directMicro},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "consumed", CostTotal: forwardedMicro},
		{UserID: h.userB, KeyID: h.keyB, ModelID: h.member, ModelRequ: "pool", CostTotal: 40},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mOwn.ID, CostTotal: 60},
		{UserID: h.userB, KeyID: h.keyB, ModelID: mSrv.ID, CostTotal: 70},
		{UserID: h.userB, KeyID: 0, ModelID: h.model, FedDirection: "served",
			FedPeerID: &peerID, CostTotal: 80},
	}
	for i := range rows {
		insertFed(t, d, &rows[i])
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
}

// The leftover, named: a row whose model row was hard-deleted is billed in the
// Total column (Usage bills it) but is invisible to every join-based ledger
// pass, so the columns no longer add up and the difference is exactly that
// row. This is a real, separate defect — pinned here so the follow-up ticket's
// fix flips this test rather than drifting silently.
func TestReconcile146LeftoverIsTheDanglingRow(t *testing.T) {
	h := setupHub146(t)
	d := h.d
	since := ago(30 * 24 * time.Hour)
	peerID := h.peerB

	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: h.model, CostTotal: 1000})
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: 0,
		ModelID: h.model, FedDirection: "served", FedPeerID: &peerID, CostTotal: 80})
	insertFed(t, d, &store.UsageEvent{UserID: h.userB, KeyID: h.keyB,
		ModelID: 999999, CostTotal: 611}) // the model row is gone

	spend := spendOf(t, d, h.userB, since, "")
	consumed := consumedOf(t, d, h.userB, since)
	own, local, served := contextMicro(t, d, h.userB, since)

	if got := spend - (consumed + own + local + served); got != 611 {
		t.Errorf("leftover = %d, want 611 (exactly the dangling row)", got)
	}
	// The asymmetry that makes it a defect rather than a policy: the SAME
	// dangling row, once stamped and once plain. Pass 1 reads usage_log alone
	// and charges the stamped one; only the plain row is lost.
	stamped := setupHub146(t)
	insertFed(t, stamped.d, &store.UsageEvent{UserID: stamped.userB, KeyID: 0,
		ModelID: 999999, FedDirection: "consumed", FedPeerID: &peerID, CostTotal: 200})
	insertFed(t, stamped.d, &store.UsageEvent{UserID: stamped.userB, KeyID: stamped.keyB,
		ModelID: 999999, CostTotal: 300})
	if got := consumedOf(t, stamped.d, stamped.userB, since); got != 200 {
		t.Errorf("stamped vs plain orphan: consumed = %d, want 200 (only the stamped one is charged — the asymmetry)", got)
	}
}

// contextMicro returns the account's Own, Local and stamped-served cost for
// the window — the three figures that sit beside the ledger in the panel.
func contextMicro(t *testing.T, d *sql.DB, uid int64, since string) (own, local, served int64) {
	t.Helper()
	ownRows, err := store.FedOwnUsageHub(d, since, "", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ownRows {
		own += e.Counts.CostMicro
	}
	localRows, err := store.FedServerOwnedUsageHub(d, since, "", uid)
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
