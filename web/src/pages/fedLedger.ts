// Pure decision logic for the hub fairness ledger (ticket #13), extracted
// from AdminFederation.tsx so `node --test` can pin it (the same seam as
// usageKey.ts — no imports, so Node's type stripping runs it directly).
// The ledger counts cross-account traffic (cross-peer flows and local
// traffic on another account's hardware), so an account whose window usage
// is attributable to nobody else — self-use or ownerless backends only — is
// absent from it by design. The UI must say "nothing to attribute between
// accounts — their usage is on the Usage page" rather than show a blank that
// reads as a bug, and must keep that state apart from "no data at all".
//
// The Total column (#146) added a THIRD list the panel must know about: an
// account can have spend the ledger books nowhere and that Own/Local do not
// cover either (federation-stamped rows the fold exempts, rows whose model
// row is gone — #155). A state function that only sees two lists computes that
// row and then discards it while claiming there is no usage at all.

/** The four honest states of the hub fairness panel. */
export type FedLedgerState = 'rows' | 'no-fed-activity' | 'spend-only' | 'no-usage';

/**
 * Decide the fairness panel's state from the three lists the hub stats
 * payload carries: ledger rows (accounts with cross-account traffic),
 * unattributable accounts (usage on their own or ownerless backends only),
 * and the accounts with actual spend in the window (#146). Ledger rows win: a
 * user with both is already in the table. Spend last: it never invents a
 * "nothing at all" out of accounts that demonstrably paid for something, and
 * it never replaces the richer local-only explanation, whose summary rows
 * already carry the spend figure.
 */
export function fedLedgerState(ledgerRows: number, localOnly: number, spendRows: number): FedLedgerState {
  if (ledgerRows > 0) return 'rows';
  if (localOnly > 0) return 'no-fed-activity';
  if (spendRows > 0) return 'spend-only';
  return 'no-usage';
}

/** "alice (12 req)" — one local-only account inside the explanation list. */
export function localOnlyLabel(r: { user: string; counts: { requests: number } }): string {
  return `${r.user} (${r.counts.requests} req)`;
}

/**
 * The summary rows for accounts the fairness table does NOT show — built from
 * THREE context lists (#56, plus the Total column's list from #146):
 *
 *  - `own`: what each account consumed on hardware it owns itself;
 *  - `local`: what it consumed on server-owned capacity;
 *  - `spend`: what it actually spent in the window (the Usage page's figure).
 *
 * Every account in any of the three that is not already a table row gets ONE
 * row here, with `null` in the columns that do not carry it — so own-hardware,
 * server-owned and actual-spend figures all appear in every panel state, in
 * place of the ledger when the ledger is empty. Entries whose account IS a
 * table row are dropped: that row carries their Own, Local and Total cells.
 * First-seen order is kept (own, then local, then spend); `own` and `local`
 * arrive sorted by username and `spend` sorted by account id (#146), so the
 * block is grouped by list, not globally sorted. (#56: this replaced
 * localSummaryRows, which merged only the old single "Local" list.)
 *
 * `spend` has no default on purpose (#146 OCR): a call site that forgets it
 * must fail to compile, not silently drop the whole Total column.
 */
export function contextSummaryRows<C>(
  own: { user_id: number; user: string; counts: C }[],
  local: { user_id: number; user: string; counts: C }[],
  tableUserIds: Iterable<number>,
  spend: { user_id: number; user: string; counts: C }[],
): { user_id: number; user: string; own: C | null; local: C | null; spend: C | null }[] {
  const shown = new Set(tableUserIds);
  const byId = new Map<
    number,
    { user_id: number; user: string; own: C | null; local: C | null; spend: C | null }
  >();
  for (const e of own) {
    if (shown.has(e.user_id)) continue;
    byId.set(e.user_id, { user_id: e.user_id, user: e.user, own: e.counts, local: null, spend: null });
  }
  for (const e of local) {
    if (shown.has(e.user_id)) continue;
    const row = byId.get(e.user_id);
    if (row) row.local = e.counts;
    else byId.set(e.user_id, { user_id: e.user_id, user: e.user, own: null, local: e.counts, spend: null });
  }
  // The Total column (#146) has to reach these rows too: an account the
  // ledger cannot place is exactly the account whose money the reader is
  // left guessing about. That includes an account the OTHER lists do not
  // carry either — spend-only (the ledger folded nothing, Own/Local had
  // nothing, yet the account clearly paid for something): dropping it would
  // make the panel's own Total silently absent, the exact gap this fold
  // exists to close. Accounts with a ledger row are skipped: that row
  // carries their Total.
  for (const e of spend) {
    if (shown.has(e.user_id)) continue;
    const row = byId.get(e.user_id);
    if (row) row.spend = e.counts;
    else byId.set(e.user_id, { user_id: e.user_id, user: e.user, own: null, local: null, spend: e.counts });
  }
  return [...byId.values()];
}
