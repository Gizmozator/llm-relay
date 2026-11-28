// The staleness rule behind useLoad's `stale` flag (see stale.ts),
// ticket #41. The hook itself needs a DOM; the rule is pure and pinned here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { isStale } from './stale.ts';

const s = (data: string | null, loading: boolean, error: string | null) =>
  isStale({ data, loading, error });

test('fresh data: present, no load in flight, no error', () => {
  assert.equal(s('rows', false, null), false);
});

test('first load in flight: nothing to be stale yet', () => {
  assert.equal(s(null, true, null), false);
});

test('first load failed: no data, so not stale — just an error', () => {
  assert.equal(s(null, false, 'boom'), false);
});

test('refetch in flight over retained data: stale', () => {
  assert.equal(s('rows', true, null), true);
});

test('failed reload keeps data: stale (the Fairness-page case)', () => {
  assert.equal(s('rows', false, 'boom'), true);
});

test('failed reload while a newer attempt runs: still stale', () => {
  assert.equal(s('rows', true, 'boom'), true);
});

test('undefined payload is not data (#50)', () => {
  // An endpoint that stopped sending the field resolves undefined; marking
  // "the figures below are from the last successful load" over an empty
  // screen would be a lie, so undefined counts as no data.
  assert.equal(isStale({ data: undefined as unknown as string | null, loading: true, error: null }), false);
});

test('an empty error string is no error (#50)', () => {
  assert.equal(isStale({ data: 'rows', loading: false, error: '' }), false);
});

test('an undefined error field is no error (#50 ocr)', () => {
  assert.equal(isStale({ data: 'rows', loading: false, error: undefined }), false);
});
