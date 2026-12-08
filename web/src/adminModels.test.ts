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
  // Its cell stops propagation while the toggle can actually flip: flipping
  // Enabled must never pop the drawer open (whole-row-click contract, owner
  // round 2). A read-only row (locked, not hub-borrowed) has nothing to flip,
  // so its click bubbles and the row opens the drawer (#141, the group-table
  // rule from review #53 applied to model rows).
  assert.match(table, /if \(!\(isLocked\(m\) && !hubBorrowed\(m\)\)\) e\.stopPropagation\(\)/);
  // Share moved OUT of the table into the drawer (owner round 2): no
  // editable control may sit in the table slice anymore (the read-only
  // Access badges print the value but change nothing)…
  assert.doesNotMatch(table, /<select/);
  assert.doesNotMatch(table, /fed_visibility: e\.target/);
  // …and the drawer Share row carries the full editable path (same
  // safePatch/optimistic-merge/409-revert the old table cell had). The
  // select lives in the flat shareValue helper the drawer row calls —
  // the drawer pin proves the row exists; the helper pins prove the path.
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  // #116: the helper gained the hubBorrowed flag (the hub-side borrowed door
  // renders the editable select there too) — the editable path is unchanged.
  assert.match(drawer, /shareValue\(m, locked, synthetic, fedRole, patch, hubBorrowed\)/);
  assert.match(am, /aria-label=\{`Federation sharing of \$\{m\.name\}`\}/);
  assert.match(am, /safePatch\(patch, m\.id, \{ fed_visibility: e\.target\.value as FedVisibility \}\)/);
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
  // Most of the copy is computed by module-level helpers the drawer renders
  // (shareHelp / speedHelp), so the strings assert against the whole file —
  // the label pins above prove the row exists; these prove the copy is present.
  for (const help of [
    'listed on /v1/models and the dashboard',
    '0 = free',
    '0 = unset',
    'default 80',
    'jump',
    'Benchmarked',
  ]) {
    assert.ok(am.includes(help), `helper text missing: ${help}`);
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

test('#145 group publish verdict + hub-price picker pins', () => {
  const am = src('./pages/AdminModels.tsx');
  const gd = am.slice(am.indexOf('function GroupDrawer'), am.indexOf('---------- price calculator'));
  // The publish verdict row renders ONLY from the server-carried state
  // (unknown never renders as a verdict): honest badge classes, and the
  // hold reason as visible copy, not tooltip-only.
  assert.ok(gd.includes('{g.publish && ('), 'publish verdict row missing');
  assert.match(gd, /className="badge ok"/);
  assert.match(gd, /className="badge err"/);
  assert.match(gd, /<p className="drawer-help">\{g\.publish\.problem\}<\/p>/);
  // The hub-price picker is spoke-only AND local-groups-only (a federated
  // group's price is the hub's — the picker would silently no-op), and it is
  // tri-state: the empty option clears (null → the uniform-member rule
  // governs), one option per member, committed through the page's single
  // patchGroup path (onPatch).
  assert.match(gd, /\{fedRole === 'spoke' && !g\.federated && \(/);
  assert.match(gd, /label="Hub price"/);
  assert.match(gd, /value=\{g\.price_model_id \?\? ''\}/);
  assert.match(gd, /price_model_id: e\.target\.value === '' \? null : Number\(e\.target\.value\)/);
  assert.ok(gd.includes('Uniform member prices (default)'), 'uniform-rule option missing');
  // The member list marks the price source inline (picker + list = one story).
  assert.match(gd, /isPrice && ' · hub price'/);
  // The group table carries the HELD verdict (the actionable one) with the
  // problem as tooltip; published needs no badge — absence reads as fine.
  const gt = am.slice(am.indexOf('<h3>Model groups</h3>'), am.indexOf('function ModelDrawer'));
  assert.match(gt, /g\.publish && !g\.publish\.published/);
  assert.match(gt, /publish held/);
  // api.ts carries the tri-state patch field and the verdict type.
  const api = src('./api.ts');
  assert.match(api, /price_model_id: number \| null;/);
  assert.match(api, /export interface GroupPublishState/);
});

test('#53 final owner round: read-only visibility + share indicators on each model row', () => {
  const am = src('./pages/AdminModels.tsx');
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  // A dedicated Access column prints BOTH states per row — glanceable
  // without opening the drawer, editing stays in the drawer.
  assert.match(table, /<th\s*\n?\s*scope="col"\s*\n?\s*className="col-access"/);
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
  // Shares two surfaces: the table Access cell hides the share tag for
  // spoke-side synthetic rows, the drawer's Share row shows the manager's
  // copy. #116 narrowed this pin: on a HUB the stored fed_visibility is now
  // real (the materializer writes 'all', the admin door edits it), so
  // hub-side borrowed rows print the tag again — the guard hides only what
  // is still inert (spoke-side borrowed rows). Both surfaces come from the
  // flat shareValue/shareHelp helpers (no nested ternaries).
  const am = src('./pages/AdminModels.tsx');
  // Table: share tag behind the synthetic-minus-hub-borrowed guard;
  // visibility stays unconditional (it is a real local fact on borrowed
  // rows).
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  const accessCell = table.match(/<td className="col-access">([\s\S]*?)<\/td>/);
  assert.ok(accessCell, 'access column cell not found');
  const guard = accessCell[1].indexOf('{(!isSynthetic(m) || hubBorrowed(m)) && (');
  assert.ok(guard > 0, 'share tag must sit behind the isSynthetic/hubBorrowed guard (#116)');
  assert.match(accessCell[1].slice(guard), /FED_VISIBILITY_LABELS\[m\.fed_visibility\]/);
  assert.ok(
    accessCell[1].indexOf('{m.visibility}') < guard,
    'visibility tag stays unconditional — only the share tag is gated',
  );
  // Drawer: the value renders via the flat helper; spoke-side synthetic →
  // the effective value (#114, below); own or hub-side fail-closed lock →
  // stored label.
  const helper = (re) => assert.match(am, re);
  helper(new RegExp('function shareValue\\(\\s*m: CatalogModel,\\s*locked: boolean,\\s*synthetic: boolean,\\s*role: string \\| undefined,\\s*patch: ModelPatchFn,\\s*hubBorrowed = false,?\\s*\\)'));
  helper(/synthetic && role === 'spoke'\s*\n\s*\? <span className="dim">\{borrowedShareValue\(\)\}<\/span>/);
  helper(/<span>\{FED_VISIBILITY_LABELS\[m\.fed_visibility\]\}<\/span>/);
  // Role-aware copy: a spoke only consumes borrowed rows locally; a hub
  // decides re-sharing itself (#116 inherit-or-override). Own rows keep the
  // role-neutral fedShareTitle.
  helper(/role === 'spoke'/); // helper param, called with fedRole
  helper(/A spoke never re-advertises a borrowed row and never serves it onward/);
  helper(/this hub re-advertises it to its other spokes and serves their requests/);
  helper(/decided by the peer that provides this row/);
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /shareHelp\(synthetic, fedRole\)/);
  assert.match(drawer, /shareValue\(m, locked, synthetic, fedRole, patch, hubBorrowed\)/);
});

test('#114 borrowed rows print the EFFECTIVE share value — spoke only (#116)', () => {
  // #114's hub-side twin ('all · via relay') is RETIRED by #116: on a hub the
  // stored fed_visibility is now the admin's own switch (the materializer
  // writes 'all', the door edits it), so the hub renders the editable select
  // and no read-only copy. What survives: a SPOKE never re-advertises a
  // borrowed row, so there the effective value stays 'off · local only',
  // read-only — the provider's catalog is the real switch on a spoke.
  const am = src('./pages/AdminModels.tsx');
  // One flat helper, no role parameter anymore (the hub branch is gone).
  assert.match(am, /function borrowedShareValue\(\): string \{/);
  assert.match(am, /return 'off · local only';/);
  // The read-only cell only feeds the spoke-side synthetic lock; the hub-side
  // borrowed row takes the editable select (hubBorrowed branch first).
  const shareValue = am.slice(am.indexOf('function shareValue'), am.indexOf('// ---------- model details drawer'));
  assert.match(shareValue, /synthetic && role === 'spoke'/);
  assert.match(shareValue, /<span className="dim">\{borrowedShareValue\(\)\}<\/span>/);
  assert.doesNotMatch(am, /all · via relay/);
  // The spoke tooltip keeps the stored-value explanation: on a spoke the
  // stored flag is still inert (materialization never writes it there).
  assert.match(am, /The stored value is “off” by design — materialization never writes it/);
  // ocr #114: the stored-value sentence exists ONCE (a const the copy
  // interpolates).
  assert.match(am, /const stored = 'The stored value is “off” by design — materialization never writes it'/);
  assert.match(am, /\$\{stored\} — and editing it here does nothing/); // spoke copy
});

test('#105 audit: borrowed rows print pp and tg as not-shared, not a measured 0', () => {
  // bench_pp_tok_per_s NEVER crosses the catalog wire (catalogModelCols /
  // CatalogModel carry neither, nor bench_at) and bench_tok_per_s is
  // omitempty — a provider that never measured a speed publishes nothing,
  // landing 0 on the borrowed row. 0 is "not published", not a measured
  // zero: both surfaces print the em-dash. Own rows keep 0-means-unset.
  const am = src('./pages/AdminModels.tsx');
  // ONE formatter shared by the table summary and the drawer — they must
  // not drift apart.
  assert.match(am, /function speedLabel\(m: CatalogModel, synthetic: boolean\)/);
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  assert.match(table, /\{speedLabel\(m, isSynthetic\(m\)\)\}/);
  assert.match(table, /speedTooltip\(m, isSynthetic\(m\)\)/);
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /speedHelp\(m, synthetic\)/);
  assert.match(drawer, /<span className="mono">\{speedLabel\(m, synthetic\)\}<\/span>/);
  // Helper internals: both pp/tg paths, both tooltip cases.
  assert.match(am, /const tg = m\.bench_tok_per_s \? m\.bench_tok_per_s\.toFixed\(1\) : '—';/);
  assert.match(am, /tg \$\{tg\} · pp — tok\/s/); // synthetic: both dashed
  assert.match(am, /tg not published · pp not shared/); // unset tg tooltip
  assert.match(am, /tg mirrored from the provider · pp not shared/); // set tg tooltip
  assert.match(am, /tg mirrors the provider’s published speed \(— = not published\)/);
  assert.match(am, /m\.bench_pp_tok_per_s \? m\.bench_pp_tok_per_s\.toFixed\(0\) : '0'/); // own rows
  assert.match(am, /run a benchmark to measure/); // own-row copy untouched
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

test('#118 the drawer carries the per-image price with the unit spelled out', () => {
  const am = src('./pages/AdminModels.tsx');
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  // Its own row, not a fifth cell in "Prices per 1M": the unit is PER
  // IMAGE, not per 1M — but the box displays/commits in CURRENCY like its
  // token-price neighbours (#118 ocr: raw micro-units beside currency
  // boxes is the trap where typing "0.04" rounds to 0 and images go free).
  assert.match(drawer, /label=\{`Price per image\$\{currency/);
  assert.match(drawer, /Charged per image/);
  assert.match(drawer, /Price per image of \$\{m\.name\}/);
  assert.match(drawer, /price_image: Math\.round\(n \* 1e6\)/);
  assert.doesNotMatch(drawer, /price_image: Math\.round\(n\)/);
  // The locked (synthetic) shape prints the converted value WITH the unit.
  assert.match(drawer, /\{microToPerM\(m\.price_image\)\} per image/);
});

test('#118 the client types carry price_image', () => {
  const api = src('./api.ts');
  // ModelPatch (PATCH body) and CatalogModel (the admin row) both carry it.
  assert.equal((api.match(/price_image: number;/g) ?? []).length >= 2, true,
    'price_image must ride both ModelPatch and CatalogModel');
});
