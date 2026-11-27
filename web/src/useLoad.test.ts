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
