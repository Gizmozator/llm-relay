// Node's built-in test runner over the My keys list policy (#148): revoked keys
// sink below the live ones, hidden-by-default never reads as lost, and the
// delete affordance follows the server's has_usage verdict. Pure logic first,
// then source-level pins on Keys.tsx (no DOM harness here — the same seam as
// MyServers.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { keyDeletable, keyListView } from './keyRows.ts';

const key = (id: number, over: { revoked_at?: string | null; has_usage?: boolean } = {}) => ({
  id,
  name: 'k' + id,
  prefix: 'sk-' + id,
  created_at: '2026-12-0' + id + 'T10:00:00Z',
  last_used_at: null,
  revoked_at: null,
  has_usage: false,
  ...over,
});

test('revoked keys sink below the live ones, creation order kept inside each half', () => {
  // Server order is already revoked-last; the helper must not reshuffle the
  // two halves (a revoked key created first still precedes a later revoked one).
  const keys = [
    key(1, { revoked_at: '2026-12-02T10:00:00Z' }),
    key(2),
    key(3, { revoked_at: '2026-12-04T10:00:00Z' }),
    key(4),
  ];
  assert.deepEqual(
    keyListView(keys, true).rows.map((k) => k.id),
    [2, 4, 1, 3],
  );
});

test('revoked keys are hidden by default and counted, not silently dropped', () => {
  const keys = [key(1), key(2, { revoked_at: '2026-12-02T10:00:00Z' })];
  const view = keyListView(keys, false);
  assert.deepEqual(view.rows.map((k) => k.id), [1]);
  assert.equal(view.revoked, 1);
  assert.equal(view.allHidden, false);
});

test('showing revoked reveals them, still below the live ones', () => {
  const keys = [key(2, { revoked_at: '2026-12-02T10:00:00Z' }), key(1)];
  const view = keyListView(keys, true);
  assert.deepEqual(view.rows.map((k) => k.id), [1, 2]);
  assert.equal(view.revoked, 1);
});

test('an all-revoked account is "all hidden", not an empty list', () => {
  const keys = [key(1, { revoked_at: '2026-12-02T10:00:00Z' })];
  const hidden = keyListView(keys, false);
  assert.equal(hidden.rows.length, 0);
  assert.equal(hidden.revoked, 1);
  assert.equal(hidden.allHidden, true, 'the page must say what is folded away');
  assert.equal(keyListView(keys, true).allHidden, false);
});

test('no keys at all is a real empty list', () => {
  const view = keyListView([], false);
  assert.deepEqual(view.rows, []);
  assert.equal(view.revoked, 0);
  assert.equal(view.allHidden, false);
});

test('the input array is not reordered in place', () => {
  const keys = [key(1, { revoked_at: '2026-12-02T10:00:00Z' }), key(2)];
  keyListView(keys, false);
  assert.deepEqual(keys.map((k) => k.id), [1, 2]);
});

test('only a revoked key with no usage may be deleted', () => {
  assert.equal(keyDeletable(key(1, { revoked_at: '2026-12-02T10:00:00Z' })), true);
  assert.equal(
    keyDeletable(key(1, { revoked_at: '2026-12-02T10:00:00Z', has_usage: true })),
    false,
    'usage rows still name this key — the purge would 409',
  );
  assert.equal(keyDeletable(key(1)), false, 'a live key is revoked first, on the page');
});

// --- source pins on the page itself -----------------------------------------

const page = readFileSync(new URL('./Keys.tsx', import.meta.url), 'utf8');

test('the client calls are named after what they do (#148)', () => {
  assert.match(page, /api\.revokeKey\(id\)/, 'revoke is called revoke');
  assert.match(page, /api\.purgeKey\(id\)/, 'the hard delete is its own call');
  assert.doesNotMatch(page, /api\.deleteKey/, 'the old name promised a removal it never did');
});

test('Delete is offered only on a deletable revoked row, behind the confirm', () => {
  assert.match(page, /\{keyDeletable\(k\) && \(/, 'the button follows the server verdict');
  assert.match(page, /label="Delete"[\s\S]{0,400}onConfirm=\{\(\) => purgeKey\(k\.id\)\}/);
  assert.doesNotMatch(page, /label="Delete"[^>]*onConfirm=\{\(\) => revoke\(/);
});

test('the delete row guard is the same tag revoke holds, and it is released', () => {
  // One action per row at a time (#55): a delete must not be able to interleave
  // with a revoke on the same key, and the guard must clear in a finally.
  assert.match(page, /if \(!begin\(`key-\$\{id\}`, 'delete'\)\) return;/);
  assert.match(page, /finally \{\s*\n\s*end\(`key-\$\{id\}`\);\s*\n\s*\}/);
});

test('a revoked key that served says why it stays', () => {
  assert.match(page, /k\.revoked_at && k\.has_usage &&/);
  assert.match(page, /kept for usage history/);
  assert.match(page, /keep the name in that history/, 'the explanation gives the real reason');
});

test('the revoked toggle carries the count and survives an empty table', () => {
  assert.match(page, /Show revoked \(\$\{view\.revoked\}\)/);
  assert.match(page, /Hide revoked \(\$\{view\.revoked\}\)/);
  assert.match(page, /\{view\.revoked > 0 && \(/, 'visible even when every row is hidden');
  assert.match(page, /\) : view\.allHidden \? \(/, 'the empty branch knows it is a hidden state');
  assert.match(page, /No active keys — all \$\{view\.revoked\}/, 'the empty table tells the truth');
});

test('the delete refresh is awaited before the success toast (#141)', () => {
  const purge = page.slice(page.indexOf('const purgeKey = async'));
  assert.match(purge, /await keys\.reloadAsync\(\);\s*\n\s*toast\.push\('success'/);
});
