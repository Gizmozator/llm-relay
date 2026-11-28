// Paging math pins (see pagination.ts), ticket #41.
import test from 'node:test';
import assert from 'node:assert/strict';
import { clampPage, pageCount } from './pagination.ts';

test('pageCount: empty result still has one page, partial pages round up', () => {
  assert.equal(pageCount(0, 50), 1);
  assert.equal(pageCount(1, 50), 1);
  assert.equal(pageCount(50, 50), 1);
  assert.equal(pageCount(51, 50), 2);
  assert.equal(pageCount(120, 50), 3);
});

test('clampPage keeps a page inside [1, pageCount]', () => {
  assert.equal(clampPage(3, 120, 50), 3); // in range: untouched
  assert.equal(clampPage(4, 120, 50), 3); // beyond the last page: snapped back
  assert.equal(clampPage(0, 120, 50), 1); // below the first page: snapped up
  assert.equal(clampPage(-5, 120, 50), 1);
  assert.equal(clampPage(7, 0, 50), 1); // empty result: page 1
  assert.equal(clampPage(1, 0, 50), 1);
});

test('non-positive page size cannot disable the clamp (#41 ocr round)', () => {
  // A user/URL-derived page size must not turn the math into Infinity/NaN
  // and silently pass every page through.
  assert.equal(pageCount(120, 0), 1);
  assert.equal(pageCount(0, 0), 1);
  assert.equal(pageCount(120, -50), 1);
  assert.equal(clampPage(9, 120, 0), 1);
  assert.equal(clampPage(9, 120, -1), 1);
  assert.equal(clampPage(Number.NaN, 120, 50), 1);
});

test('a non-finite total cannot NaN the pager (#50)', () => {
  // Every caller's total is a Go int today; a field that went optional must
  // not turn the clamp into a no-op or the pager into "1 / NaN".
  assert.equal(pageCount(Number.NaN, 50), 1);
  assert.equal(pageCount(Number.POSITIVE_INFINITY, 50), 1);
  assert.equal(clampPage(9, Number.NaN, 50), 1);
});
