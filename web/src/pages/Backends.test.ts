// Source-level pins for the remote-edit modal's token-safety invariants.
// There is no DOM test harness here (node --test only, see statswindow.test.ts
// for the pure-module pattern), and these three invariants live in JSX that a
// loose regression silently re-breaks — so the pin reads the component source
// and fails the suite when one disappears. Each pin maps to a real bug:
// implicit-submit Copy (token destroyed mid-rename), dismissal during the
// rotate round-trip, and a stale "Copied" state across a second rotation.
// The modals live in components/BackendModals.tsx since the #35 review —
// shared with the self-service My servers page.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../components/BackendModals.tsx', import.meta.url), 'utf8');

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
