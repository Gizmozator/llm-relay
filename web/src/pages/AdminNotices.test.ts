// Source-level pins for the notices admin page (#51 attack scan): these
// invariants live in JSX that a loose regression silently re-breaks, and
// there is no DOM harness here (node --test only — the Backends.test.ts
// pattern). Each pin maps to a real finding: a stale form editing the wrong
// notice after an A→B switch, a success path stranding the form on
// "Saving…", a silently cleared expiry, and magic maxLength numbers.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./AdminNotices.tsx', import.meta.url), 'utf8');

test('NoticeModal is keyed on its target (A→B switch remounts, no stale form)', () => {
  const modal = src.slice(src.indexOf('<NoticeModal'), src.indexOf('onSaved'));
  assert.notEqual(modal.length, 0, 'NoticeModal usage present');
  assert.match(modal, /key=\{editing === 'new' \? 'new' : editing\.id\}/);
});

test('submit resets busy in a finally (success path cannot strand the form)', () => {
  const submit = src.slice(src.indexOf('const submit ='), src.indexOf('return (\n    <Modal'));
  assert.match(submit, /finally\s*\{[\s\S]*?setBusy\(false\);/);
  // setBusy(false) must not ALSO be needed in the catch (it was the only
  // reset before — the success path relied on the parent unmounting).
  const catchBlock = submit.match(/catch \(err: unknown\) \{[^}]*\}/);
  assert.ok(catchBlock, 'catch block present');
  assert.ok(!catchBlock[0].includes('setBusy'), 'the busy reset belongs to finally, not the catch');
});

test('the modal refuses to clear an unreadable stored expiry it never touched', () => {
  assert.match(src, /expiryClearUnintended\(storedExpiry, expiry, expiryTouched\)/);
  // The expiry input marks the field as touched on change (an explicit
  // clear stays the admin's call, never a silent side effect).
  assert.match(src, /setExpiryTouched\(true\)/);
});

test('text inputs bound the shared server limits, not magic numbers', () => {
  assert.match(src, /maxLength=\{NOTICE_TITLE_MAX\}/);
  assert.match(src, /maxLength=\{NOTICE_BODY_MAX\}/);
});

test('the list panel uses flat early returns and surfaces stale reloads', () => {
  const panel = src.slice(src.indexOf('function NoticePanel'));
  assert.notEqual(panel.length, src.length, 'NoticePanel present');
  assert.match(panel, /if \(state\.loading && !state\.data\) return <Loading \/>;/);
  assert.match(panel, /state\.stale && !state\.error/);
  // The old nested ternary chain (loading ? … : empty ? (error ? … : …) : …)
  // is prohibited: no `? (` ternary branch may follow another ternary here.
  assert.doesNotMatch(panel, /\? \(\n\s*state\.error \?/);
});
