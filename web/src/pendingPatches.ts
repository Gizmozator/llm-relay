// The poll/PATCH race fix (#144 review). AdminModels keeps a local copy of
// the catalog and re-syncs it whenever the health poll's fresh list arrives,
// so a field commit merges its PATCH answer instead of reloading (which would
// clobber the table). But a poll whose fetch RACED a PATCH lands a snapshot
// from before the edit, and that re-sync would silently revert the row the
// admin just changed — for up to one poll interval. These helpers hold each
// confirmed PATCH and reconcile it against fresh lists: re-apply ONLY the
// patched fields (the health stamp and untouched fields still flow from the
// server), and retire the entry as soon as it can no longer protect anything —
// the fresh list reflects it, the model left the list, or the entry aged out
// (PENDING_TTL_MS). The age cap is what keeps a field the server changes again
// after our PATCH (normalization, another admin) winning eventually: the
// client never pins a row forever.
import type { CatalogModel } from './api';
import type { PatchableKey } from './components/ModelCells';

/** One confirmed PATCH: the server's post-edit row, the fields it touched, and
 *  when the confirmation landed. */
export interface PendingEdit {
  /** The PATCH response row. It carries no health stamp (online/draining), so
   *  reconciling it never masks a badge change. */
  row: CatalogModel;
  /** The patched field names — PatchableKey, so every key exists on BOTH the
   *  row and the PATCH body: a renamed or catalog-less field is a compile
   *  error here, never a silently blanked cell. Re-applied and
   *  retirement-checked field by field, so a concurrent change elsewhere is
   *  never reverted. */
  keys: PatchableKey[];
  /** Epoch ms of the confirming PATCH — the age cap's clock. Restarted on
   *  every edit to the same model, so rapid successive edits stay protected. */
  heldAt: number;
}

/** How long a confirmed PATCH is held against fresh lists before the server
 *  is authoritative again. Must stay well above the catalog poll interval
 *  (10s in AdminModels): a list can have been fetched a full interval before
 *  the PATCH and still arrive after it, so the cap only expires once two full
 *  intervals have passed and every list seen from then on is guaranteed
 *  post-PATCH. */
export const PENDING_TTL_MS = 30_000;

// Patched fields include id lists and modality arrays, which a fresh list
// rebuilds — comparing by reference would call a caught-up server "stale"
// forever and never retire the entry. Compare array contents instead.
function sameValue(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((x, i) => x === b[i]);
  }
  return a === b;
}

/** Reconcile a freshly fetched catalog list against the pending confirmed
 *  PATCHes. Returns the rows to render and the pending ids to retire: those
 *  the fresh list already reflects, those whose model left the list, and those
 *  at or past ttlMs old (now − heldAt) — past the cap the fresh list is
 *  guaranteed post-PATCH, so its value flows through untouched. */
export function mergePendingPatches(
  fresh: CatalogModel[],
  pending: ReadonlyMap<number, PendingEdit>,
  now: number,
  ttlMs: number,
): { rows: CatalogModel[]; retired: number[] } {
  const rows: CatalogModel[] = [];
  const retired: number[] = [];
  const present = new Set<number>();
  for (const m of fresh) {
    present.add(m.id);
    const p = pending.get(m.id);
    if (!p) {
      rows.push(m);
      continue;
    }
    const reflected = p.keys.every((k) => sameValue(m[k], p.row[k]));
    if (reflected || now - p.heldAt >= ttlMs) {
      retired.push(m.id); // caught up (or capped) — stop reconciling this row
      rows.push(m);
      continue;
    }
    // The list raced the PATCH: restore the edited fields over the fresh row,
    // leaving its health stamp and every untouched field as the server has them.
    const restored: CatalogModel = { ...m };
    for (const k of p.keys) Object.assign(restored, { [k]: p.row[k] });
    rows.push(restored);
  }
  // A model deleted (or renamed out of the list) mid-edit drops its entry too.
  for (const id of pending.keys()) {
    if (!present.has(id)) retired.push(id);
  }
  return { rows, retired };
}

/** Drop the `released` keys from the pending entry for `id` — a server-side
 *  action just rewrote them (re-detect re-seeds the modality pair; a price
 *  accept applies the provider's proposal), so the fresh list's values must
 *  flow through instead of being pinned for the TTL. The entry survives with
 *  its remaining held keys and is removed once the last one is released; other
 *  ids and the held keys are never touched. Returns the SAME map when there is
 *  nothing to release (no entry for the id, or none of its keys were rewritten)
 *  so callers can skip a state update. (#144 review, ocr round 2 #9.) */
export function releasePendingKeys(
  pending: ReadonlyMap<number, PendingEdit>,
  id: number,
  released: readonly PatchableKey[],
): ReadonlyMap<number, PendingEdit> {
  const held = pending.get(id);
  if (held === undefined) return pending;
  const keys = held.keys.filter((k) => !released.includes(k));
  if (keys.length === held.keys.length) return pending; // the action rewrote nothing this entry holds
  const next = new Map(pending);
  if (keys.length === 0) next.delete(id);
  else next.set(id, { ...held, keys });
  return next;
}