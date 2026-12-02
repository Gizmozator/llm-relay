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

test('the modal clears a stored expiry only through the explicit remove action', () => {
  // The touched heuristic is gone: an already-empty datetime-local cannot
  // fire change (deadlock), and a partially-filled one reports '' while
  // firing change (stray keystroke would arm a silent clear). Emptiness
  // never clears — the PATCH carries expires_at only for a field the admin
  // actually changed, or an explicit Remove.
  assert.doesNotMatch(src, /expiryTouched/);
  assert.match(src, /expires_at: expirySubmitValue\(iso, expiry !== expirySeed, expiryRemoved\)/);
  assert.match(src, /Remove stored expiry/);
  // Picking a date supersedes a pending remove.
  assert.match(src, /if \(e\.target\.value\) setExpiryRemoved\(false\)/);
});

test('Remove stored expiry clears the pre-filled field (readable-stored remove ships null)', () => {
  // The readable-stored case: the field is pre-filled from the stored
  // stamp, so Remove must blank the field too — otherwise submit computes
  // iso from it and the PATCH re-sends the date the banner promised to
  // remove.
  assert.match(src, /setExpiryRemoved\(true\);\s*(?:\/\/[^\n]*\n\s*)*setExpiry\(''\)/);
  // The untouched pre-fill must not count as "picked": the change test
  // compares against the ORIGINAL seed, not against emptiness (a re-sent
  // pre-fill truncates the stored stamp to the minute — silent ≤59 s
  // shift, and <60 s from expiry it truncates into the past → 400).
  assert.match(src, /const expirySeed = toLocalInput\(initial\?\.expires_at \?\? null\)/);
  assert.match(src, /useState\(expirySeed\)/);
});

test('no Banner is nested inside a Field label (invalid HTML, CheckboxField rule)', () => {
  const fields = src.match(/<Field[\s\S]*?<\/Field>/g) ?? [];
  assert.ok(fields.length >= 4, 'form fields present');
  for (const f of fields) {
    assert.ok(!f.includes('<Banner'), 'a Banner inside a Field renders a div inside a label');
  }
});

test('the delete refresh downgrade reuses the shared staleRefresh helper', () => {
  assert.match(src, /staleRefresh\(toast, 'Notice deleted', e\)/);
  // No hand-rolled copy of the shared sentence (it would drift).
  assert.doesNotMatch(src, /could not refresh — the rows shown may be stale/);
});

test('text inputs bound the shared server limits, not magic numbers', () => {
  assert.match(src, /maxLength=\{NOTICE_TITLE_MAX\}/);
  assert.match(src, /maxLength=\{NOTICE_BODY_MAX\}/);
});

test('the list panel uses flat early returns and surfaces stale reloads', () => {
  const panel = src.slice(src.indexOf('function NoticePanel'));
  assert.notEqual(panel.length, src.length, 'NoticePanel present');
  assert.match(panel, /if \(state\.loading && !state\.data\) return <Loading \/>;/);
  // #115 ocr round: the retained-branch Banner is the single failure
  // message — no shared-note double-message on this page.
  assert.match(panel, /Refresh failed — showing the last loaded values/);
  assert.ok(!panel.includes('<StaleNote'));
  // The old nested ternary chain (loading ? … : empty ? (error ? … : …) : …)
  // is prohibited: no `? (` ternary branch may follow another ternary here.
  assert.doesNotMatch(panel, /\? \(\n\s*state\.error \?/);
});
