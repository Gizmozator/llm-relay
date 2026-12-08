// Pins for #190 (the admin catalog's text filter + row count). Two halves:
// the real `filterCatalog` / `catalogCountLine` from catalogFilter.ts, and the
// real `mergePendingPatches` from pendingPatches.ts run in the order the page
// runs them — because the ticket's sharp edge is that the filter must not
// disturb the pending-patch merge. The wrong order is not a style problem:
// mergePendingPatches retires a held edit whose row is missing from the list
// it is given, so filtering first silently drops a confirmed PATCH and the
// next poll reverts the value the operator just set. The page pins at the
// bottom are what tie that order to AdminModels.tsx itself.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { catalogCountLine, filterCatalog } from './catalogFilter.ts';
import type { SortColumn } from './useSort.ts';
import { sortRows } from './useSort.ts';
import { mergePendingPatches, PENDING_TTL_MS } from './pendingPatches.ts';
import type { PendingEdit } from './pendingPatches.ts';
import type { CatalogModel } from './api.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

const model = (over: Partial<CatalogModel> & { id: number; name: string }): CatalogModel =>
  ({
    id: over.id,
    name: over.name,
    alias: '',
    backend_name: 'gpu1',
    upstream_model: `${over.name}-up`,
    enabled: true,
    price_in: 1_000,
    ...over,
  }) as CatalogModel;

const CATALOG: CatalogModel[] = [
  model({ id: 1, name: 'qwen3-coder', alias: 'coder' }),
  model({ id: 2, name: 'llava-vl', backend_name: 'gpu2', upstream_model: 'llava-1.6' }),
  model({ id: 3, name: 'whisper', backend_name: 'gpu1', upstream_model: 'qwen-up' }),
  model({ id: 4, name: 'Qwen3-VL', alias: 'vision' }),
];

const ids = (rows: readonly CatalogModel[]): number[] => rows.map((m) => m.id);

// ── the filter itself ───────────────────────────────────────────────────────

test('#190 the filter searches name, alias, backend and upstream', () => {
  assert.deepEqual(ids(filterCatalog(CATALOG, 'qwen3')), [1, 4], 'name match');
  assert.deepEqual(ids(filterCatalog(CATALOG, 'vision')), [4], 'alias match');
  assert.deepEqual(ids(filterCatalog(CATALOG, 'gpu2')), [2], 'backend match');
  assert.deepEqual(ids(filterCatalog(CATALOG, 'llava-1.6')), [2], 'upstream match');
  // Two terms narrow (AND), and they may land on different fields.
  assert.deepEqual(ids(filterCatalog(CATALOG, 'qwen gpu1')), [1, 3, 4]);
  assert.deepEqual(ids(filterCatalog(CATALOG, 'coder gpu2')), []);
});

test('#190 the filter is case-insensitive and ignores stray whitespace', () => {
  for (const q of ['QWEN3', ' qwen3 ', 'qwen3\t', 'QwEn3']) {
    assert.deepEqual(ids(filterCatalog(CATALOG, q)), [1, 4], `“${q}” did not match like “qwen3”`);
  }
  // Repeated inner whitespace is one term boundary, not a literal.
  assert.deepEqual(ids(filterCatalog(CATALOG, 'qwen   gpu1')), [1, 3, 4]);
  // Whitespace only is no filter at all.
  assert.equal(filterCatalog(CATALOG, '   ').length, CATALOG.length);
  assert.equal(filterCatalog(CATALOG, '').length, CATALOG.length);
});

test('#190 a term cannot match across two fields, and the row order is kept', () => {
  // 'ercoder' straddles the name/alias boundary of row 1 (name ends 'coder',
  // alias is 'coder'): glued it would match, and the fields are joined with
  // newlines precisely so it does not.
  assert.deepEqual(ids(filterCatalog(CATALOG, 'ercoder')), []);
  // The filter only removes rows — the order it is handed is the order it
  // returns, so the sort stays the only thing that decides the sequence.
  assert.deepEqual(ids(filterCatalog(CATALOG, 'q')), [1, 3, 4]);
});

// ── the count line, honest in every state ───────────────────────────────────

test('#190 the count line says what is shown without lying about the catalog', () => {
  assert.equal(catalogCountLine(4, 4, ''), 'Showing all 4 models');
  assert.equal(catalogCountLine(1, 1, ''), 'Showing all 1 model');
  assert.equal(catalogCountLine(2, 4, 'qwen'), 'Showing 2 of 4 models');
  // A poll that changes M changes the line: it is derived, never remembered.
  assert.equal(catalogCountLine(2, 9, 'qwen'), 'Showing 2 of 9 models');
  // Nothing matched: the copy names the filter and the catalog size, so an
  // empty table cannot read as "you have no models".
  const none = catalogCountLine(0, 12, 'zzz');
  assert.match(none, /zzz/, 'the line must name what was searched for');
  assert.match(none, /12 models/, 'the line must say the catalog still has rows');
  assert.ok(!/^Showing 0 models/.test(none), 'the line reads as an empty catalog');
  assert.equal(catalogCountLine(0, 1, 'zzz'), 'No model matches “zzz” — the catalog still has 1 model');
});

test('#190 an empty catalog is its own copy — never blamed on the filter', () => {
  // The honesty guard: with zero rows the page shows its "no models in the
  // catalog" empty state, and this line must not claim a filter emptied a
  // catalog that was already empty.
  assert.equal(catalogCountLine(0, 0, ''), 'The catalog is empty — add a backend and sync its models.');
  assert.equal(catalogCountLine(0, 0, 'qwen'), 'The catalog is empty — add a backend and sync its models.');
});

// ── the merge the filter must not disturb ───────────────────────────────────

test('#190 an edit made before filtering survives the filter round-trip', () => {
  const now = 1_000_000;
  const fresh = [model({ id: 1, name: 'qwen3-coder', price_in: 1_000 }), model({ id: 2, name: 'llava' })];
  // A confirmed PATCH on row 1, still held against the poll's stale lists.
  const pending: ReadonlyMap<number, PendingEdit> = new Map([
    [1, { row: { ...fresh[0], price_in: 9_000 }, keys: ['price_in'], heldAt: now }],
  ]);
  // The page's order: merge the held edit over the fresh list, THEN filter.
  const merged = mergePendingPatches(fresh, pending, now, PENDING_TTL_MS);
  assert.deepEqual(merged.retired, [], 'the filter round-trip retired the held edit');
  assert.equal(merged.rows[0].price_in, 9_000, 'the held edit did not reach the table');
  // The operator hides the edited row behind a filter, then clears it.
  const hidden = filterCatalog(merged.rows, 'llava');
  assert.deepEqual(ids(hidden), [2]);
  const back = filterCatalog(merged.rows, 'qwen');
  assert.equal(back.length, 1);
  assert.equal(back[0].price_in, 9_000, 'clearing the filter reverted the value the operator set');
  // And the edit is still held afterwards: a later poll keeps reconciling it.
  const later = mergePendingPatches(fresh, pending, now + 1_000, PENDING_TTL_MS);
  assert.deepEqual(later.retired, []);
});

test('#190 the wrong order (filter before the merge) is what loses the edit', () => {
  // Fail-first evidence, kept as a test: this is the mutation the page must
  // not make. Filtering the RAW feed first hides row 1 from the reconcile,
  // which reads a hidden row as a deleted one and retires the held PATCH —
  // the next list lands the pre-edit price and the operator's change is gone.
  const now = 1_000_000;
  const fresh = [model({ id: 1, name: 'qwen3-coder', price_in: 1_000 }), model({ id: 2, name: 'llava' })];
  const pending: ReadonlyMap<number, PendingEdit> = new Map([
    [1, { row: { ...fresh[0], price_in: 9_000 }, keys: ['price_in'], heldAt: now }],
  ]);
  const filteredFirst = mergePendingPatches(filterCatalog(fresh, 'llava'), pending, now, PENDING_TTL_MS);
  assert.deepEqual(filteredFirst.retired, [1], 'filtering before the merge must retire the edit');
  assert.equal(filteredFirst.rows.find((m) => m.id === 1), undefined);
  // The page's order does not, and that difference is the whole contract.
  const mergedFirst = mergePendingPatches(fresh, pending, now, PENDING_TTL_MS);
  assert.deepEqual(mergedFirst.retired, []);
  assert.deepEqual(ids(filterCatalog(mergedFirst.rows, 'llava')), [2]);
});

// ── the two tickets compose ─────────────────────────────────────────────────

test('#189 × #190 merge → filter → sort is the pipeline, and it composes', () => {
  // The page runs the three in this order over one list. The sort must be the
  // last step (it owns the order of whatever the filter left), and the filter
  // must run after the merge (the test above shows what it costs otherwise) —
  // so a held edit is both kept AND ordered by its new value.
  const now = 1_000_000;
  const fresh = [
    model({ id: 1, name: 'qwen3-coder', price_in: 3_000 }),
    model({ id: 2, name: 'llava', price_in: 500 }),
    model({ id: 3, name: 'qwen3-vl', price_in: 1_000 }),
  ];
  const pending: ReadonlyMap<number, PendingEdit> = new Map([
    [1, { row: { ...fresh[0], price_in: 50 }, keys: ['price_in'], heldAt: now }],
  ]);
  const cols: SortColumn<CatalogModel>[] = [{ key: 'price_in', type: 'number', value: (m) => m.price_in }];
  const merged = mergePendingPatches(fresh, pending, now, PENDING_TTL_MS).rows;
  const sorted = sortRows(filterCatalog(merged, 'qwen'), { key: 'price_in', desc: false }, cols, (m) => m.id);
  assert.deepEqual(ids(sorted), [1, 3], 'the sort did not see the held edit’s value');
  // Reversing reorders the filtered set; the filter is still what limits it.
  const reversed = sortRows(filterCatalog(merged, 'qwen'), { key: 'price_in', desc: true }, cols, (m) => m.id);
  assert.deepEqual(ids(reversed), [3, 1]);
  // A filter that hides the edited row does not un-price it: the edit is still
  // held, and clearing the filter shows it in the sorted order again.
  assert.deepEqual(ids(filterCatalog(merged, 'llava')), [2]);
  assert.deepEqual(
    ids(sortRows(filterCatalog(merged, ''), { key: 'price_in', desc: false }, cols, (m) => m.id)),
    [1, 2, 3],
    'the held edit must sort at its new price once the filter is cleared',
  );
});

// ── the page wiring ─────────────────────────────────────────────────────────

test('#190 AdminModels filters the merged rows, in the useMemo, over the raw feeds never', () => {
  const am = src('./pages/AdminModels.tsx');
  assert.match(
    am,
    /const visible = useMemo\(\(\) => filterCatalog\(rows \?\? \[\], query\), \[rows, query\]\);/,
    'the filter must be a useMemo over the merged rows',
  );
  // The raw feeds stay unfiltered: filtering models.data is the bug the test
  // above proves costs a confirmed PATCH.
  assert.ok(!/filterCatalog\(\s*models\.data/.test(am), 'the filter runs over the raw feed');
  assert.ok(!/filterCatalog\(\s*fresh/.test(am), 'the filter runs before the pending-patch merge');
  // The table renders the sorted view of the filtered rows, not the merged
  // list itself and not the raw feed.
  assert.match(am, /const sort = useSort\(visible,/, 'the sort does not read the filtered list');
  assert.match(am, /\{sort\.rows\.map\(/, 'the table does not render the sorted+filtered rows');
});

test('#190 a filter that matches nothing never reads as an empty catalog', () => {
  const am = src('./pages/AdminModels.tsx');
  // The "no models in the catalog" empty state stays keyed on the UNFILTERED
  // rows: a filter that hides everything must not claim the catalog is empty.
  assert.match(
    am,
    /\) : !rows \|\| rows\.length === 0 \? \(\s*<section className="panel">\s*<Empty label="No models in the catalog/,
    'the empty-catalog state must not be keyed on the filtered list',
  );
  assert.ok(!/visible\.length === 0/.test(am), 'the empty-catalog branch reads the filtered list');
  // The count line is the one that reports the filtered state, and it gets
  // both numbers: what is shown and what the catalog holds.
  assert.match(
    am,
    /catalogCountLine\(visible\.length, \(rows \?\? \[\]\)\.length, query\)/,
    'the count line must compare the filtered count against the merged total',
  );
  assert.match(am, /className="dim catalog-count"/, 'the count line is rendered beside the panel head');
});

test('#190 the drawer and the member editor keep reading the merged rows', () => {
  const am = src('./pages/AdminModels.tsx');
  // The drawer is looked up from `rows`, not from the filtered list: an edit
  // in flight stays open and live even when the operator types a filter that
  // hides the row behind it.
  assert.match(
    am,
    /drawerModelId === null \?\s*null : \(rows \?\? \[\]\)\.find\(\(m\) => m\.id === drawerModelId\)/,
    'the drawer must read the merged rows, not the filtered ones',
  );
  // Same for the group member editor: its candidate list is the catalog, not
  // whatever the filter happens to be showing.
  assert.match(am, /models=\{rows \?\? \[\]\}/, 'the member editor must list the whole catalog');
});

test('#190 the filter box is labelled and clearable', () => {
  const am = src('./pages/AdminModels.tsx');
  assert.match(am, /aria-label="Filter the model catalog by name, alias, backend or upstream model"/);
  assert.match(am, /value=\{query\}/, 'the box is controlled — clearing restores every row');
  assert.match(am, /onClick=\{\(\) => setQuery\(''\)\}/, 'there is a way out of the filter');
  assert.match(am, /placeholder="name, alias, backend or upstream"/, 'the box says what it searches');
});
