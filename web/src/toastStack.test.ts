// Toast stack policy pins (see toastStack.ts), ticket #41.
import test from 'node:test';
import assert from 'node:assert/strict';
import { dropItem, pushCapped, TOAST_CAP } from './toastStack.ts';
import type { ToastItem } from './toastStack.ts';

const item = (id: number): ToastItem => ({ id, kind: 'success', text: `t${id}` });

test('pushCapped keeps the stack under the cap, evicting the oldest', () => {
  let items: ToastItem[] = [];
  const evictedAll: ToastItem[] = [];
  for (let id = 1; id <= TOAST_CAP + 2; id++) {
    const r = pushCapped(items, item(id));
    items = r.items;
    evictedAll.push(...r.evicted);
  }
  assert.deepEqual(
    items.map((t) => t.id),
    [3, 4, 5, 6, 7],
    'the five newest survive, in order',
  );
  assert.deepEqual(
    evictedAll.map((t) => t.id),
    [1, 2],
    'the overflow names exactly the evicted items (their timers get cleared)',
  );
});

test('pushCapped under the cap evicts nothing', () => {
  const r = pushCapped([item(1), item(2)], item(3), 5);
  assert.deepEqual(r.evicted, []);
  assert.deepEqual(r.items.map((t) => t.id), [1, 2, 3]);
});

test('a non-positive cap still keeps the newest toast (#41 ocr round)', () => {
  // The policy is total: cap 0 must not evict the item it was just asked
  // to add (that toast's timer would be cleared before it was even set).
  const r = pushCapped([item(1)], item(2), 0);
  assert.deepEqual(r.items.map((t) => t.id), [2]);
  assert.deepEqual(r.evicted.map((t) => t.id), [1]);
  const r2 = pushCapped([], item(3), -4);
  assert.deepEqual(r2.items.map((t) => t.id), [3]);
});

test('dropItem removes by id and leaves the rest in order', () => {
  const items = [item(1), item(2), item(3)];
  assert.deepEqual(dropItem(items, 2).map((t) => t.id), [1, 3]);
  assert.deepEqual(dropItem(items, 99).map((t) => t.id), [1, 2, 3]);
});
