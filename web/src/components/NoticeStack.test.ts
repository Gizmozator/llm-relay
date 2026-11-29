// Source-level pins for the notice banner stack (#51 attack scan): the
// buttons must never default to type=submit (the Toast.tsx /
// BackendModals.tsx rule — a future call site inside a <form> must not
// submit as a side effect of dismissing), and the stack must be a polite
// live region so notices posted after mount reach screen readers.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./NoticeStack.tsx', import.meta.url), 'utf8');

test('every button carries an explicit type (no implicit form submit)', () => {
  const buttons = src.match(/<button\b[^>]*>/g) ?? [];
  assert.ok(buttons.length >= 2, 'dismiss and more buttons present');
  for (const tag of buttons) {
    assert.match(tag, /\btype=/, `button without type= is an implicit submit: ${tag}`);
  }
});

test('the stack is a polite live region', () => {
  assert.match(src, /aria-live="polite"/);
});
