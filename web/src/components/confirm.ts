/**
 * The identity a `ConfirmButton`'s arm belongs to, kept in a pure leaf module
 * beside the component that consumes it (#197) so `node --test` can run it and
 * so the rule lives with the component rather than in whichever page discovered
 * it first. It used to live in `pages/keyRows.ts`, where only the Keys page
 * reached it and every other call site never saw it.
 */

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
