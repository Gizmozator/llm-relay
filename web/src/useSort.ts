// Sort state for the dashboard's tables (#189). Every table here renders a
// feed that a 10 s poll replaces wholesale (`useLoad` sets a brand-new array
// on every tick), so a sort that lives next to the data — or that is derived
// from the array it is given — resets under the operator's hands on every
// poll. This hook owns the choice as React STATE and applies it to whatever
// list the page hands it, so the page sorts the DERIVED list (merged rows,
// filtered rows) rather than the raw feed, and the chosen order survives the
// tick.
//
// The three pieces are exported separately on purpose: `sortRows`,
// `nextSortState` and `ariaSortOf` are the whole contract (comparator
// totality, the click cycle, the announced direction) and a test can call
// them directly; `useSort` is the thin React wiring around them, and
// useSort189.test.ts runs that real body against a fake React.
import { useMemo, useState } from 'react';

/** The two directions a column can be read in. */
export type SortDir = 'asc' | 'desc';

/** The values `aria-sort` may take on a header cell (the ARIA enumeration;
 *  'other' exists for tables this hook does not drive). */
export type AriaSort = 'none' | 'ascending' | 'descending';

/** How a column's values compare: numbers as numbers, names as names. */
export type SortType = 'number' | 'text';

/** What a column may read off a row. `null`/`undefined` (and a value a
 *  number column cannot read) means "this row has no value here". */
export type SortValue = string | number | boolean | null | undefined;

/** One sortable column: its id, how its values compare, and the direction a
 *  first click on it gets (ascending unless the column says otherwise). */
export interface SortColumn<T> {
  key: string;
  type: SortType;
  value: (row: T) => SortValue;
  defaultDir?: SortDir;
}

/** The hook's state: which column, and whether it is reversed. `desc` is a
 *  boolean rather than a union so the state initializer needs no assertion. */
export interface SortState {
  key: string;
  desc: boolean;
}

/** What a page gets back: the rows in the chosen order, plus what a header
 *  needs to announce and to change the order. */
export interface SortHandle<T> {
  /** The rows in the operator's order. A page renders THIS, never the feed
   *  it passed in. */
  rows: T[];
  key: string;
  dir: SortDir;
  /** The `aria-sort` value for one header cell: 'none' for every column that
   *  is not the active one, and for a key that is not a column at all (an
   *  unknown key sorts nothing, so it must announce nothing). */
  ariaSort: (key: string) => AriaSort;
  /** Header click: a new column starts at its default direction, the active
   *  column reverses. */
  toggle: (key: string) => void;
}

/**
 * The comparator's total order over one column (see the hook's docs for the
 * rules). Returns a NEW array — the caller's feed is never reordered in
 * place, because that feed is `useLoad`'s state and mutating it would make
 * the next render's diff meaningless.
 */
export function sortRows<T>(
  rows: readonly T[],
  state: SortState,
  columns: readonly SortColumn<T>[],
  identity: (row: T) => string | number,
): T[] {
  const copy = rows.slice();
  const col = columns.find((c) => c.key === state.key);
  // An unknown key is a wiring mistake, not a crash: the feed order stands.
  if (col === undefined) return copy;
  const numeric = col.type === 'number';
  const sign = state.desc ? -1 : 1;
  // A number column reads booleans as 0/1 (off before on); anything else that
  // is not a finite number — a string, NaN, Infinity — is not a number and
  // counts as missing rather than being coerced into a wrong comparison.
  const asNumber = (v: SortValue): number => (typeof v === 'boolean' ? (v ? 1 : 0) : (v as number));
  const isMissing = (v: SortValue): boolean =>
    v === null || v === undefined || (numeric && !Number.isFinite(asNumber(v)));
  // The last resort, and the reason the order survives a poll: equal values
  // fall back to a stable per-row identity, never to the order the rows
  // arrived in. A stable sort alone would reshuffle equal rows every time the
  // server sent the same set in a different order.
  const cmpId = (a: T, b: T): number => {
    const x = identity(a);
    const y = identity(b);
    if (typeof x === 'number' && typeof y === 'number') return x - y;
    const sx = String(x);
    const sy = String(y);
    return sx < sy ? -1 : sx > sy ? 1 : 0;
  };
  const cmp = (a: T, b: T): number => {
    const av = col.value(a);
    const bv = col.value(b);
    const am = isMissing(av);
    const bm = isMissing(bv);
    // Missing values sort LAST in BOTH directions: flipping the direction
    // must not move the rows that have nothing to compare, or every empty
    // cell jumps to the top of the table on the second click.
    if (am && bm) return cmpId(a, b);
    if (am) return 1;
    if (bm) return -1;
    // Numbers compare as numbers (9 before 10); names compare with
    // localeCompare, so "alpha" precedes "Beta" and model-2 precedes
    // model-10 instead of falling back to code-point order. The locale is
    // pinned to 'en' rather than left `undefined`: an undefined locale collates
    // against each visitor's browser default, so the same catalog sorted `ä`
    // after `z` in a `sv`/`fi` browser and with `a` in `de`/`en` — two operators
    // saw two orders for one column. 'en' is the conventional collation for these
    // ASCII technical names and is stable across every browser and ICU build.
    const base = numeric
      ? (() => {
          const x = asNumber(av);
          const y = asNumber(bv);
          return x < y ? -1 : x > y ? 1 : 0;
        })()
      : String(av).localeCompare(String(bv), 'en', { numeric: true, sensitivity: 'base' });
    if (base !== 0) return sign * base;
    return cmpId(a, b);
  };
  copy.sort(cmp);
  return copy;
}

/** Columns as the state machine sees them: an id and an optional default. */
type SortKeys = readonly Pick<SortColumn<unknown>, 'key' | 'defaultDir'>[];

/** The click cycle: a column that is not the active one becomes active at its
 *  own default direction; the active one reverses. Two states per column and
 *  nothing else — a third click that quietly re-sorted to something else is
 *  what makes a sortable table impossible to read. */
export function nextSortState(prev: SortState, nextKey: string, columns: SortKeys): SortState {
  if (prev.key !== nextKey) {
    const col = columns.find((c) => c.key === nextKey);
    return { key: nextKey, desc: col?.defaultDir === 'desc' };
  }
  return { key: prev.key, desc: !prev.desc };
}

/** The state a page mounts with: the initial column at ITS default direction,
 *  so a table whose natural order is newest-first (History) starts there
 *  instead of flipping to oldest-first on the first render. */
export function initialSortState(initialKey: string, columns: SortKeys): SortState {
  return nextSortState({ key: '', desc: false }, initialKey, columns);
}

/** What the header cell of `key` announces: the active column says which way
 *  it reads, every other column says 'none'. */
export function ariaSortOf(state: SortState, key: string): AriaSort {
  if (state.key !== key) return 'none';
  return state.desc ? 'descending' : 'ascending';
}

/**
 * `useSort(rows, initialKey, columns, identity)` — the operator's chosen
 * order over a list, kept in state so a poll cannot reset it.
 *
 * - `rows` is the list to order: the page's DERIVED rows (after the pending-
 *   patch merge and after the #190 filter), never the raw feed.
 * - `columns` must be referentially stable across renders (a module-level
 *   constant); a fresh array literal per render only costs a re-sort, but the
 *   constant is free.
 * - `identity` is REQUIRED and must be unique per row (the model id, the
 *   request id, the name). It is the comparator's last tie-break, and it is
 *   what makes the order a total order instead of "whatever order the rows
 *   happened to arrive in".
 */
export function useSort<T>(
  rows: readonly T[],
  initialKey: string,
  columns: readonly SortColumn<T>[],
  identity: (row: T) => string | number,
): SortHandle<T> {
  const [state, setState] = useState(initialSortState(initialKey, columns));
  return {
    rows: useMemo(() => sortRows(rows, state, columns, identity), [rows, state, columns, identity]),
    key: state.key,
    dir: state.desc ? 'desc' : 'asc',
    ariaSort: (key) => (columns.some((c) => c.key === key) ? ariaSortOf(state, key) : 'none'),
    toggle: (next) => setState((prev) => nextSortState(prev, next, columns)),
  };
}
