// fmtHourMinuteUTC pins (see format.ts), ticket #41. The timezone is pinned
// to a fixed-offset zone so the expected local digits are deterministic
// regardless of the machine running the tests (node --test runs each file
// in its own process, so this cannot leak into the other suites).
process.env.TZ = 'Asia/Tokyo'; // UTC+9, no DST

import test from 'node:test';
import assert from 'node:assert/strict';
import { fmtHourMinuteUTC } from './format.ts';

test('empty input renders the em-dash placeholder', () => {
  assert.equal(fmtHourMinuteUTC(null), '—');
  assert.equal(fmtHourMinuteUTC(undefined), '—');
  assert.equal(fmtHourMinuteUTC(''), '—');
});

test('naive UTC minutes (the LiveBuckets wire format) render local', () => {
  // 10:30 UTC = 19:30 Tokyo.
  assert.equal(fmtHourMinuteUTC('2026-11-28T10:30'), '19:30');
  // Crossing UTC midnight rolls the local day, digits stay h23.
  assert.equal(fmtHourMinuteUTC('2026-11-28T15:45'), '00:45');
});

test('an explicit offset is honoured, not corrupted by the Z append', () => {
  // The old code appended "Z" unconditionally: "…T10:30+02:00Z" is invalid
  // and the fallback printed the raw "10:30" — offset-local digits on a
  // Tokyo clock. Offset-aware parsing converts properly instead:
  // 10:30+02:00 = 08:30 UTC = 17:30 Tokyo.
  assert.equal(fmtHourMinuteUTC('2026-11-28T10:30+02:00'), '17:30');
  // 10:30-05:00 = 15:30 UTC = 00:30 Tokyo (next day — hour digits only).
  assert.equal(fmtHourMinuteUTC('2026-11-28T10:30-05:00'), '00:30');
  // An explicit Z equals the naive-UTC reading.
  assert.equal(fmtHourMinuteUTC('2026-11-28T10:30Z'), fmtHourMinuteUTC('2026-11-28T10:30'));
  // Compact offset form too.
  assert.equal(fmtHourMinuteUTC('2026-11-28T10:30+0000'), '19:30');
});

test('unparseable input falls back to the raw HH:MM slice', () => {
  assert.equal(fmtHourMinuteUTC('not a timestamp'), 'tamp');
});
