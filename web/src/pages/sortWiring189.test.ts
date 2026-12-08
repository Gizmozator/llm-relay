// Wiring pins for #189: the four tables that got sortable headers. The
// comparator and the click cycle are pinned by exercising the real hook in
// useSort189.test.ts; what this file guards is the page half — that each table
// renders the hook's sorted list instead of the feed it polls, that the
// `aria-sort` it renders comes from the hook and is never a literal, and that
// the identity each page sorts by is the row's own. A page that quietly went
// back to `data.map(...)` would keep every behaviour test green and put the
// operator's order back under the 10 s poll.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

const models = src('./Models.tsx');
const admin = src('./AdminModels.tsx');
const backends = src('./Backends.tsx');
const history = src('./History.tsx');
const header = src('../components/SortHeader.tsx');

const PAGES: [string, string][] = [
  ['Models.tsx', models],
  ['AdminModels.tsx', admin],
  ['Backends.tsx', backends],
  ['History.tsx', history],
];

test('#189 every sortable page drives it through the shared hook', () => {
  for (const [name, page] of PAGES) {
    assert.match(page, /from '\.\.\/useSort'/, `${name} does not use the shared sort hook`);
    assert.match(page, /useSort\(/, `${name} does not call useSort`);
    assert.match(page, /<SortHeader/, `${name} does not render a sortable header`);
    // A hand-rolled aria-sort on a page is the lie this whole file prevents.
    assert.ok(!/aria-sort="/.test(page), `${name} hard-codes an aria-sort value`);
    // The identity is a module-level function, not an inline arrow: a fresh
    // closure on every render makes the hook's memo miss on every render, and
    // a dep list that never hits is a dep list nothing can test.
    assert.ok(!/useSort\([^)]*=>/.test(page), `${name} passes an inline identity`);
  }
});

test('#189 the header announces what the hook says, on the th, never a constant', () => {
  // The attribute is on the <th> (that is where ARIA puts it) and its value is
  // the hook's answer for this column — a constant here would announce an
  // order that is not the one being read.
  assert.match(header, /<th scope="col" className=\{className\} aria-sort=\{announced\}/);
  assert.match(header, /const announced = sort\.ariaSort\(colKey\);/);
  assert.ok(!/aria-sort="(none|ascending|descending)"/.test(header), 'aria-sort went constant');
  // The label is a real button, so the order is reachable from the keyboard.
  assert.match(header, /<button type="button" className="th-sort" onClick=\{\(\) => sort\.toggle\(colKey\)\}/);
  // The arrow repeats the direction visually and is hidden from AT: the
  // announcement is aria-sort's job, not a glyph's.
  assert.match(header, /aria-hidden="true"/);
});

test('#189 Models sorts the catalog it renders, by the row name', () => {
  assert.match(
    models,
    /const sort = useSort\(models\.data \?\? \[\], 'name', MODEL_COLUMNS, byName\);/,
    'the sort must read the list the table renders',
  );
  assert.match(models, /\{sort\.rows\.map\(\(m\) => \{/, 'the table body is not the sorted list');
  assert.ok(!/models\.data\.map\(/.test(models), 'the table still renders the raw feed');
  // The columns the ticket names: price, tokens/s, prompt/s, context, name.
  for (const key of ['name', 'context', 'tg', 'pp']) {
    assert.ok(models.includes(`colKey="${key}"`), `no sort control on ${key}`);
  }
  // The four price columns are one map over the shared PRICE_FIELDS list — the
  // header and the sort column are driven by the same list, so a fifth price
  // cannot arrive with a header and no sort (or the other way round).
  assert.match(
    models,
    /PRICE_FIELDS\.map\(\(p\) => \(\s*<SortHeader[\s\S]{0,200}?colKey=\{p\.key\}/,
    'the price headers are not sortable through PRICE_FIELDS',
  );
  assert.match(
    models,
    /\.\.\.PRICE_FIELDS\.map\(\(p\) => \(\{\s*key: p\.key as string,/,
    'the price sort columns are not driven by PRICE_FIELDS',
  );
  // The Status header keeps its pinned plain markup (#112) — it is not sorted,
  // so it is a plain <th> (which #191 gave a scope like every other header).
  assert.match(models, /<th scope="col">Status<\/th>/);
});

test('#189 AdminModels sorts the filtered catalog by the model id', () => {
  assert.match(admin, /const sort = useSort\(visible, 'name', CATALOG_COLUMNS, byModelId\);/);
  assert.match(admin, /\{sort\.rows\.map\(\(m\) => \(/, 'the table body is not the sorted list');
  assert.ok(!/\{rows\.map\(/.test(admin), 'the table still renders the unfiltered rows');
  assert.ok(admin.includes('colKey="name"'), 'the Model column has no sort control');
  assert.ok(admin.includes('colKey="enabled"'), 'the Enabled column has no sort control');
});

test('#189 Backends sorts the list it renders, by the backend id', () => {
  assert.match(
    backends,
    /const sort = useSort\(backends\.data \?\? \[\], 'name', BACKEND_COLUMNS, byBackendId\);/,
  );
  assert.match(backends, /const list = sort\.rows;/, 'the table renders the raw feed');
  for (const key of ['name', 'base_url', 'enabled', 'models']) {
    assert.ok(backends.includes(`colKey="${key}"`), `no sort control on ${key}`);
  }
});

test('#189 History sorts the page it renders and says so', () => {
  assert.match(
    history,
    /const sort = useSort\(rows\.data\?\.rows \?\? \[\], 'ts', HISTORY_COLUMNS, byRowId\);/,
  );
  assert.match(history, /\{sort\.rows\.map\(\(r\) => \(/, 'the table body is not the sorted list');
  assert.ok(!/rows\.data\.rows\.map\(/.test(history), 'the table still renders the raw feed');
  // The untouched table must stay newest-first: `ts` mounts reversed, so the
  // client sort does not flip the page the server already ordered.
  assert.match(history, /key: 'ts', type: 'number', defaultDir: 'desc'/);
  // And when it does reorder, the page admits it orders this page only — the
  // server pages the range newest-first and a sort cannot reach the rest.
  assert.match(history, /const sortNote = sort\.key !== 'ts' \|\| sort\.dir !== 'desc';/);
  assert.match(history, /Sorted on this page/);
  for (const key of ['ts', 'cost', 'latency', 'status', 'model']) {
    assert.ok(history.includes(`colKey="${key}"`), `no sort control on ${key}`);
  }
});
