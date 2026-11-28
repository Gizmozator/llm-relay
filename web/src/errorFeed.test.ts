// The mute rule itself (#50 ocr): which load errors get through, and which
// are suppressed. Reverting the set-sync back to "prune only when everything
// is healthy" must fail the recurrence case below.
import test from 'node:test';
import assert from 'node:assert/strict';
import { collectErrors, diffErrorFeed } from './errorFeed.ts';

test('a new error toasts once and is then suppressed while it persists', () => {
  let seen = new Set<string>();
  let r = diffErrorFeed(seen, ['boom']);
  assert.deepEqual(r.fresh, ['boom']);
  seen = r.seen;
  r = diffErrorFeed(seen, ['boom']);
  assert.deepEqual(r.fresh, []);
});

test('every concurrent failure is reported, not just the first', () => {
  const r = diffErrorFeed(new Set(), ['summary down', 'keys down']);
  assert.deepEqual(r.fresh, ['summary down', 'keys down']);
});

test('a secondary error that recovers and returns is NOT muted by an unrelated persistent failure', () => {
  // Day summary down for the whole session; key options flaps once.
  let seen = new Set<string>();
  seen = diffErrorFeed(seen, ['summary down', 'keys down']).seen;
  // keys recovers while summary stays down …
  seen = diffErrorFeed(seen, ['summary down']).seen;
  // … and fails again with the same message. The old clear-only-on-healthy
  // gate kept 'keys down' in the set forever and swallowed this toast.
  const r = diffErrorFeed(seen, ['summary down', 'keys down']);
  assert.deepEqual(r.fresh, ['keys down']);
});

test('an all-healthy feed forgets everything, so any later failure toasts', () => {
  const r = diffErrorFeed(new Set(['old', 'older']), []);
  assert.deepEqual(r.fresh, []);
  assert.equal(r.seen.size, 0);
});

test('collectErrors dedupes and drops the healthy loads', () => {
  assert.deepEqual(collectErrors('down', null, undefined, 'down', ''), ['down']);
  assert.deepEqual(collectErrors(null, undefined, ''), []);
});
