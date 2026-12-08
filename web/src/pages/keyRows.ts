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

/** React `key` for one cell action's ConfirmButton, namespaced by the action.
 *
 *  The key exists so the button remounts when the row guard lands: an arm made
 *  before the guard arrived must not survive it (disabled clears the button, not
 *  the arm). Being unique is only half the job — the keys must also be disjoint
 *  **between actions**. Revoke and Delete share one cell and exactly one of them
 *  renders, so a live→revoked transition hands React `[Revoke, -, -]` and asks
 *  for `[-, Delete, -]`: matching those children by key, an identical key plus
 *  an identical component type makes React reuse the old fiber instead of
 *  mounting a new one, and the reused fiber keeps its armed state. An armed
 *  Revoke would surface as an armed **Delete** — one click from a permanent
 *  purge, bounded only by ConfirmButton's own auto-disarm window (#148 review).
 *  Prefixing with the action makes the two key sets disjoint, so that
 *  transition always remounts. Disjointness only has to hold among siblings of
 *  one cell (React scopes keys to the array), so the same action prefix may
 *  legitimately appear in the servers table too.
 *
 *  The servers cell has that same shape with a different pair (#180): Rotate
 *  token became a ConfirmButton, so 'rotate' joins the union — one cell, both
 *  buttons armable, and a Rotate arm must not survive onto Delete any more than
 *  a Revoke arm survives onto Delete above.
 *
 *  The admin Federation page's servers row is the same cell again (#181 sweep)
 *  and calls this helper with its own guard vocabulary: its row guard is one
 *  boolean over three pending tags rather than a per-action map, so it passes
 *  'busy' where Keys.tsx passes the in-flight action's name. Only the guard's
 *  spelling differs — the rule is the same, and it is the half of the pattern an
 *  earlier pass of #181 left behind when it copied the Keys page: the guard was
 *  wired to `disabled` but not into the key, so the arm outlived it. */
export function confirmKey(
  action: 'revoke' | 'delete' | 'rotate',
  guard: string | undefined,
): string {
  return `${action}-${guard ?? 'idle'}`;
}
