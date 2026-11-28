// Node's built-in test runner over the pure stats-window model (see
// statswindow.ts for why it lives outside ui.tsx). Pins the ISO-week math
// against the Go side (store.ISOWeekStart / fedWindow), ticket #26.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { windowToQuery, isoWeekOf, weekOffset, windowLabel } from './statswindow.ts';

test('windowToQuery maps each kind to its API param (days XOR month XOR week XOR all)', () => {
  assert.deepEqual(windowToQuery({ kind: 'days', days: 30 }), { days: 30 });
  assert.deepEqual(windowToQuery({ kind: 'month', ym: '2026-11' }), { month: '2026-11' });
  assert.deepEqual(windowToQuery({ kind: 'week', yw: '2026-W48' }), { week: '2026-W48' });
  assert.deepEqual(windowToQuery({ kind: 'all' }), { all: 1 });
});

test('isoWeekOf follows ISO-8601, including the year-boundary weeks', () => {
  const d = (s: string) => new Date(s + 'T12:00:00Z');
  assert.equal(isoWeekOf(d('2026-11-26')), '2026-W48'); // plain Thursday
  assert.equal(isoWeekOf(d('2026-01-01')), '2026-W01'); // Thu: 2026 week 1 owns Jan 1
  assert.equal(isoWeekOf(d('2025-12-29')), '2026-W01'); // that week starts in 2025
  assert.equal(isoWeekOf(d('2026-12-28')), '2026-W53'); // 2026 has 53 ISO weeks
  assert.equal(isoWeekOf(d('2027-01-01')), '2026-W53'); // Friday still in that week
  assert.equal(isoWeekOf(d('2027-01-04')), '2027-W01'); // Monday opens 2027-W01
});

test('weekOffset walks whole weeks and re-labels through the ISO year', () => {
  const now = new Date('2026-01-01T09:00:00Z'); // inside 2026-W01
  assert.equal(weekOffset(now, -1), '2025-W52'); // the week before 2026-W01
  assert.equal(weekOffset(now, 0), '2026-W01');
  assert.equal(weekOffset(now, 1), '2026-W02');
});

test('windowLabel names every window kind honestly', () => {
  assert.equal(windowLabel({ kind: 'days', days: 7 }), 'last 7 days');
  assert.equal(windowLabel({ kind: 'month', ym: '2026-11' }), 'November 2026');
  assert.equal(windowLabel({ kind: 'week', yw: '2026-W48' }), 'ISO week 2026-W48');
  assert.equal(windowLabel({ kind: 'all' }), 'all time (retained ledger)');
});

test('both switches are exhaustive — no default swallowing a new kind (#50)', () => {
  // A `default:` would silently map a fifth StatsWindow kind to `all` (the
  // widest window). Without it, adding a kind is a compile error here.
  const src = readFileSync(new URL('./statswindow.ts', import.meta.url), 'utf8');
  assert.doesNotMatch(src, /default:/);
});
