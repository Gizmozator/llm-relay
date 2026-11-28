// dateRange pins (scan2 #50/#71 + ocr round): the shared rule both Usage
// and History gate every query on — inverted ranges and cleared bounds are
// problems, and the banner copy names each honestly.
import test from 'node:test';
import assert from 'node:assert/strict';
import { dateRangeBanner, dateRangeProblem } from './dateRange.ts';

test('valid range: no problem', () => {
  assert.equal(dateRangeProblem('2026-11-01', '2026-11-28'), null);
  assert.equal(dateRangeProblem('2026-11-01', '2026-11-01'), null);
});

test('inverted range is a problem (lexicographic ISO compare)', () => {
  assert.equal(dateRangeProblem('2026-11-28', '2026-11-01'), 'inverted');
});

test('a cleared bound is a problem — the hidden server default is the bug', () => {
  assert.equal(dateRangeProblem('', '2026-11-28'), 'missing');
  assert.equal(dateRangeProblem('2026-11-01', ''), 'missing');
  assert.equal(dateRangeProblem('', ''), 'missing');
});

test('banner copy names both problems and the no-query promise', () => {
  assert.match(dateRangeBanner('missing'), /Both From and To must be set/);
  assert.match(dateRangeBanner('missing'), /last-30-days/);
  assert.match(dateRangeBanner('missing'), /No query runs/);
  assert.match(dateRangeBanner('inverted'), /on or before/);
  assert.match(dateRangeBanner('inverted'), /no query runs/);
});
