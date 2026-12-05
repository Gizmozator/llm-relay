// Source-level pins for the username rename UI (#134). There is no DOM
// harness here (node --test only, the Users.test.ts pattern), so these pins
// read the sources and fail the suite when an affordance silently
// disappears: the account modal must offer the self rename with the
// server's byte gate and refresh the session user on success (the header
// shows the new name without a re-login); the admin Users page must edit
// the username in the row and surface the original name — admin surface
// only — as "formerly known as".
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const modal = readFileSync(new URL('./components/AccountModal.tsx', import.meta.url), 'utf8');
const page = readFileSync(new URL('./pages/Users.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
const format = readFileSync(new URL('./format.ts', import.meta.url), 'utf8');

/** Slice the source between two literal markers (fails loudly if moved). */
function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
}

test('format.ts mirrors the server username cap (#83)', () => {
  assert.match(format, /export const USERNAME_MAX_BYTES = 64/,
    'the rename gate must come from one named constant, not a bare 64');
});

test('api.ts: patchMe takes a patch object with the optional username', () => {
  assert.match(api, /patchMe: \(patch: \{ display_name\?: string; username\?: string \}\)/,
    'PATCH /api/me must carry the #134 username field');
  const patchUser = between(api, 'patchUser: (', '// admin — invite codes');
  assert.match(patchUser, /username\?: string/, 'patchUser must accept username (admin rename)');
});

test('previous_username lives on AdminUser only — never on the self shape', () => {
  // User is the /api/me + login shape: the original name is an admin-only
  // fact (#134), so the type that models the self payload must not carry it.
  const user = between(api, 'export interface User {', '\n}');
  assert.doesNotMatch(user, /previous_username/,
    'the self payload shape must not advertise previous_username');
  const admin = between(api, 'export interface AdminUser {', '\n}');
  assert.match(admin, /previous_username\?: string/,
    'the admin row must carry the original name');
});

test('AccountModal renames through PATCH /api/me with the byte gate and refreshes the session', () => {
  const save = between(modal, 'const saveUsername =', '// --- display name ---');
  assert.match(save, /api\.patchMe\(\{ username: next \}\)/,
    'the rename must go through the shared PATCH /api/me call');
  assert.match(save, /utf8ByteLen\(next\) > USERNAME_MAX_BYTES/,
    'the rename must count UTF-8 bytes like the server, not characters');
  assert.match(save, /refreshUser\(updated\)/,
    'the session user must refresh so the header/nav show the new name');
  // The display-name save shares the patchMe object shape now (#134).
  assert.match(modal, /api\.patchMe\(\{ display_name: next \}\)/);
});

test('Users page edits the username in the row and shows the original name', () => {
  assert.match(page, /patch\(u\.id, \{ username: v \}\)/,
    'the username cell must PATCH the rename through the shared row patch');
  assert.match(page, /\{u\.previous_username && \(/,
    'the former-name hint renders only when a previous name exists');
  assert.match(page, /formerly known as \{u\.previous_username\}/,
    'the admin row must name the original username');
});
