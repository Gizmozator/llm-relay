// Node's built-in test runner over the pure Key-cell decision (Node ≥ 23.6
// strips the types natively): run with `node --test "web/src/**/*.test.ts"`.
// Kept out of the vite bundle and the tsc pass (no @types/node here); the
// logic it pins is exactly what Usage.tsx renders.
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  keyAfterUserChange,
  keyDropdownDisabled,
  keyFilterAfterOptions,
  keyFilterValue,
  keyOrigin,
  userOrigin,
} from './usageKey.ts';

const row = (over: { key_name?: string; key_local?: boolean; username?: string }) => ({
  key_name: '',
  key_local: false,
  ...over,
});

test('real key shows its own name', () => {
  assert.equal(keyOrigin(row({ key_name: 'laptop', key_local: true, username: 'alice' })), 'name');
});

test('deleted key: local key id, key row gone', () => {
  assert.equal(keyOrigin(row({ key_name: '', key_local: true, username: 'alice' })), 'deleted');
});

test('spoke-origin row: stamped hub-side username, synthetic federation key', () => {
  // The ticket #15 case: a real username but no local key — must NOT read
  // as "deleted key" just because a username is present.
  assert.equal(keyOrigin(row({ key_name: '', key_local: false, username: 'alice' })), 'federation');
});

test('spoke-side row: no user, no key — still federation', () => {
  assert.equal(keyOrigin(row({ key_name: '', key_local: false })), 'federation');
});

// --- cascading Key dropdown (admin All usage / All history, #44) ---

test('admin Key dropdown is disabled until a user is picked', () => {
  assert.equal(keyDropdownDisabled(true, '', false), true);
  assert.equal(keyDropdownDisabled(true, 7, false), false);
});

test('personal Key dropdown is never disabled by scope', () => {
  assert.equal(keyDropdownDisabled(false, '', false), false);
});

test('admin Key dropdown stays inert while its list is stale', () => {
  // #41's stale flag: a refetch is in flight (or failed) so `data` may still
  // be the previous user's rows — acting on them would filter by a key the
  // new user does not own (ocr #44).
  assert.equal(keyDropdownDisabled(true, 7, true), true);
  assert.equal(keyDropdownDisabled(true, '', true), true);
});

test('key_id is only sent with the user it belongs to', () => {
  // Admin scope without a picked user must never leak key_id to the wire,
  // whatever the state says (ocr #44: the invariant lives at the query
  // boundary, not in each caller).
  assert.equal(keyFilterValue(true, '', '42'), undefined);
  assert.equal(keyFilterValue(true, 7, '42'), 42);
  // Personal scope: the caller is the user, the key always rides.
  assert.equal(keyFilterValue(false, '', '42'), 42);
  assert.equal(keyFilterValue(false, '', ''), undefined);
  assert.equal(keyFilterValue(true, 7, ''), undefined);
});

test('a key the fresh options no longer contain resets to all-keys', () => {
  const keys = [{ id: 42 }, { id: 43 }];
  assert.equal(keyFilterAfterOptions('42', keys), '42');
  assert.equal(keyFilterAfterOptions('99', keys), '');
  assert.equal(keyFilterAfterOptions('', keys), '');
  // Nothing loaded yet: nothing contradicts the selection, keep it.
  assert.equal(keyFilterAfterOptions('42', null), '42');
});

test('picking a user keeps the key pick (same user = no reset)', () => {
  assert.equal(keyAfterUserChange(7, 7, '42'), '42');
});

test('changing the user resets the key pick to all-keys', () => {
  // A key belongs to exactly one user, so a key chosen under the old user
  // can never be valid for the newly selected one.
  assert.equal(keyAfterUserChange(8, 7, '42'), '');
});

test('clearing the user resets the key pick even from no prior user', () => {
  assert.equal(keyAfterUserChange('', '', '42'), '');
  assert.equal(keyAfterUserChange('', 7, '42'), '');
});

test('empty key stays empty across user changes', () => {
  assert.equal(keyAfterUserChange(8, 7, ''), '');
});

// --- User cell origin (#150): local account vs non-user ledger identity ---

test('a local account id is plain text, live or deleted', () => {
  assert.equal(userOrigin({ user_id: 7 }), 'local');
  assert.equal(userOrigin({ user_id: 1 }), 'local');
});

test('the spoke federation identity and every negative band are identities', () => {
  // 0 = this box serving the federation; -1 the plain Federation account;
  // -2 and below one federation per hub connection; -1e9 and below a peering
  // partner. None of them was ever a local account, so none may read as one.
  assert.equal(userOrigin({ user_id: 0 }), 'identity');
  assert.equal(userOrigin({ user_id: -1 }), 'identity');
  assert.equal(userOrigin({ user_id: -2 }), 'identity');
  assert.equal(userOrigin({ user_id: -1_000_000_001 }), 'identity');
});
