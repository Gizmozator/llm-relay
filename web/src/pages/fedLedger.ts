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
 * The Local entries for accounts the fairness table does NOT show — the
 * local-only accounts (ticket #29 review): their own-hardware usage must
 * still get a Local figure in every panel state, so the panel renders these
 * as a summary table below the ledger, or in place of it when the ledger is
 * empty (the no-fed-activity state). Entries whose account is already a
 * table row are dropped — that row carries their Local cells.
 */
export function localSummaryRows<L extends { user_id: number }>(
  local: L[],
  tableUserIds: Iterable<number>,
): L[] {
  const shown = new Set(tableUserIds);
  return local.filter((l) => !shown.has(l.user_id));
}
