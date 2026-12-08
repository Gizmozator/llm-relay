// The My keys list policy (#148), kept out of Keys.tsx so `node --test` can
// run it: which rows the table shows, in which order, and whether the table is
// empty because there is nothing or only because revoked rows are hidden — the
// difference between a calm "no active keys" line and a "No API keys yet" lie.
import type { ApiKey } from '../api';

export interface KeyListView {
  /** Rows to render: live keys first, revoked last. The server already orders
   *  them this way (store.ListKeys); this re-applies it so the page cannot
   *  depend on a response that changed underneath it. */
  rows: ApiKey[];
  /** How many of the caller's keys are revoked — the "show revoked (N)" count,
   *  and the reason the toggle stays visible while the table itself is empty. */
  revoked: number;
  /** True when nothing renders only because revoked rows are hidden. */
  allHidden: boolean;
}

/** Order + visibility for one render of the table. Revoked keys are hidden by
 *  default (that is the whole point of the ticket: the list stopped growing
 *  out of sight) but the count is always reported, so nothing vanishes without
 *  the page saying so. */
export function keyListView(keys: ApiKey[], showRevoked: boolean): KeyListView {
  // Stable sort on the revoked flag: Array.prototype.sort is stable, so the
  // server's creation order survives inside each half and only the two groups
  // swap places.
  const sorted = [...keys].sort(
    (a, b) => Number(a.revoked_at !== null) - Number(b.revoked_at !== null),
  );
  const revoked = sorted.filter((k) => k.revoked_at !== null).length;
  const rows = showRevoked ? sorted : sorted.filter((k) => k.revoked_at === null);
  return { rows, revoked, allHidden: rows.length === 0 && revoked > 0 };
}

/** Whether a revoked row may be removed for good: the server owns this verdict
 *  (has_usage is the same predicate its purge guard uses), the page only
 *  renders it. */
export function keyDeletable(k: ApiKey): boolean {
  return k.revoked_at !== null && !k.has_usage;
}
