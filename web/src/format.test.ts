// fmtHourMinuteLocal pins (see format.ts), ticket #41. The timezone is pinned
// to a fixed-offset zone so the expected local digits are deterministic
// regardless of the machine running the tests (node --test runs each file
// in its own process, so this cannot leak into the other suites).
process.env.TZ = 'Asia/Tokyo'; // UTC+9, no DST

import test from 'node:test';
import assert from 'node:assert/strict';
import { fmtBytes, fmtDateTime, fmtDurationSec, fmtHourMinuteLocal, fmtInt, fmtLatencyMs, fmtMoney, utf8ByteLen } from './format.ts';

test('utf8ByteLen counts UTF-8 bytes, not UTF-16 units (scan2 #9)', () => {
  assert.equal(utf8ByteLen(''), 0);
  assert.equal(utf8ByteLen('ascii name'), 10);
  assert.equal(utf8ByteLen('你好世界'), 12); // CJK: 3 bytes per char
  assert.equal(utf8ByteLen('😀'), 4); // astral emoji: 4 bytes, 2 UTF-16 units
  // The exact finding case: a 22-char CJK name is 66 bytes — legal by
  // .length ≤ 64, rejected by the server's byte cap.
  const cjk = '语'.repeat(22);
  assert.equal(cjk.length, 22);
  assert.equal(utf8ByteLen(cjk), 66);
});

test('empty input renders the em-dash placeholder', () => {
  assert.equal(fmtHourMinuteLocal(null), '—');
  assert.equal(fmtHourMinuteLocal(undefined), '—');
  assert.equal(fmtHourMinuteLocal(''), '—');
});

test('naive UTC minutes (the LiveBuckets wire format) render local', () => {
  // 10:30 UTC = 19:30 Tokyo.
  assert.equal(fmtHourMinuteLocal('2026-11-28T10:30'), '19:30');
  // Crossing UTC midnight rolls the local day, digits stay h23.
  assert.equal(fmtHourMinuteLocal('2026-11-28T15:45'), '00:45');
});

test('an explicit offset is honoured, not corrupted by the Z append', () => {
  // The old code appended "Z" unconditionally: "…T10:30+02:00Z" is invalid
  // and the fallback printed the raw "10:30" — offset-local digits on a
  // Tokyo clock. Offset-aware parsing converts properly instead:
  // 10:30+02:00 = 08:30 UTC = 17:30 Tokyo.
  assert.equal(fmtHourMinuteLocal('2026-11-28T10:30+02:00'), '17:30');
  // 10:30-05:00 = 15:30 UTC = 00:30 Tokyo (next day — hour digits only).
  assert.equal(fmtHourMinuteLocal('2026-11-28T10:30-05:00'), '00:30');
  // An explicit Z equals the naive-UTC reading.
  assert.equal(fmtHourMinuteLocal('2026-11-28T10:30Z'), fmtHourMinuteLocal('2026-11-28T10:30'));
  // Compact offset form too.
  assert.equal(fmtHourMinuteLocal('2026-11-28T10:30+0000'), '19:30');
});

test('unparseable input falls back to the raw HH:MM slice', () => {
  assert.equal(fmtHourMinuteLocal('not a timestamp'), 'tamp');
});

test('fmtInt: thousands separators, and a non-number renders the em-dash (#50)', () => {
  assert.equal(fmtInt(0), '0');
  assert.equal(fmtInt(1234567), '1,234,567');
  // A nullable counter reaching a table cell must not throw and blank the
  // page — the guard turns contract drift into a visible dash.
  assert.equal(fmtInt(Number.NaN), '—');
  assert.equal(fmtInt(null as unknown as number), '—');
  assert.equal(fmtInt(Number.POSITIVE_INFINITY), '—');
});

test('fmtDateTime: midnight prints 00:00, never 24:00 (#50)', () => {
  // Under the file's fixed TZ (Tokyo, UTC+9) this instant is local midnight:
  // the hour12:false form could print "24:00" on some engines; h23 pins it.
  assert.equal(fmtDateTime('2026-11-28T15:00:00Z'), '29/11/2026 00:00:00');
  assert.equal(fmtDateTime('2026-11-28T15:59:00Z'), '29/11/2026 00:59:00');
  assert.equal(fmtDateTime(null), '—');
});

test('fmtBytes: 1024 steps, plain B below the first step', () => {
  assert.equal(fmtBytes(0), '0 B');
  assert.equal(fmtBytes(533), '533 B');
  assert.equal(fmtBytes(1024), '1.0 kB');
  assert.equal(fmtBytes(1536), '1.5 kB');
  assert.equal(fmtBytes(5 * 1024 * 1024), '5.0 MB');
  assert.equal(fmtBytes(NaN), '—');
  assert.equal(fmtBytes(-5), '—');
});

test('fmtLatencyMs: ms, then s, then the shared fmtDurationSec ladder (ocr #45)', () => {
  assert.equal(fmtLatencyMs(0), '0 ms');
  assert.equal(fmtLatencyMs(999), '999 ms');
  assert.equal(fmtLatencyMs(1000), '1.0 s');
  assert.equal(fmtLatencyMs(45_500), '45.5 s');
  // Minute and beyond delegate to fmtDurationSec — long streamed requests
  // must never print "1800 min 0 s".
  assert.equal(fmtLatencyMs(60_000), fmtDurationSec(60)); // "1m 00s"
  assert.equal(fmtLatencyMs(125_000), fmtDurationSec(125)); // "2m 05s"
  assert.equal(fmtLatencyMs(7_200_000), fmtDurationSec(7200)); // "2h 00m"
  assert.equal(fmtLatencyMs(108_000_000), fmtDurationSec(108000)); // "1d 6h"
  assert.equal(fmtLatencyMs(NaN), '—');
  assert.equal(fmtLatencyMs(-1), '—');
});

test('fmtMoney degrades to the em-dash like every other formatter (#50 ocr)', () => {
  assert.equal(fmtMoney(NaN, 'EUR'), '—');
  assert.equal(fmtMoney(Infinity, 'EUR'), '—');
  assert.equal(fmtMoney(0, 'EUR'), '0.0000 EUR');
});
