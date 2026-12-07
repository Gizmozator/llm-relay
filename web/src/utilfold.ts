// #158 — fold the utilization rows so a member renders as a sub-row under its
// group instead of a second peer series for the same traffic.
//
// The server annotates each member row with the group it belongs to (`group`).
// This fold reorders the rows so each group row is immediately followed by its
// member rows (indented), and it NEVER sums: the parent shows the group's own
// figure and the children stay individual readings. Summing a group's members
// would double-count exactly the way #165 did for busy time — the group's
// UtilizationPct is already the MAX per-member load, not a total.
//
// Pure (no DOM): the repo's web suite is `node --test`, so the rule is pinned
// here and the page wiring is pinned at source level in utilfold.test.ts.

import type { LiveUtil } from './api';

export interface FoldedSeries {
  /** Display label; a folded member row carries the tree-branch prefix that
   *  marks it as a child of the group row above it. */
  label: string;
  /** The row's OWN values, untouched — never a sum of its children. */
  values: number[];
  /** True for a member row folded under its group row. */
  child?: boolean;
}

// Marks a folded member row as a child of the group row it sits under.
// Exported so the test pins the label without re-typing the glyph.
export const CHILD_PREFIX = '└─ ';

export function foldUtil(rows: LiveUtil[]): FoldedSeries[] {
  // A row folds under its group only when: it carries a group annotation, that
  // group is not the row itself (a row whose name IS the group name is the
  // pool's own row, never a child of itself), and the group is actually
  // present as a row in this payload. An orphan member — its group emitted no
  // row in this window (no completed work under the group name) — has no
  // parent to nest under, so it stays a top-level row rather than vanishing.
  const names = new Set(rows.map((r) => r.model));
  const isChild = (r: LiveUtil) =>
    Boolean(r.group) && r.group !== r.model && names.has(r.group as string);

  // Children grouped by parent, each group in input order.
  const childrenByParent = new Map<string, LiveUtil[]>();
  for (const r of rows) {
    if (!isChild(r)) continue;
    const list = childrenByParent.get(r.group as string) ?? [];
    list.push(r);
    childrenByParent.set(r.group as string, list);
  }

  const out: FoldedSeries[] = [];
  for (const r of rows) {
    if (isChild(r)) continue; // emitted right after its parent, not here
    // A group row or a standalone row: its OWN figure first, then its members.
    out.push({ label: r.model, values: r.values });
    for (const c of childrenByParent.get(r.model) ?? []) {
      out.push({ label: CHILD_PREFIX + c.model, values: c.values, child: true });
    }
  }
  return out;
}
