// Notice banner stack policy pins (see notices.ts), ticket #51.
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  addDismissed,
  capVisible,
  DISMISS_STORE_CAP,
  expirySubmitValue,
  expiryUnreadable,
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

// --- #51 attack scan: one parse rule, bounded delays, honest caps ---

test('filterActive and nextExpiryDelay share ONE parse rule for malformed stamps', () => {
  // "soon" sorts lexicographically ABOVE any ISO string — the old string
  // compare rendered such a row active forever while the timer scheduler
  // (Date.parse) never armed for it: no reload, no removal. The unified
  // rule agrees on the shape: malformed = never-expiring (visible, no
  // timer) — exactly what a legitimate null expiry looks like.
  const items = [notice(1, { expires_at: 'soon' })];
  assert.deepEqual(filterActive(items, NOW).map((n) => n.id), [1]);
  assert.equal(nextExpiryDelay(items, NOW), null);
});

test('filterActive parses offsets numerically, not lexicographically', () => {
  // 01:00+05:00 is 2026-05-31T20:00Z — already past NOW (12:00Z), though
  // the raw string compares "above" the UTC form.
  const past = notice(1, { expires_at: '2026-06-01T01:00:00+05:00' });
  assert.deepEqual(filterActive([past], NOW), []);
  // 17:00:01+05:00 is 12:00:01Z — one second ahead of NOW, still active.
  const future = notice(2, { expires_at: '2026-06-01T17:00:01+05:00' });
  assert.deepEqual(filterActive([future], NOW).map((n) => n.id), [2]);
});

test('filterActive drops at the exact expiry instant (no sub-second grace)', () => {
  // The old ISO-string compare kept a row for up to ~1s past its expiry
  // ('Z' (0x5A) > '.' (0x2E) against the injected now's toISOString).
  // Numeric compare: t === nowMs is expired.
  const exact = notice(1, { expires_at: '2026-06-01T12:00:00Z' }); // === NOW
  assert.deepEqual(filterActive([exact], NOW), []);
});

test('nextExpiryDelay clamps to the setTimeout ceiling', () => {
  // A far expiry (a year out) exceeds setTimeout's 32-bit ceiling; an
  // unclamped delay wraps negative and fires immediately — a render spin
  // at the caller. The function owns the math, so it clamps for everyone.
  const far = notice(1, { expires_at: '2027-06-01T12:00:00Z' });
  assert.equal(nextExpiryDelay([far], NOW), 2 ** 31 - 1);
  // Under the ceiling: untouched (the 30-minute case above still holds).
  assert.equal(nextExpiryDelay([notice(2, { expires_at: '2026-06-01T12:30:00Z' })], NOW), 30 * 60 * 1000);
});

test('addDismissed keeps the new key even at a non-positive cap', () => {
  // cap<=0 used to drop the fresh dismissal along with everything else:
  // the caller believed the dismissal was recorded, the banner resurrected
  // on the next reload.
  assert.deepEqual(addDismissed(['a', 'b'], 'c', 0), ['c']);
  assert.deepEqual(addDismissed(['a'], 'b', -5), ['b']);
});

test('expiryUnreadable flags only a stored-but-unparseable stamp', () => {
  assert.equal(expiryUnreadable(null), false); // unset is not unreadable
  assert.equal(expiryUnreadable(''), false); // '' is "unset", not unreadable
  assert.equal(expiryUnreadable('2026-06-01T12:00:00Z'), false);
  assert.equal(expiryUnreadable('soon'), true);
});

test('expirySubmitValue: only a real change or an explicit remove ships', () => {
  // Title-only edit: the field still holds the ORIGINAL pre-fill, so the
  // PATCH must omit expires_at — re-sending the pre-fill would silently
  // truncate the stored stamp to the minute (toLocalInput drops seconds:
  // a ≤59 s shift earlier, and a <60 s-from-expiry stamp truncates into
  // the past → server 400). changed=false pins that.
  assert.equal(expirySubmitValue('2026-07-01T10:00:00.000Z', false, false), undefined);
  // The unreadable-stored deadlock case: no date picked, no remove →
  // undefined → the PATCH omits expires_at and the save goes through.
  assert.equal(expirySubmitValue(undefined, false, false), undefined);
  // A genuinely picked date (field differs from the pre-fill) ships.
  assert.equal(expirySubmitValue('2026-07-01T10:00:00.000Z', true, false), '2026-07-01T10:00:00.000Z');
  // Pick-then-clear: field differs from the pre-fill but holds no value —
  // emptiness never clears, so omit (the stored expiry survives).
  assert.equal(expirySubmitValue(undefined, true, false), undefined);
  // Explicit remove → null (clears) — and it BEATS a pre-filled/picked
  // value: the readable-stored remove case must ship null, not the date
  // the field still shows.
  assert.equal(expirySubmitValue('2026-07-01T10:00:00.000Z', true, true), null);
  assert.equal(expirySubmitValue(undefined, false, true), null);
});
