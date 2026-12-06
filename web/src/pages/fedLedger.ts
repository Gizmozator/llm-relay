// Pure decision logic for the hub fairness ledger (ticket #13), extracted
// from AdminFederation.tsx so `node --test` can pin it (the same seam as
// usageKey.ts — no imports, so Node's type stripping runs it directly).
// The ledger counts cross-account traffic (cross-peer flows and local
// traffic on another account's hardware), so an account whose window usage
// is attributable to nobody else — self-use or ownerless backends only — is
// absent from it by design. The UI must say "nothing to attribute between
// accounts — their usage is on the Usage page" rather than show a blank that
// reads as a bug, and must keep that state apart from "no data at all".

/** The three honest states of the hub fairness panel. */
export type FedLedgerState = 'rows' | 'no-fed-activity' | 'no-usage';

/**
 * Decide the fairness panel's state from the two lists the hub stats
 * payload carries: ledger rows (accounts with cross-account traffic) and
 * unattributable accounts (usage on their own or ownerless backends only).
 * Ledger rows win: a user with both is already in the table.
 */
export function fedLedgerState(ledgerRows: number, localOnly: number): FedLedgerState {
  if (ledgerRows > 0) return 'rows';
  if (localOnly > 0) return 'no-fed-activity';
  return 'no-usage';
}

/** "alice (12 req)" — one local-only account inside the explanation list. */
export function localOnlyLabel(r: { user: string; counts: { requests: number } }): string {
  return `${r.user} (${r.counts.requests} req)`;
}

/**
 * The Own/Local entries for accounts the fairness table does NOT show — the
 * local-only accounts (ticket #29 review): their own-hardware and
 * server-owned usage must still get figures in every panel state, so the
 * panel renders these as a summary table below the ledger, or in place of
 * it when the ledger is empty (the no-fed-activity state). Entries whose
 * account is already a table row are dropped — that row carries their Own
 * and Local cells. One row per account across BOTH lists (a local-only
 * account may appear in either or both), first-seen order kept (both lists
 * arrive sorted by username). (#56: this replaced localSummaryRows, which
 * merged only the old single "Local" list.)
 */
export function contextSummaryRows<C>(
  own: { user_id: number; user: string; counts: C }[],
  local: { user_id: number; user: string; counts: C }[],
  tableUserIds: Iterable<number>,
  spend: { user_id: number; user: string; counts: C }[] = [],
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
