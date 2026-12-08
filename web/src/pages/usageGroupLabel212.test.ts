// Ticket #212, site 2: the Usage breakdown table named its grouping in TWO
// places — the `GROUP_OPTIONS` dropdown list and a hand-maintained `groupByLabel`
// switch that labelled the table's first column header. Adding a dimension meant
// editing both, and they could silently disagree (the drift the #191 comment
// claimed to prevent). The fix collapses the switch into a `GROUP_OPTIONS`
// lookup that the header AND the caption's `breakdownBy` both read.
//
// The runner cannot import a .tsx page, so — like backendsDeleteTip202.test.ts —
// this extracts the REAL `GROUP_OPTIONS` and `groupLabel` out of the shipped
// source, strips their type annotations, and EVALUATES them: the labels asserted
// below are the ones the page actually renders, not a restatement. The source
// pins then prove there is exactly one label source left.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./Usage.tsx', import.meta.url), 'utf8');

/** Every GroupBy value (mirrors the union in api.ts). */
const GROUP_BY: string[] = ['day', 'user', 'key', 'model', 'ip', 'endpoint', 'session'];

/** The `const GROUP_OPTIONS = [...]` declaration, annotation stripped to plain JS. */
const groupOptionsDecl = (): string => {
  const start = page.indexOf('const GROUP_OPTIONS');
  assert.ok(start >= 0, 'GROUP_OPTIONS is still declared in Usage.tsx');
  const end = page.indexOf('];', start);
  assert.ok(end > start, 'GROUP_OPTIONS is a closed array literal');
  const decl = page.slice(start, end + 2);
  assert.ok(
    !/:\s*\{/.test(decl.replace('const GROUP_OPTIONS: { value: GroupBy; label: string }[] =', '')),
    'GROUP_OPTIONS carries an unexpected annotation — teach the strip',
  );
  return decl
    .replace('const GROUP_OPTIONS: { value: GroupBy; label: string }[] =', 'const GROUP_OPTIONS =');
};

/** The `const groupLabel = ...` declaration, annotations stripped to plain JS. */
const groupLabelDecl = (): string => {
  const start = page.indexOf('const groupLabel =');
  assert.ok(start >= 0, 'groupLabel is still declared in Usage.tsx');
  const end = page.indexOf(';', start);
  assert.ok(end > start, 'groupLabel is a single statement');
  return page
    .slice(start, end + 1)
    .replace('(g: GroupBy): string =>', '(g) =>');
};

/** The real `groupLabel`, evaluated from the shipped source. */
const groupLabel = new Function(
  `${groupOptionsDecl()}\n${groupLabelDecl()}\nreturn groupLabel;`,
)() as (g: string) => string;

test('#212 groupLabel reads every grouping label off GROUP_OPTIONS', () => {
  const expected: Record<string, string> = {
    day: 'Day',
    user: 'User',
    key: 'Key',
    model: 'Model',
    ip: 'Client IP',
    endpoint: 'Endpoint',
    session: 'Session',
  };
  for (const g of GROUP_BY) {
    assert.equal(groupLabel(g), expected[g], `groupLabel(${g}) must match the dropdown label`);
  }
});

test('#212 the dropdown options and the header label share one source', () => {
  // The dropdown renders GROUP_OPTIONS directly; the header reads groupLabel.
  // Both must agree for every dimension, or the header names a column the
  // dropdown never offered.
  const options = new Function(`${groupOptionsDecl()}\nreturn GROUP_OPTIONS;`)() as {
    value: string;
    label: string;
  }[];
  assert.equal(options.length, GROUP_BY.length, 'GROUP_OPTIONS covers every GroupBy value');
  for (const o of options) {
    assert.equal(groupLabel(o.value), o.label, `header label disagrees with the ${o.value} option`);
  }
});

test('#212 the duplicated groupByLabel switch is gone — one label source remains', () => {
  // Fail-first: re-introducing the hand-maintained switch (the drift) dies here.
  assert.doesNotMatch(page, /function groupByLabel\b/, 'the duplicated switch must not come back');
  assert.doesNotMatch(
    page,
    /case 'day':\s*return 'Day'/,
    'no second copy of the group-by label mapping may exist',
  );
  // The header and the caption both read the one lookup.
  assert.match(
    page,
    /<th scope="col">\{groupLabel\(groupBy\)\}<\/th>/,
    'the first column header must use the groupLabel lookup',
  );
  assert.match(
    page,
    /breakdownBy = groupLabel\(groupBy\)\.toLowerCase\(\)/,
    'the caption breakdownBy must derive from the same groupLabel lookup',
  );
});
