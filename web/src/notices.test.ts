// Notice banner stack policy pins (see notices.ts), ticket #51.
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  addDismissed,
  capVisible,
  DISMISS_STORE_CAP,
  filterActive,
  filterDismissed,
  nextExpiryDelay,
  NOTICE_VISIBLE_CAP,
  parseDismissed,
  serializeDismissed,
  sortByNewest,
  visibleNotices,
} from './notices.ts';
import type { NoticeItem } from './notices.ts';

const NOW = Date.parse('2026-06-01T12:00:00Z');

const notice = (id: number, over: Partial<NoticeItem> = {}): NoticeItem => ({
  id,
  title: `n${id}`,
  body: '',
  severity: 'info',
  created_at: `2026-06-01T1${id % 10}:00:00Z`,
  expires_at: null,
  source: 'local',
  key: `local:${id}`,
  ...over,
});

test('sortByNewest orders created_at DESC with id DESC tiebreak', () => {
  const items = [
    notice(1, { created_at: '2026-06-01T10:00:00Z' }),
    notice(2, { created_at: '2026-06-01T11:00:00Z' }),
    notice(3, { created_at: '2026-06-01T10:00:00Z' }),
    notice(4, { created_at: '2026-06-01T11:00:00Z' }),
  ];
  assert.deepEqual(
    sortByNewest(items).map((n) => n.id),
    [4, 2, 3, 1],
  );
  // Input order is not mutated.
  assert.equal(items[0].id, 1);
});

test('filterActive drops expired, keeps null expiry and future expiry', () => {
  const items = [
    notice(1, { expires_at: null }),
    notice(2, { expires_at: '2026-06-01T11:59:59Z' }),
    notice(3, { expires_at: '2026-06-01T12:00:01Z' }),
  ];
  assert.deepEqual(
    filterActive(items, NOW).map((n) => n.id),
    [1, 3],
  );
});

test('filterDismissed removes by key, not by id', () => {
  const items = [notice(1), notice(2, { source: 'hub', key: 'hub:1:5' })];
  assert.deepEqual(
    filterDismissed(items, ['hub:1:5']).map((n) => n.id),
    [1],
  );
});

test('nextExpiryDelay points at the earliest FUTURE expiry', () => {
  const items = [
    notice(1, { expires_at: null }),
    notice(2, { expires_at: '2026-06-01T13:00:00Z' }),
    notice(3, { expires_at: '2026-06-01T12:30:00Z' }),
    notice(4, { expires_at: '2026-06-01T11:00:00Z' }), // already expired — ignored
  ];
  // NOW = 12:00 → the 12:30 row is the wake-up, 30 minutes out.
  assert.equal(nextExpiryDelay(items, NOW), 30 * 60 * 1000);
});

test('nextExpiryDelay is null when nothing has a future expiry', () => {
  assert.equal(nextExpiryDelay([], NOW), null);
  assert.equal(
    nextExpiryDelay([notice(1), notice(2, { expires_at: '2026-05-01T00:00:00Z' })], NOW),
    null,
  );
  // A malformed timestamp is ignored, never scheduled (and never NaN-fed
  // into a setTimeout).
  assert.equal(nextExpiryDelay([notice(1, { expires_at: 'not a date' })], NOW), null);
});

test('capVisible caps at 3 and names the hidden count', () => {
  const items = [notice(1), notice(2), notice(3), notice(4), notice(5)];
  const { shown, hiddenCount } = capVisible(items);
  assert.deepEqual(shown.map((n) => n.id), [1, 2, 3]);
  assert.equal(hiddenCount, 2);
  assert.equal(NOTICE_VISIBLE_CAP, 3);
});

test('capVisible under the cap hides nothing; zero cap hides all', () => {
  const items = [notice(1)];
  assert.equal(capVisible(items).hiddenCount, 0);
  const all = capVisible(items, 0);
  assert.equal(all.shown.length, 0);
  assert.equal(all.hiddenCount, 1);
});

test('visibleNotices runs the full pipeline in order', () => {
  const items = [
    notice(1, { created_at: '2026-06-01T09:00:00Z' }), // oldest, dismissed
    notice(2, { created_at: '2026-06-01T10:00:00Z', expires_at: '2026-05-01T00:00:00Z' }), // expired
    notice(3, { created_at: '2026-06-01T11:00:00Z' }),
    notice(4, { created_at: '2026-06-01T11:30:00Z' }),
    notice(5, { created_at: '2026-06-01T11:45:00Z' }),
    notice(6, { created_at: '2026-06-01T11:50:00Z' }),
  ];
  const { shown, hiddenCount } = visibleNotices(items, ['local:1'], NOW);
  // 4 active (1 dismissed, 2 expired) → newest first → cap 3.
  assert.deepEqual(shown.map((n) => n.id), [6, 5, 4]);
  assert.equal(hiddenCount, 1); // notice 3 waits behind "+N more"
});

test('dismissal store round-trips and survives garbage', () => {
  const keys = ['local:1', 'hub:1:5'];
  assert.deepEqual(parseDismissed(serializeDismissed(keys)), keys);
  for (const junk of [null, '', 'nope', '{}', '[1,2]', '{"a":1}', '[]']) {
    assert.deepEqual(parseDismissed(junk), [], `junk input ${junk}`);
  }
  // Mixed arrays keep only the strings.
  assert.deepEqual(parseDismissed('["a",1,"b"]'), ['a', 'b']);
});

test('addDismissed dedupes, appends and trims the oldest over the cap', () => {
  let keys: string[] = [];
  keys = addDismissed(keys, 'a');
  keys = addDismissed(keys, 'b');
  keys = addDismissed(keys, 'a');
  assert.deepEqual(keys, ['b', 'a'], 're-dismiss moves to the newest end, no duplicate');

  for (let i = 0; i < DISMISS_STORE_CAP + 5; i++) keys = addDismissed(keys, `k${i}`);
  assert.equal(keys.length, DISMISS_STORE_CAP);
  assert.equal(keys[keys.length - 1], `k${DISMISS_STORE_CAP + 4}`);
  assert.ok(!keys.includes('a'), 'the oldest entries fell off the store');
});
