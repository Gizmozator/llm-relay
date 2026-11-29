// Source-level pins for the #53 Admin Models catalog rework: the table is a
// pure scan layer (no expansion state — rows never change height), every
// editable setting is a side-drawer row with VISIBLE helper text, the user
// pickers are checkbox lists (the ctrl+click listbox is gone), and the quick
// toggles stayed in the table. Same pattern as scan2.test.ts /
// hardening.test.ts: read the source, fail the suite when an invariant
// disappears.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#53 the model table is a scan layer: no expansion state, constant rows', () => {
  const am = src('./pages/AdminModels.tsx');
  // The expand-swap must not come back anywhere on the page: the openRows
  // toggle, the two-row (main + sub-row) markup and the aria-expanded
  // details button were the row-height hazard — rows never change height.
  assert.doesNotMatch(am, /openRows/);
  assert.doesNotMatch(am, /sub-row/);
  assert.doesNotMatch(am, /aria-expanded/);
  assert.doesNotMatch(am, /metrics-toggle/);
  // The read-only summary line opens the drawer (point 6: subtle, clickable).
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  assert.match(table, /className="model-summary"/);
  assert.match(table, /onClick=\{\(\) => setDrawerModelId\(m\.id\)\}/);
  // …and so does the Details button; neither toggles anything inline.
  assert.match(table, /setDrawerModelId\(m\.id\)\}>\s*\n\s*Details/);
});

test('#53 quick toggles stay one-click in the table (Enabled + Share)', () => {
  const am = src('./pages/AdminModels.tsx');
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  // Enabled: the switch itself, not a drawer trip.
  assert.match(table, /<Toggle[\s\S]*?ariaLabel=\{`Enable \$\{m\.name\}`\}/);
  // Share: the select stays in the row (same aria-label the drawer select
  // uses — one contract, two placements).
  assert.match(table, /aria-label=\{`Federation sharing of \$\{m\.name\}`\}/);
  assert.match(table, /safePatch\(patch, m\.id, \{ fed_visibility:/);
});

test('#53 every editable setting is a drawer row with visible helper text', () => {
  const am = src('./pages/AdminModels.tsx');
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  // One DrawerRow per setting; the labels are the scan surface of the drawer.
  for (const label of [
    'Public name',
    'Visibility',
    'Share',
    'User allowlist',
    'Prices per 1M',
    'Context window',
    'Engine output limits',
    'Speeds (tok/s)',
    'Max parallel streams',
    'Busy threshold (%)',
    'Fast-pass',
    'Fast-pass users',
    'Federation',
    'Danger zone',
  ]) {
    assert.ok(drawer.includes(label), `drawer row missing: ${label}`);
  }
  assert.ok((drawer.match(/<DrawerRow/g) ?? []).length >= 12, 'drawer rows collapsed');
  // Helper text is VISIBLE copy (drawer-help via DrawerRow's help prop),
  // not tooltip-only: the phrases that used to hide behind title= attributes.
  for (const help of [
    'listed on /v1/models and the dashboard',
    '0 = free',
    '0 = unset',
    'default 80',
    'jump',
    'Benchmarked',
  ]) {
    assert.ok(drawer.includes(help), `helper text missing: ${help}`);
  }
  // Locked/synthetic rows explain the lock instead of silently disabling.
  assert.match(drawer, /\{locked && <Banner kind="info">\{lockReason\}<\/Banner>\}/);
  assert.match(drawer, /Materialized mirror of peer/);
});

test('#53 user pickers are checkbox lists — ctrl+click multi-select is gone', () => {
  const p = src('./components/UserAllowlistPicker.tsx');
  assert.match(p, /type="checkbox"/);
  // The listbox cannot come back: no select element, no multiple attribute,
  // no selectedOptions read.
  assert.doesNotMatch(p, /<select/);
  assert.doesNotMatch(p, /multiple/);
  assert.doesNotMatch(p, /selectedOptions/);
  // No call site may keep promising the modifier either.
  for (const f of ['./pages/AdminModels.tsx', './components/OwnedModelTable.tsx']) {
    assert.doesNotMatch(src(f), /Ctrl\/⌘-click/);
  }
  // The ghost contract survived the redesign (scan2 #27 pins the internals;
  // this pins that the checkbox list still commits ghost-free payloads).
  assert.match(p, /\.filter\(\(id\) => knownIds\.has\(id\)\)/);
  assert.match(p, /removed users are pruned on save/);
});

test('#53 groups get the drawer treatment', () => {
  const am = src('./pages/AdminModels.tsx');
  const gd = am.slice(am.indexOf('function GroupDrawer'), am.indexOf('---------- price calculator'));
  assert.ok((gd.match(/<DrawerRow/g) ?? []).length >= 4, 'group drawer rows collapsed');
  assert.ok(gd.includes('Pool mode (expose members)'), 'pool-mode row missing');
  assert.ok(gd.includes('#31'), 'pool-mode explanation must name #31');
  assert.ok(gd.includes('Edit members'), 'member editor entry missing');
  assert.ok(gd.includes('Delete group'), 'delete affordance missing');
  // Members show weight AND position in the drawer.
  assert.match(gd, /w \{fmtWeight\(mem\.weight\)\} · pos \{mem\.position\}/);
  // The compact group table keeps the two quick toggles.
  const gt = am.slice(am.indexOf('<h3>Model groups</h3>'), am.indexOf('function ModelDrawer'));
  assert.match(gt, /ariaLabel=\{`Enable group \$\{g\.name\}`\}/);
  assert.match(gt, /ariaLabel=\{`Expose members of group \$\{g\.name\}`\}/);
});

test('#53 the drawer is a focus-trapped dialog with a responsive scrim', () => {
  const d = src('./components/Drawer.tsx');
  assert.match(d, /role="dialog"/);
  assert.match(d, /aria-modal="true"/);
  assert.match(d, /e\.key === 'Escape'/);
  // Focus returns to the opener (the Modal's #41 contract).
  assert.match(d, /openerRef\.current\?\.focus\?\.\(\)/);
  assert.match(d, /drawer-scrim/);
  const css = src('./styles.css');
  assert.match(css, /\.drawer-scrim \{/);
  // Narrow widths: dark scrim + full-width drawer + the table sheds its
  // non-essential columns (inside the ≤720px media block).
  const narrow = css.slice(css.indexOf('@media (max-width: 720px)'));
  assert.match(narrow, /\.drawer-scrim \{\n\s*background: rgba\(0, 0, 0, 0\.55\)/);
  assert.match(narrow, /\.drawer \{\n\s*width: 100%/);
  assert.match(narrow, /\.col-owner,\s*\n?\s*\.col-metrics \{\n\s*display: none/);
});
