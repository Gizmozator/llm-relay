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
});

test('#53 owner round: every drawer trigger sits in the left region; the row opens the drawer', () => {
  const am = src('./pages/AdminModels.tsx');
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  // Whole-row click opens the drawer (owner round 2).
  assert.match(table, /<tr key=\{m\.id\} className="row-click" onClick=\{\(\) => setDrawerModelId\(m\.id\)\}/);
  // The name cell (first column — the region the drawer never covers) holds
  // the name as a link-button: the focusable keyboard/AT trigger.
  const nameCell = table.match(/<td className="model-name">([\s\S]*?)<\/td>/);
  assert.ok(nameCell, 'name column not found');
  assert.match(nameCell[1], /className="model-name-link mono"/);
  assert.match(nameCell[1], /onClick=\{\(\) => setDrawerModelId\(m\.id\)\}/);
  // Owner round 3: the explicit Details button is gone — the row click and
  // the name link are the triggers; nothing may sit at the right edge.
  assert.doesNotMatch(table, /Details for \$\{m\.name\}/);
  assert.doesNotMatch(table, /<th className="actions">Details/);
  assert.doesNotMatch(table, /className="actions">\s*\n\s*<button/);
});

test('#53 quick toggles stay one-click in the table (Enabled only)', () => {
  const am = src('./pages/AdminModels.tsx');
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  // Enabled: the switch itself, not a drawer trip.
  assert.match(table, /<Toggle[\s\S]*?ariaLabel=\{`Enable \$\{m\.name\}`\}/);
  // Its cell stops propagation: flipping Enabled must never pop the drawer
  // open (whole-row-click contract, owner round 2).
  assert.match(table, /<td onClick=\{\(e\) => e\.stopPropagation\(\)\}>/);
  // Share moved OUT of the table into the drawer (owner round 2): no
  // editable control may sit in the table slice anymore (the read-only
  // Access badges print the value but change nothing)…
  assert.doesNotMatch(table, /<select/);
  assert.doesNotMatch(table, /fed_visibility: e\.target/);
  // …and the drawer Share row carries the full editable path (same
  // safePatch/optimistic-merge/409-revert the old table cell had).
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /aria-label=\{`Federation sharing of \$\{m\.name\}`\}/);
  assert.match(drawer, /safePatch\(patch, m\.id, \{ fed_visibility: e\.target\.value as FedVisibility \}\)/);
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
    'Fast-pass settings',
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

test('#53 owner round 4: output-limit and fast-pass rows use named sub-fields with hints', () => {
  const am = src('./pages/AdminModels.tsx');
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  // Engine output limits: the two inputs carry full-word sub-labels and the
  // helper says in plain language that the relay does NOT enforce them.
  assert.ok(drawer.includes('drawer-field-label">Max output cap<'), 'cap sub-label missing');
  assert.ok(drawer.includes('drawer-field-label">Default output<'), 'default sub-label missing');
  assert.match(drawer, /does NOT enforce them/);
  // Fast-pass settings (owner amendment: not "schedule"): three named
  // sub-fields, each with its own visible hint, no "FP …" abbreviations.
  assert.match(drawer, /label="Fast-pass settings"/);
  assert.doesNotMatch(drawer, /FP window|FP limit|FP slots/);
  for (const sub of ['Active hours', 'Daytime max streams', 'Priority slots']) {
    assert.ok(drawer.includes(`drawer-field-label">${sub}<`), `sub-field label missing: ${sub}`);
  }
  for (const hint of [
    'End before start = wraps past',
    '0 = use Max parallel',
    '0 = unlimited',
  ]) {
    assert.ok(drawer.includes(hint), `sub-field hint missing: ${hint}`);
  }
  assert.match(drawer, /skip the queue during the active window/);
  // The sub-field pattern exists in CSS (label + muted hint under the input).
  const css = src('./styles.css');
  assert.match(css, /\.drawer-fields \{/);
  assert.match(css, /\.drawer-field-hint \{[^}]*font-size: 11px/);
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
  // Owner rounds: group rows are whole-row clickable with the name link in
  // the first column, no Details button or right-edge column anywhere, and
  // both toggle cells stop propagation so toggling never opens the drawer.
  assert.match(gt, /<tr key=\{g\.id\} className="row-click" onClick=\{\(\) => setDrawerGroupId\(g\.id\)\}/);
  assert.match(gt, /className="model-name-link mono"/);
  assert.doesNotMatch(gt, /Details for group \$\{g\.name\}/);
  assert.doesNotMatch(gt, /<th className="actions">Details/);
  // Pool-mode is always actionable → plain stopPropagation; the Enabled cell
  // stops only when its toggle can actually flip (review #53: a disabled
  // toggle must let the click bubble so the row opens the drawer).
  assert.ok(
    (gt.match(/onClick=\{\(e\) => e\.stopPropagation\(\)\}/g) ?? []).length >= 1,
    'pool-mode cell must stopPropagation',
  );
  assert.match(gt, /if \(g\.enabled \|\| g\.members\.length > 0\) e\.stopPropagation\(\)/);
});

test('#53 final owner round: read-only visibility + share indicators on each model row', () => {
  const am = src('./pages/AdminModels.tsx');
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  // A dedicated Access column prints BOTH states per row — glanceable
  // without opening the drawer, editing stays in the drawer.
  assert.match(table, /<th\s*\n?\s*className="col-access"/);
  const accessCell = table.match(/<td className="col-access">([\s\S]*?)<\/td>/);
  assert.ok(accessCell, 'access column cell not found');
  assert.match(accessCell[1], /\{m\.visibility\}/);
  assert.match(accessCell[1], /\{FED_VISIBILITY_LABELS\[m\.fed_visibility\]\}/);
  // Read-only: plain muted tags with short tooltips, never controls — and
  // they sit in the table, so a click still bubbles to the row handler.
  assert.match(accessCell[1], /className="tag"/);
  assert.doesNotMatch(accessCell[1], /<select|<input|onChange/);
  assert.ok(
    !/<td className="col-access"[^>]*onClick/.test(table),
    'access cell must not stopPropagation (row click stays the trigger)',
  );
});

test('#105 synthetic rows never print the inert share value', () => {
  const am = src('./pages/AdminModels.tsx');
  // Table: the share tag renders only for non-synthetic rows — materialization
  // never writes a borrowed row's fed_visibility (stays 'off' → 'local') while
  // the relay in fact forwards the row to every peer but its origin, so the
  // stored label was a lie. The federation badge marks the row instead.
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  const accessCell = table.match(/<td className="col-access">([\s\S]*?)<\/td>/);
  assert.ok(accessCell, 'access column cell not found');
  const guard = accessCell[1].indexOf('{!isSynthetic(m) && (');
  assert.ok(guard > 0, 'share tag must sit behind an isSynthetic guard');
  assert.match(accessCell[1].slice(guard), /FED_VISIBILITY_LABELS\[m\.fed_visibility\]/);
  assert.ok(
    accessCell[1].indexOf('{m.visibility}') < guard,
    'visibility tag stays unconditional — only the share tag is gated',
  );
  // Drawer: a synthetic row shows the neutral copy (composing with the lock
  // banner and the Federation row); an own locked row still prints its real
  // share label, and the editable select path is untouched.
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /synthetic \? \(\s*\n\s*<span className="dim">managed by the peer<\/span>/);
  assert.match(drawer, /<span>\{FED_VISIBILITY_LABELS\[m\.fed_visibility\]\}<\/span>/);
  assert.match(drawer, /decided by the peer that provides this row/);
  // #105 push-vs-serve verdict (owner check): borrowed rows ARE re-shared —
  // the hub relays the provider's catalog to its other spokes (catalog.go
  // pushHubCatalog relay frames) and serves them (fedShareVisible merged
  // pool) — so the copy must say so, not hint at local-only.
  assert.match(drawer, /re-advertises and serves it to its other peers/);
});

test('#105 audit: borrowed rows print pp as not-shared, not a measured 0', () => {
  // bench_pp_tok_per_s and bench_at never cross the catalog wire
  // (catalogModelCols / CatalogModel carry neither) — a borrowed row's pp is
  // always 0 = "not shared", and its tg is the provider's benchmark, not a
  // local manual value. Printing 0 + "speeds set manually" was the #105
  // inert-value lie on the speed cells.
  const am = src('./pages/AdminModels.tsx');
  // Table summary: em-dash behind the synthetic guard; the tooltip names the
  // provider instead of claiming manual speeds.
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  assert.match(table, /isSynthetic\(m\) \? '—' : m\.bench_pp_tok_per_s/);
  assert.match(table, /tg mirrored from the provider · pp not shared/);
  // Drawer: same dash, guarded on synthetic — an own locked row keeps its
  // real pp — and the help names the source instead of "Manual values".
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /synthetic \? '—' : m\.bench_pp_tok_per_s/);
  assert.match(drawer, /is mirrored from the provider’s catalog/);
  // Own-row copy untouched: benchmark help and the real-pp render stay.
  assert.match(drawer, /run a benchmark to measure/);
  assert.match(drawer, /m\.bench_pp_tok_per_s \? m\.bench_pp_tok_per_s\.toFixed\(0\) : '0'/);
});

test('#53 review: drawer keyboard trap yields to stacked modals', () => {
  const d = src('./components/Drawer.tsx');
  const onKey = d.slice(d.indexOf('const onKey'));
  // While a modal is mounted the drawer trap must go fully inert — the guard
  // sits BEFORE the Escape/Tab logic, else the two traps fight over Tab and
  // one Escape closes both dialogs.
  const guard = onKey.indexOf("document.querySelector('.modal-overlay')");
  assert.ok(guard >= 0, 'modal guard missing');
  assert.ok(guard < onKey.indexOf("e.key === 'Escape'"), 'guard must precede Escape handling');
  // Opener ref follows the row switch (focus returns to the LAST trigger).
  assert.match(d, /target\?: string \| number/);
  assert.match(d, /\}, \[target\]\);/);
  // The aria-modal trade-off is a recorded decision, not an accident.
  assert.match(d, /aria-modal while the table stays mouse-browsable/);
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
  // Owner round: the overlay lets pointer events through on wide screens
  // (the table stays browsable under the open drawer; only the panel
  // itself takes clicks), and rows say "clickable" with their cursor.
  assert.match(css, /\.drawer-overlay \{[^}]*pointer-events: none/);
  assert.match(css, /\.drawer \{[^}]*pointer-events: auto/);
  assert.match(css, /tr\.row-click \{[^}]*cursor: pointer/);
  // Narrow widths: dark scrim + full-width drawer + the table sheds its
  // non-essential columns (inside the ≤720px media block) — and the scrim
  // re-arms there, so click-away closes again.
  const narrow = css.slice(css.indexOf('@media (max-width: 720px)'));
  assert.match(narrow, /\.drawer-scrim \{\n\s*background: rgba\(0, 0, 0, 0\.55\)/);
  assert.match(narrow, /\.drawer-scrim \{[^}]*pointer-events: auto/);
  assert.match(narrow, /\.drawer \{\n\s*width: 100%/);
  assert.match(narrow, /\.col-owner,\s*\n?\s*\.col-access,\s*\n?\s*\.col-metrics \{\n\s*display: none/);
});
