// Source-level pins for the #140 review round: the EnumSelect revert and the
// password-length gate wiring live in JSX/handler code the node test runner
// cannot execute (no DOM harness — same pattern as hardening.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#140r EnumSelect reverts the pick when the PATCH reports failure', () => {
  const mc = src('./components/ModelCells.tsx');
  // safePatch answers false on a rejected patch (and passes a caller's own
  // false through) instead of swallowing the outcome as void.
  assert.match(mc, /\): Promise<boolean> \{\n  \/\/ Resolves false/);
  assert.match(mc, /\(ok\) => ok !== false/);
  // The select re-arms the stored value when onChange resolves false — the
  // revert cannot ride the prop because a failed PATCH often leaves the
  // prop unchanged (the reload returns the same old value).
  assert.match(mc, /if \(ok === false\) setPending\(valueRef\.current\)/);
  assert.match(mc, /const valueRef = useRef\(value\)/);
});

test('#140r the 72-byte password gate guards every writer, not just signup', () => {
  const users = src('./pages/Users.tsx');
  // create form: submit gate, button disabled, and the hint.
  assert.match(users, /passwordTooShort\(password\) \|\| passwordTooLong\(password\)\) return/);
  assert.match(users, /passwordTooShort\(password\) \|\| passwordTooLong\(password\)\}/);
  assert.match(users, /at most \{MAX_PASSWORD_BYTES\} bytes/);
  // create() gate + reset-modal submit gate: two submit gates total.
  assert.equal((users.match(/passwordTooLong\(password\)[^)@]*\) return/g) ?? []).length, 2);
  // Account change-password path.
  const am = src('./components/AccountModal.tsx');
  assert.match(am, /if \(passwordTooLong\(newPw\)\)/);
  // Exactly one upper-bound gate: the #141 merge left a dead utf8ByteLen
  // duplicate behind (review round 1) — a re-add is caught here.
  assert.doesNotMatch(am, /utf8ByteLen\(newPw\)/);
});

test('#140r the SSE buffer cap names its real unit and sits outside the doc', () => {
  const chat = src('./chat.ts');
  // Renamed: the bound measures buf.length (UTF-16 code units), not bytes.
  assert.match(chat, /export const MAX_LINE_CHARS = 1_048_576/);
  assert.doesNotMatch(chat, /MAX_LINE_BYTES/);
  // The constant sits BEFORE the parser's doc comment, so the doc still
  // documents the function it immediately precedes.
  const capAt = chat.indexOf('export const MAX_LINE_CHARS');
  const docAt = chat.indexOf('Incremental parser for the SSE stream');
  const fnAt = chat.indexOf('export function createChatStreamParser');
  assert.ok(capAt < docAt && docAt < fnAt, 'cap must precede the parser doc block');
});
