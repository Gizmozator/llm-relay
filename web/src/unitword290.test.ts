// Source-level pins for #290 (unit-word honesty): the signup page states the
// minimum password limit twice — the live hint under the field and the submit
// error — and both must name the unit the doors actually COUNT: UTF-8 bytes.
// The client counter encodes with TextEncoder (#140), the server's
// errPasswordTooShort says "bytes" (#255), and Users.tsx / AccountModal.tsx
// already read "bytes"; only this hint said "characters" — two units for one
// limit on one page. JSX the node test runner cannot execute, so the copy is
// pinned in source (same pattern as login57.test.ts / hardening.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#290 Login signup hint states the counted unit (bytes), like every sibling surface', () => {
  const login = src('./pages/Login.tsx');
  // The live minimum hint reads in bytes …
  assert.match(login, /at least \{MIN_PASSWORD_LEN\} bytes/);
  // … and never "characters" for the same limit (the contradiction class).
  assert.doesNotMatch(login, /at least \{MIN_PASSWORD_LEN\} characters/);
  // The submit error on the same page agrees — the pair the ticket anchors.
  assert.match(login, /password must be \$\{MIN_PASSWORD_LEN\}–\$\{MAX_PASSWORD_BYTES\} bytes/);
});
