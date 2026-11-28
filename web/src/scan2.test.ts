// Source-level pins for the scan-2 (whole-repo ocr scan) web fixes that live
// in JSX or hook wiring the node test runner cannot execute — same pattern
// as hardening.test.ts: read the source, fail the suite when an invariant
// disappears. Pure-logic siblings are tested directly (settingsPut,
// groupSpeed, utilaxis, format).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#27 allowlist picker keeps ghost ids visible and committed', () => {
  // Ids missing from the users prop (deleted users are never stripped from
  // a stored allowlist) must get a placeholder option: an onChange that
  // rebuilds from visible selectedOptions alone silently dropped them.
  const p = src('./components/UserAllowlistPicker.tsx');
  assert.match(p, /const ghosts = ids\.filter\(\(id\) => !knownIds\.has\(id\)\)/);
  assert.match(p, /\{ghosts\.map\(\(id\) => \(/);
  assert.match(p, /removed user #\$\{id\}/);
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
});

test('#41 AdminModels fails closed on unknown backends and revalidates them', () => {
  const am = src('./pages/AdminModels.tsx');
  // A backend_id absent from the snapshot is synthetic-locked (fail closed),
  // and a fresh model list revalidates the backend list it is computed from.
  assert.match(am, /!knownBackendIds\.has\(m\.backend_id\)/);
  assert.match(am, /backends\.reload\(\)/);
});

test('#53 the one-time invite code modal cannot be dismissed by accident', () => {
  const inv = src('./pages/Invites.tsx');
  const shown = inv.slice(inv.indexOf('function ShownCodeModal'));
  assert.match(shown, /<Modal[^>]*dismissable=\{false\}/);
});

test('#37 audit empty branch surfaces a failed refresh', () => {
  const a = src('./pages/AdminAudit.tsx');
  // The "Nothing matches" branch must carry the error banner too — a zero-
  // entry page followed by a 500 refresh must not read as an empty log.
  assert.match(
    a,
    /data\.error && \(\s*<Banner>Refresh failed — showing the last loaded page\. \{data\.error\}<\/Banner>\s*\)\}\s*<Empty label="Nothing matches/,
  );
});

test('#50/#71 cleared date bounds are rejected instead of a hidden default window', () => {
  for (const f of ['./pages/History.tsx', './pages/Usage.tsx']) {
    const p = src(f);
    assert.match(p, /const rangeInvalid = from === '' \|\| to === '' \|\| from > to;/);
    assert.match(p, /default last-30-days window/);
  }
});

test('#69 currency validation mirrors the server 2–5 letter contract', () => {
  const s = src('./pages/Settings.tsx');
  assert.match(s, /\^\[A-Z\]\{2,5\}\$/);
  assert.match(s, /maxLength=\{5\}/);
  assert.doesNotMatch(s, /\[A-Z\]\{3\}/);
});

test('#9 display-name check counts UTF-8 bytes', () => {
  const m = src('./components/AccountModal.tsx');
  assert.match(m, /utf8ByteLen\(next\) > 64/);
});

test('#43 group speed cells route through the pure dash rule', () => {
  const m = src('./pages/Models.tsx');
  assert.match(m, /groupSpeedLabel\(r\?\.bench_tok_per_s/);
  assert.match(m, /groupSpeedLabel\(r\?\.bench_pp_tok_per_s/);
});

test('#49 utilization axis routes through the pure max(cap, peak) rule', () => {
  assert.match(src('./pages/Dashboard.tsx'), /utilAxisMax\(data\?\.util \?\? \[\]\)/);
});
