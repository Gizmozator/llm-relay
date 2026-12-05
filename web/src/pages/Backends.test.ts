// Source-level pins for the Backends page and its modals. There is no DOM
// test harness here (node --test only, see statswindow.test.ts for the
// pure-module pattern), and these invariants live in JSX that a loose
// regression silently re-breaks — so the pins read the component source and
// fail the suite when one disappears.
//
// The first three pins (#35 review) guard the shared modals' token-safety:
// implicit-submit Copy (token destroyed mid-rename), dismissal during the
// rotate round-trip, and a stale "Copied" state across a second rotation.
// The modals live in components/BackendModals.tsx since the #35 review —
// shared with the self-service My backends page.
//
// The rest (#55) guard the Backends page rework: the table is a scan layer
// with the #53 trigger contract (whole-row click + name as the focusable
// trigger, no Details button, no inline expansion — rows never change
// height), every setting is a drawer row with VISIBLE helper text, the API
// key stays masked, and the one-time connect-token lock moved with the
// remote edit flow into the drawer.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../components/BackendModals.tsx', import.meta.url), 'utf8');
const page = readFileSync(new URL('./Backends.tsx', import.meta.url), 'utf8');

/** Slice the source between two literal markers (fails loudly if moved). */
function between(start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
}

test('TokenReveal buttons all carry an explicit type (no implicit form submit)', () => {
  const body = between('export function TokenReveal(', '\n// ---------- add / edit form');
  const buttons = body.match(/<button\b[^>]*>/g) ?? [];
  assert.ok(buttons.length >= 2, 'Copy and acknowledge buttons present');
  for (const tag of buttons) {
    assert.match(tag, /\btype=/, `button without type= is an implicit submit inside the edit form: ${tag}`);
  }
});

test('RemoteRenameModal remounts TokenReveal per token (key={token})', () => {
  const body = between('export function RemoteRenameModal(', '\n// ---------- model sync');
  assert.match(body, /<TokenReveal[^>]*\bkey=\{token\}/);
});

test('RemoteRenameModal stays undismissable while a rotation is in flight or a token is unacknowledged', () => {
  const body = between('export function RemoteRenameModal(', '\n// ---------- model sync');
  assert.match(body, /dismissable=\{!locked\}/);
  assert.match(body, /const locked = busy \|\| tokenPending/);
});

// ---------- #55: the Backends page is a scan layer + drawer ----------

test('#55 the backend table is a scan layer: row-click opens the drawer, nothing expands inline', () => {
  // The #53 row-stability contract: no expansion state may come back — no
  // aria-expanded details toggle, no two-row (main + sub-row) markup, no
  // right-edge action column. Rows never change height.
  assert.doesNotMatch(page, /aria-expanded/, 'an expand toggle reintroduced inline expansion');
  assert.doesNotMatch(page, /sub-row/, 'the two-row expand-swap markup must not come back');
  assert.doesNotMatch(page, /className="actions"/, 'the per-row action column must stay gone');
  assert.doesNotMatch(page, /Details/, 'no Details button — the row click and the name link are the triggers');
  // Whole-row click opens the drawer.
  assert.match(
    page,
    /<tr key=\{b\.id\} className="row-click" onClick=\{\(\) => openDrawer\(b\.id\)\}/,
    'the whole row must open the drawer',
  );
  // The name cell (first column — the region the drawer never covers) holds
  // the name as a link-button: the focusable keyboard/AT trigger.
  const nameCell = page.match(/<td className="model-name">([\s\S]*?)<\/td>/);
  assert.ok(nameCell, 'name column not found');
  assert.match(nameCell[1], /className="model-name-link"/);
  assert.match(nameCell[1], /onClick=\{\(\) => openDrawer\(b\.id\)\}/);
  // The Enabled cell stops propagation: flipping it must never pop the
  // drawer open (whole-row-click contract).
  assert.match(page, /<td onClick=\{\(e\) => e\.stopPropagation\(\)\}>\s*<Toggle/);
  // The read-only summary line is a button that opens the drawer too.
  assert.match(page, /className="model-summary"/);
  assert.match(page, /aria-label=\{`Summary of \$\{b\.name\} — open settings`\}/);
});

test('#55 the drawer renders the LIVE row and switches content on row click', () => {
  // Keyed by id and looked up from the fresh list (the #53 rule): a reload
  // never edits a stale copy, and a vanished row closes the drawer.
  assert.match(page, /const \[drawerBackendId, setDrawerBackendId\] = useState<number \| null>\(null\)/);
  assert.match(page, /\.find\(\(x\) => x\.id === drawerBackendId\)/, 'the drawer must look the row up live');
  assert.match(page, /<Drawer title=\{b\.name\} target=\{b\.id\} onClose=\{onClose\}/, 'target swap keeps the opener-ref contract');
});

test('#55 every backend setting is a drawer row with visible helper text', () => {
  const drawer = page.slice(page.indexOf('function BackendDrawer'));
  for (const label of [
    'Name',
    'Engine URL',
    'API key',
    'Connect token',
    'Owner',
    'Draining',
    'Model sync',
  ]) {
    assert.ok(drawer.includes(`label="${label}"`), `drawer row missing: ${label}`);
  }
  // The models row label interpolates the count, so it is a template.
  assert.ok(drawer.includes('label={`Models in catalog (${b.model_count})`}'), 'models-in-catalog row missing');
  // The danger zone is the #53 block pattern (drawer-row-label span, not a
  // DrawerRow) — same as the model drawer's.
  assert.ok(drawer.includes('drawer-row-label">Danger zone<'), 'danger zone missing');
  assert.ok(drawer.includes('drawer-row-label">Removal<'), 'federation removal explanation missing');
  assert.ok((drawer.match(/<DrawerRow/g) ?? []).length >= 7, 'drawer rows collapsed');
  // Helper text is VISIBLE copy (DrawerRow's help prop), not tooltip-only:
  // the explanations that used to hide behind title= attributes or lived in
  // the edit modal only.
  for (const help of [
    'never shown back',
    'Graceful shutdown',
    'channel registry key',
    'catalog frames',
    'shown exactly once',
    'Model catalog page',
  ]) {
    assert.ok(drawer.includes(help), `helper text missing: ${help}`);
  }
  // Locked/locked-ish states explain themselves: the federation banner and
  // the per-row fed/remote helpers, plus the explained removal block.
  assert.match(drawer, /Materialized by federation/);
  assert.match(drawer, /re-materializes from the next catalog/);
});

test('#55 the API key stays masked: password input, dots for the stored state, empty-string clear', () => {
  const drawer = page.slice(page.indexOf('function BackendDrawer'));
  // The key row renders only where the relay dials the engine itself (local
  // rows): remote rows authenticate with the connect token, federation rows
  // have no key at all.
  assert.match(drawer, /\{!fed && !remote && \(/, 'the API key row must stay local-only');
  // Masked while typing (the modal's type="password" rule moves with it).
  assert.match(drawer, /type="password"/, 'the key input must be a password field');
  // The stored state prints dots — the value itself never reaches the
  // browser (Backend carries has_key only), so nothing else could leak.
  assert.match(drawer, /•••••••• stored/);
  assert.doesNotMatch(drawer, /\{b\.api_key\}/, 'no key value may ever be rendered');
  // Set/replace PATCHes the draft; clear PATCHes the empty string (the
  // existing PATCH contract: api_key "" removes the stored key).
  assert.match(drawer, /patch\(b\.id, \{ api_key: keyDraft\.trim\(\) \}\)/);
  assert.match(drawer, /patch\(b\.id, \{ api_key: '' \}\)/);
});

test('#55 the connect-token rotation keeps the one-time-token lock on the drawer', () => {
  // The invariant RemoteRenameModal pins, moved to the new surface: rotate()
  // kills the old token server-side when it resolves, so the drawer goes
  // undismissable (× / Escape / scrim) AND row switches stay inert until the
  // token is acknowledged — walking away would destroy the only copy.
  assert.match(page, /const tokenPending = rotating \|\| \(issued !== null && !tokenAck\)/);
  assert.match(page, /<Drawer title=\{b\.name\}[^>]*dismissable=\{!tokenPending\}/);
  assert.match(page, /if \(tokenPending\) return;/, 'row switches must be inert while a token is pending');
  // The reveal remounts per token (no stale "Copied" across rotations) and
  // the ack releases the lock.
  assert.match(page, /<TokenReveal\s+key=\{issued\.token\}/);
  assert.match(page, /onAck=\{onAck\}/);
  // Deleting the row mid-rotation would destroy the token with the drawer.
  assert.match(page, /disabled=\{tokenPending\}/);
});

test('#140 the token lock releases when the issuing row vanishes; the created token gates dismissal', () => {
  // The Ack control lives in the drawer: if the issuing row disappears
  // (deleted by another admin/tab, un-materialized by federation on the
  // 10 s poll) the drawer unmounts with the only Ack control, so the lock
  // must release — otherwise every later openDrawer() stays blocked until
  // a full page reload.
  assert.match(page, /issued !== null && drawerBackend\?\.id !== issued\.id/);
  assert.match(page, /setIssued\(null\);\s*setTokenAck\(true\);/);
  // The created-token reveal: the server stores only the hash, so the
  // modal must not close (scrim, × or Escape — all route to onCreated)
  // until the token is explicitly acknowledged.
  const modal = page.slice(page.indexOf('function RemoteCreateModal'));
  assert.match(modal, /<Modal[^>]*dismissable=\{tokenAcked\}/);
  assert.match(modal, /<TokenReveal[^>]*onAck=\{\(\) => setTokenAcked\(true\)\}/);
});

test('#55 creation stays a one-shot modal; the drawer owns editing afterwards', () => {
  // The owner-approved lean: Add (plain + remote) are modals; the Edit
  // modals are gone from this page (My backends keeps its own copy).
  assert.match(page, /<BackendFormModal\s+title="Add backend"/);
  assert.match(page, /<RemoteCreateModal/);
  assert.doesNotMatch(page, /title=\{`Edit backend/, 'the plain edit modal must not come back');
  assert.doesNotMatch(page, /<RemoteRenameModal/, 'remote editing lives in the drawer now');
  // The sync flow stays the existing modal, opened from the drawer row — it
  // stacks above the drawer (the Drawer yields its keyboard trap to modals).
  assert.match(page, /onSync=\{setSyncTarget\}/);
  assert.match(page, /<BackendSyncModal/);
});
