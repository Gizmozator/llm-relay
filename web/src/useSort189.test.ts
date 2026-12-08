// Behaviour pins for #189 (sortable tables). The runner has no DOM and cannot
// import a .tsx page, so this file does what usePoll188.test.ts does for the
// poll hook: it reads the REAL body of `useSort` out of useSort.ts and runs it
// through `new Function` with a fake React (slot-based useState, dep-diffing
// useMemo) and the REAL `sortRows` / `nextSortState` / `ariaSortOf` /
// `initialSortState` imported from the same module. Nothing here restates the
// sorting: a hook that resets its state when the feed changes, a comparator
// that is not a total order, or an aria-sort that stops tracking the direction
// all die in these tests, and a page that stops rendering the sorted list dies
// in pages/sortWiring189.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { ariaSortOf, initialSortState, nextSortState, sortRows } from './useSort.ts';
import type { SortColumn } from './useSort.ts';

const hookSrc = readFileSync(new URL('./useSort.ts', import.meta.url), 'utf8');

/** The body of `useSort`, brace-matched out of the source. It is deliberately
 *  plain JS, so the only thing between the file and the harness is the slice
 *  itself — the assertion below says out loud that the harness is running the
 *  shipped code rather than a model of it. */
const hookBody = (): string => {
  const at = hookSrc.indexOf('export function useSort');
  assert.ok(at > 0, 'useSort is still an exported function in useSort.ts');
  const sig = hookSrc.indexOf('): SortHandle<T> {', at);
  assert.ok(sig > at, 'useSort still ends its signature with `): SortHandle<T> {`');
  const open = hookSrc.indexOf('{', sig + 1);
  let depth = 0;
  let end = -1;
  for (let i = open; i < hookSrc.length; i++) {
    if (hookSrc[i] === '{') depth += 1;
    else if (hookSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > open, 'useSort is brace-balanced');
  const body = hookSrc.slice(open + 1, end);
  assert.ok(
    !/:\s*(void|unknown|boolean|number|string|SortState|SortValue|AriaSort|SortDir)\b/.test(body),
    'useSort body is no longer plain JS — update the extraction',
  );
  return body;
};

const body = hookBody();

interface Row {
  id: number;
  name: string;
  price: number | null | undefined;
  speed: number | null;
}

const COLUMNS: SortColumn<Row>[] = [
  { key: 'name', type: 'text', value: (m) => m.name },
  { key: 'price', type: 'number', value: (m) => m.price },
  { key: 'speed', type: 'number', defaultDir: 'desc', value: (m) => m.speed },
];

// Stable across renders, exactly as the pages pass a module-level identity: a
// fresh closure per render would make the hook's memo miss every time and hide
// an incomplete dependency list from every test here.
const ID = (r: Row): number => r.id;

const row = (
  id: number,
  name: string,
  price: number | null | undefined,
  speed: number | null = null,
): Row => ({
  id,
  name,
  price,
  speed,
  backend_name: 'gpu1',
  upstream_model: `${name}-up`,
});

interface Handle {
  rows: Row[];
  key: string;
  dir: string;
  ariaSort: (key: string) => string;
  toggle: (key: string) => void;
}

/**
 * Mount the real hook body against fake React: `useState` is a slot list (the
 * same slot comes back at the same position on every render, and a setter
 * writes through to the next render), `useMemo` caches on a positional slot
 * and recomputes only when its deps change — which is what makes the poll trap
 * visible: a hook that re-derived its state from the array it was handed would
 * lose the operator's choice the moment the poll replaced it.
 */
const mount = (): { render: (rows: Row[], initialKey?: string) => Handle; renders: () => number } => {
  const slots: Array<{ value: unknown }> = [];
  const memos: Array<{ deps: readonly unknown[]; value: unknown } | null> = [];
  let cursor = 0;
  let memoCursor = 0;
  let renders = 0;

  const useState = (init: unknown): [unknown, (u: unknown) => void] => {
    const i = cursor++;
    if (!slots[i]) {
      slots[i] = { value: typeof init === 'function' ? (init as () => unknown)() : init };
    }
    const set = (updater: unknown): void => {
      const prev = slots[i].value;
      slots[i].value = typeof updater === 'function' ? (updater as (p: unknown) => unknown)(prev) : updater;
    };
    return [slots[i].value, set];
  };

  const useMemo = (fn: () => unknown, deps: readonly unknown[]): unknown => {
    const i = memoCursor++;
    const prev = memos[i];
    if (
      prev !== null &&
      prev !== undefined &&
      prev.deps.length === deps.length &&
      prev.deps.every((d, j) => Object.is(d, deps[j]))
    ) {
      return prev.value;
    }
    const value = fn();
    memos[i] = { deps, value };
    return value;
  };

  const run = new Function(
    'rows',
    'initialKey',
    'columns',
    'identity',
    'useState',
    'useMemo',
    'sortRows',
    'nextSortState',
    'ariaSortOf',
    'initialSortState',
    body,
  ) as (
    rows: readonly Row[],
    initialKey: string,
    columns: readonly SortColumn<Row>[],
    identity: (r: Row) => string | number,
    useState: typeof useState,
    useMemo: typeof useMemo,
    sortRows: typeof sortRows,
    nextSortState: typeof nextSortState,
    ariaSortOf: typeof ariaSortOf,
    initialSortState: typeof initialSortState,
  ) => Handle;

  return {
    render: (rows, initialKey = 'name') => {
      cursor = 0;
      memoCursor = 0;
      renders += 1;
      return run(rows, initialKey, COLUMNS, ID, useState, useMemo, sortRows, nextSortState, ariaSortOf, initialSortState);
    },
    renders: () => renders,
  };
};

const order = (h: Handle): number[] => h.rows.map((r) => r.id);

// ── the trap the ticket names: the order must survive the poll ───────────────

test('#189 the chosen order survives a poll tick that hands over a re-ordered feed', () => {
  const h = mount();
  const a = row(1, 'alpha', 10);
  const b = row(2, 'beta', 10);
  const c = row(3, 'gamma', 5);
  h.render([a, b, c]);
  const first = h.render([a, b, c]);
  first.toggle('price');
  // A poll lands: useLoad replaces the whole array, and the server is free to
  // send the same rows in a different order.
  const polled = h.render([b, a, c]);
  assert.deepEqual(order(polled), [3, 1, 2], 'the poll reset the operator’s chosen order');
  assert.equal(polled.key, 'price', 'the active column was lost across the tick');
  assert.equal(polled.dir, 'asc', 'the direction was lost across the tick');
  // And again: a second tick must not drift either.
  assert.deepEqual(order(h.render([c, b, a])), [3, 1, 2]);
});

test('#189 the feed the page handed over is never reordered in place', () => {
  const h = mount();
  const feed = [row(1, 'alpha', 30), row(2, 'beta', 10), row(3, 'gamma', 20)];
  const handle = h.render(feed);
  handle.toggle('price');
  const sorted = h.render(feed);
  assert.deepEqual(order(sorted), [2, 3, 1]);
  assert.deepEqual(feed.map((r) => r.id), [1, 2, 3], 'the sort mutated the array useLoad owns');
});

test('#189 equal values keep one order under every input permutation (total order)', () => {
  // Ties are broken by the row identity, not by the order the rows arrived in:
  // a stable sort alone reshuffles equal rows every time the server sends the
  // same set in a new order, which is the same bug as the poll reset wearing
  // a different hat.
  const rows = [
    row(1, 'a', 10),
    row(2, 'b', 10),
    row(3, 'c', null),
    row(4, 'd', 10),
    row(5, 'e', null),
  ];
  const permute = (list: Row[]): Row[][] =>
    list.length <= 1
      ? [list]
      : list.flatMap((_, i) =>
          permute([...list.slice(0, i), ...list.slice(i + 1)]).map((rest) => [list[i], ...rest]),
        );
  const h = mount();
  h.render(rows);
  const handle = h.render(rows);
  handle.toggle('price');
  const expected = [1, 2, 4, 3, 5]; // the 10s by id, then the empty cells by id
  for (const p of permute(rows)) {
    assert.deepEqual(order(h.render(p)), expected, `a ${p.map((r) => r.id).join(',')} feed sorted differently`);
  }
});

// ── aria-sort: on the header, and it must track the direction ───────────────

test('#189 aria-sort names the active column and its direction, and toggles', () => {
  const h = mount();
  const rows = [row(1, 'alpha', 30), row(2, 'beta', 10)];
  const first = h.render(rows);
  assert.equal(first.ariaSort('name'), 'ascending', 'the initial column announces nothing');
  assert.equal(first.ariaSort('price'), 'none');
  first.toggle('price');
  const asc = h.render(rows);
  assert.equal(asc.ariaSort('price'), 'ascending', 'the first click did not announce ascending');
  assert.equal(asc.ariaSort('name'), 'none', 'the inactive column still claims a direction');
  asc.toggle('price');
  const desc = h.render(rows);
  assert.equal(desc.ariaSort('price'), 'descending', 'the second click did not reverse the announcement');
  assert.deepEqual(order(desc), [1, 2], 'the rows did not actually reverse');
  desc.toggle('price');
  const third = h.render(rows);
  assert.equal(third.ariaSort('price'), 'ascending', 'a third click re-sorted to something else');
  assert.equal(third.key, 'price', 'a third click abandoned the column');
  assert.deepEqual(order(third), [2, 1]);
});

test('#189 a column’s default direction is its first click and its mount direction', () => {
  const h = mount();
  const rows = [row(1, 'a', 1, 5), row(2, 'b', 2, 9)];
  // History mounts on `ts` newest-first: the initial direction is the column's
  // own default, not a flat ascending.
  const initial = h.render(rows, 'speed');
  assert.equal(initial.dir, 'desc', 'the initial column ignored its defaultDir');
  assert.equal(initial.ariaSort('speed'), 'descending');
  assert.deepEqual(order(initial), [2, 1]);
  // Clicking a different column starts THAT column at its own default.
  initial.toggle('speed');
  const onSpeed = h.render(rows);
  assert.equal(onSpeed.dir, 'asc');
  onSpeed.toggle('speed');
  const back = h.render(rows);
  assert.equal(back.dir, 'desc', 'returning to the default direction is not a reversal');
});

// ── the comparator contract ─────────────────────────────────────────────────

test('#189 a row with no value sorts last in BOTH directions', () => {
  const rows = [row(1, 'a', null), row(2, 'b', 5), row(3, 'c', undefined), row(4, 'd', 10)];
  const h = mount();
  h.render(rows);
  const asc = h.render(rows);
  asc.toggle('price');
  assert.deepEqual(order(h.render(rows)), [2, 4, 1, 3], 'missing values are not last in ascending');
  const desc = h.render(rows);
  desc.toggle('price');
  assert.deepEqual(order(h.render(rows)), [4, 2, 1, 3], 'flipping the direction moved the empty cells');
});

test('#189 a number column compares numbers, never their string forms', () => {
  const rows = [row(1, 'a', 100), row(2, 'b', 9), row(3, 'c', 10), row(4, 'd', Number.NaN)];
  const h = mount();
  h.render(rows);
  const asc = h.render(rows);
  asc.toggle('price');
  // A string comparison would answer 10, 100, 9 — and NaN would sort somewhere
  // by accident instead of with the other rows that have no value.
  assert.deepEqual(order(h.render(rows)), [2, 3, 1, 4]);
});

test('#189 names compare as names: case-insensitive and numeric-aware', () => {
  // Code-point order would answer B-1 before a-2 (uppercase sorts first) and
  // model-10 before model-2. localeCompare with numeric collation is the rule.
  const h = mount();
  const rows = [row(1, 'B-1', 1), row(2, 'a-2', 2), row(3, 'model-10', 3), row(4, 'model-2', 4)];
  h.render(rows);
  const names = h.render(rows);
  assert.deepEqual(order(names), [2, 1, 4, 3]);
  // Reversed is the mirror image, not a second alphabetical pass.
  names.toggle('name');
  assert.deepEqual(order(h.render(rows)), [3, 4, 1, 2]);
});

test('#189 an unknown sort key leaves the feed order alone instead of crashing', () => {
  const h = mount();
  const rows = [row(2, 'b', 10), row(1, 'a', 5)];
  const handle = h.render(rows, 'no-such-column');
  assert.deepEqual(order(handle), [2, 1]);
  assert.equal(handle.ariaSort('no-such-column'), 'none');
});

// ── the filter and the sort compose ─────────────────────────────────────────

test('#189 a sort composes with a filter: the derived list keeps the chosen order', () => {
  // The page pipeline is merge → filter → sort (AdminModels #190 feeds this
  // hook its filtered rows). What the hook must guarantee is that the order
  // belongs to the rows, not to the position they arrived in: narrowing the
  // list, widening it back, and reversing must all keep the same relative
  // order. catalogFilter190.test.ts pins the same property through the real
  // filter and the real merge.
  const all: Row[] = [
    row(1, 'qwen3-coder', 30),
    row(2, 'llava', 5),
    row(3, 'qwen3-vl', 10),
    row(4, 'whisper', null),
  ];
  const h = mount();
  const first = h.render(all.filter((r) => r.name.includes('qwen')));
  first.toggle('price');
  const sorted = h.render(all.filter((r) => r.name.includes('qwen')));
  assert.deepEqual(order(sorted), [3, 1], 'the sort did not follow the filtered rows');
  // The filter narrows further; the order holds.
  assert.deepEqual(order(h.render(all.filter((r) => r.name === 'qwen3-vl'))), [3]);
  // Reversing with the filter active reorders inside the filtered set only.
  sorted.toggle('price');
  const reversed = h.render(all.filter((r) => r.name.includes('qwen')));
  assert.deepEqual(order(reversed), [1, 3]);
  // Clearing the filter restores the whole set in the same chosen order
  // (still the reversed one the last click left it in), empty cells last.
  assert.deepEqual(order(h.render(all)), [1, 3, 2, 4]);
});
