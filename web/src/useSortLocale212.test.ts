// Ticket #212, site 3: `sortRows` compared text with `localeCompare(..., undefined, …)`.
// An undefined locale collates against the runtime's default, so the SAME catalog
// ordered `ä` after `z` in a `sv`/`fi` browser and with `a` in `de`/`en` — two
// operators, two orders for one column. The fix pins the locale to `'en'`.
//
// `useSort.ts` is a pure module, so these call the REAL `sortRows` (no fake
// React needed — the comparator path is exercised directly). The spy test is the
// deterministic catch: it observes the locale argument actually passed to
// `localeCompare`, so it fails the moment the pin is dropped to `undefined`,
// whatever the machine's default locale happens to be.
import test from 'node:test';
import assert from 'node:assert/strict';
import { sortRows } from './useSort.ts';
import type { SortColumn } from './useSort.ts';

interface Row {
  id: number;
  name: string;
}

const COLS: SortColumn<Row>[] = [{ key: 'name', type: 'text', value: (r) => r.name }];
const ID = (r: Row): number => r.id;

test('#212 sortRows passes a fixed locale to localeCompare, never undefined', () => {
  const seen: unknown[] = [];
  const real = String.prototype.localeCompare;
  // Intercept the call and record the SECOND argument (the locale) while still
  // delegating to the real implementation so the sort itself behaves normally.
  (String.prototype as { localeCompare: unknown }).localeCompare = function (
    this: string,
    ...args: unknown[]
  ) {
    seen.push(args[1]);
    return (real as (...a: unknown[]) => number).apply(this, args);
  };
  try {
    sortRows([{ id: 1, name: 'beta' }, { id: 2, name: 'alpha' }], { key: 'name', desc: false }, COLS, ID);
  } finally {
    (String.prototype as { localeCompare: unknown }).localeCompare = real;
  }
  assert.ok(seen.length > 0, 'the text column never reached localeCompare — nothing to pin');
  for (const loc of seen) {
    assert.equal(
      typeof loc,
      'string',
      'localeCompare was called with an undefined locale — the order is browser-dependent',
    );
  }
});

test('#212 accented names sort by the pinned collation, not the visitor locale', () => {
  // Under the pinned 'en' collation `ä` folds onto `a` at primary strength, so
  // `äpple` precedes `zebra`. A `sv`/`fi` default would put `ä` after `z` — the
  // drift the pin removes. (This one is env-sensitive on its own; the spy test
  // above is the machine-independent catch.)
  const rows = [
    { id: 1, name: 'zebra' },
    { id: 2, name: 'äpple' },
  ];
  const asc = sortRows(rows, { key: 'name', desc: false }, COLS, ID);
  assert.deepEqual(asc.map((r) => r.id), [2, 1], 'ä must collate with a (before z) under the pinned locale');
});
