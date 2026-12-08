// Source-level pins for the scan-2 (whole-repo ocr scan) web fixes that live
// in JSX or hook wiring the node test runner cannot execute — same pattern
// as hardening.test.ts: read the source, fail the suite when an invariant
// disappears. Pure-logic siblings are tested directly (settingsPut,
// groupSpeed, dateRange, utilaxis, format, api).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#27 allowlist picker: ghosts visible, stripped from the commit, noted', () => {
  const p = src('./components/UserAllowlistPicker.tsx');
  // Visible: each ghost id gets a placeholder option (honesty layer), and
  // ghosts are only computed once the users list has actually arrived —
  // mid-flight every real user would mislabel as removed (ocr round).
  assert.match(p, /const ghosts = users \? ids\.filter\(\(id\) => !knownIds\.has\(id\)\) : \[\]/);
  // The loading state stays gated on "nothing on screen yet" (#50 moved the
  // ternary chain into early-return components; the gate itself is the pin).
  assert.match(p, /loading && known\.length === 0/);
  assert.match(p, /\{ghosts\.map\(\(id\) => \(/);
  assert.match(p, /removed user #\$\{id\}/);
  // Committed: ghosts never ride the payload — the server rejects lists
  // containing unresolvable ids, so keeping them would make the row
  // unsaveable with a raw 400 (ocr round HIGH).
  assert.match(p, /\.filter\(\(id\) => knownIds\.has\(id\)\)/);
  // Noted: the operator sees that ghosts are pruned on save.
  assert.match(p, /removed users are pruned on save/);
});

test('#55 Keys guards are row-level and create shares the ref pattern', () => {
  const keys = src('./pages/Keys.tsx');
  // Rotate and Delete share one row tag: they can no longer interleave
  // (delete landing under an in-flight rotate used to pop a secret modal
  // for a removed server).
  assert.match(keys, /begin\(`peer-\$\{id\}`, 'rotate'\)/);
  assert.match(keys, /begin\(`peer-\$\{id\}`, 'delete'\)/);
  assert.doesNotMatch(keys, /begin\(`rotate-/);
  assert.doesNotMatch(keys, /begin\(`delete-/);
  // Create uses the same synchronous ref guard its own comment demands.
  assert.match(keys, /begin\('create', 'create'\)/);
  assert.doesNotMatch(keys, /setBusy/);
  // Action values are a union, not a bare string: a typo cannot silently
  // block the row while breaking the in-flight button label.
  assert.match(keys, /type PendingAction = 'create' \| 'revoke' \| 'rotate' \| 'delete'/);
  // An arm made before the row guard landed must not survive it: the guard
  // rides the arm's identity (#197 — the arm is labelled with it, so a changed
  // identity makes the arm inert). The identities are namespaced per action
  // (#148 review) — a shared namespace let React reuse the armed Revoke fiber
  // as the Delete button on a live→revoked transition, so the guarantee only
  // holds if the two actions cannot produce the same identity.
  assert.match(keys, /identity=\{confirmKey\('delete', pending\[`peer-\$\{p\.id\}`\]\)\}/);
  assert.match(keys, /identity=\{confirmKey\('revoke', pending\[`key-\$\{k\.id\}`\]\)\}/);
  assert.match(keys, /identity=\{confirmKey\('delete', pending\[`key-\$\{k\.id\}`\]\)\}/);
  assert.doesNotMatch(keys, /identity=\{pending\[/, 'no ConfirmButton identifies itself with the bare guard value');
});

test('the shown-once secret modal on Keys cannot be dismissed by accident', () => {
  // Same hazard scan2 #53 closed for invite codes: a stray overlay click
  // or Escape destroys a freshly minted key/token forever (ocr round).
  const keys = src('./pages/Keys.tsx');
  assert.match(
    keys,
    /<Modal title=\{shown\.title\} onClose=\{\(\) => setShown\(null\)\} dismissable=\{false\}>/,
  );
});

test('#41 AdminModels fails closed on unknown backends and revalidates them', () => {
  const am = src('./pages/AdminModels.tsx');
  // The badge stays pure: only true synthetic rows claim federation.
  assert.match(am, /const isSynthetic = \(m: CatalogModel\) => syntheticBackendIds\.has\(m\.backend_id\);/);
  // The edit gate is the fail-closed lock: unknown ids and a missing list
  // lock the row even when it is not actually synthetic.
  assert.match(am, /const isLocked = \(m: CatalogModel\) =>/);
  assert.match(am, /!knownBackendIds\.has\(m\.backend_id\)/);
  // Revalidation only when the guard actually fails — no mount-time
  // duplicate of the backends load (ocr round).
  assert.match(am, /models\.data\.every\(\(m\) => knownBackendIds\.has\(m\.backend_id\)\)\) return/);
  assert.match(am, /backends\.reload\(\)/);
  // Errored-stale is told apart from the no-list fail-closed case, with a
  // Retry affordance (the #41 two-case pattern).
  assert.match(am, /Backend list refresh failed — locks follow the last loaded list/);
  assert.match(am, /Backend list unavailable — model rows stay locked/);
});

test('#53 the one-time invite code modal cannot be dismissed by accident', () => {
  const inv = src('./components/InvitesSection.tsx');
  // #140: the reveal is now the code-view branch of the create dialog (one
  // mounted Modal keeps the focus opener alive) — the branch must still
  // render its Modal undismissable, Done is the only exit.
  const shown = inv.slice(inv.indexOf('if (shown)'));
  assert.match(shown, /<Modal[^>]*dismissable=\{false\}/);
  // The invite label shares the byte cap: a CJK label must not die on POST.
  assert.match(inv, /utf8ByteLen\(label\.trim\(\)\) > DISPLAY_NAME_MAX_BYTES/);
});

test('#37 audit empty branch surfaces a failed refresh (one hoisted copy)', () => {
  const a = src('./pages/AdminAudit.tsx');
  // The failed-refresh banner is hoisted once and rendered in BOTH the
  // empty and the table branch — a zero-entry page followed by a 500
  // refresh must not read as an empty log, and the copy cannot drift.
  assert.match(a, /const refreshFailed = data\.error \? \(/);
  assert.match(a, /Refresh failed — showing the last loaded page/);
  assert.equal((a.match(/\{refreshFailed\}/g) ?? []).length, 2);
});

test('#50/#71 cleared date bounds rejected via the shared rule module', () => {
  for (const f of ['./pages/History.tsx', './pages/Usage.tsx']) {
    const p = src(f);
    assert.match(p, /const rangeProblem = dateRangeProblem\(from, to\);/);
    assert.match(p, /const rangeInvalid = rangeProblem !== null;/);
    assert.match(p, /\{rangeProblem && <Banner>\{dateRangeBanner\(rangeProblem\)\}<\/Banner>\}/);
    // The data panels hide while the range is blocked: no zero-filled
    // cards or "No … in this range." claiming a query that never ran.
    assert.match(p, /\{!rangeInvalid && \(/);
  }
});

test('#69 currency validation mirrors the server 2–5 letter contract', () => {
  const s = src('./pages/Settings.tsx');
  assert.match(s, /\^\[A-Z\]\{2,5\}\$/);
  assert.match(s, /maxLength=\{5\}/);
  assert.doesNotMatch(s, /\[A-Z\]\{3\}/);
});

test('#9 display-name check counts UTF-8 bytes against the shared cap', () => {
  const m = src('./components/AccountModal.tsx');
  assert.match(m, /utf8ByteLen\(next\) > DISPLAY_NAME_MAX_BYTES/);
  assert.match(src('./format.ts'), /export const DISPLAY_NAME_MAX_BYTES = 64/);
});

test('#43 group speed cells route through the pure dash rule', () => {
  const m = src('./pages/Models.tsx');
  assert.match(m, /groupSpeedLabel\(r\?\.bench_tok_per_s/);
  assert.match(m, /groupSpeedLabel\(r\?\.bench_pp_tok_per_s/);
  // The price columns share the span skeleton — no drift between families.
  assert.match(m, /spanLabel\(r, m\.ranges\?\.count, fmt\)/);
});

test('#49 utilization axis routes through the pure max(cap, peak) rule', () => {
  assert.match(src('./pages/Dashboard.tsx'), /utilAxisMax\(data\?\.util \?\? \[\]\)/);
});
