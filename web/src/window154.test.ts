// #154 — the Federation and Usage pages both said "last 30 days" and bounded
// different instants: the fairness ledger is a rolling UTC window, the Usage
// page N local calendar days on the viewer's clock. The decision taken is to
// make that VISIBLE, not to unify the windows, so these pins hold three things:
//
//  1. The interval a panel prints is the one the SERVER resolved (the payload's
//     since/until), formatted by these pure helpers — never a window the browser
//     rebuilds from its own `days=` param (the duplicated-predicate drift
//     #95/#106 already ban).
//  2. Each page names its own anchor out loud, and the two wordings differ.
//  3. The one-sentence "why they differ" note is shared, so it cannot drift.
//
// The helpers are pure (no DOM harness in this repo — `node --test` only), and
// the page wiring is pinned at source level, the way fairness146.test.ts does.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  ALL_TIME_SINCE,
  ANCHOR_NOTE,
  dayRange,
  fmtUtcDay,
  fmtUtcMinute,
  localDayWindowLabel,
  tzOffsetLabel,
  utcWindowLabel,
} from './windowlabel.ts';

const panel = readFileSync(new URL('./components/FairnessPanel.tsx', import.meta.url), 'utf8');
const personal = readFileSync(new URL('./pages/Fairness.tsx', import.meta.url), 'utf8');
const admin = readFileSync(new URL('./pages/AdminFederation.tsx', import.meta.url), 'utf8');
const usage = readFileSync(new URL('./pages/Usage.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

// ---------------------------------------------------------------- formatting

test('a UTC instant prints with its day and clock, in UTC (not the browser’s)', () => {
  assert.equal(fmtUtcDay('2026-11-06T14:23:00Z'), '6 Nov 2026');
  assert.equal(fmtUtcMinute('2026-11-06T14:23:00Z'), '6 Nov 2026, 14:23');
  // h23: midnight is 00:00, never "24:00" (the format.ts trap, same reason).
  assert.equal(fmtUtcMinute('2026-11-06T00:00:00Z'), '6 Nov 2026, 00:00');
  // An unparseable stamp is echoed, not turned into "Invalid Date".
  assert.equal(fmtUtcDay('not-a-date'), 'not-a-date');
});

test('the offset label says what the window was anchored on', () => {
  assert.equal(tzOffsetLabel(0), 'UTC');
  assert.equal(tzOffsetLabel(120), 'UTC+2');
  assert.equal(tzOffsetLabel(-60), 'UTC-1');
  assert.equal(tzOffsetLabel(330), 'UTC+5:30');
  assert.equal(tzOffsetLabel(-330), 'UTC-5:30');
  assert.equal(tzOffsetLabel(NaN), 'UTC');
});

test('the day range is compact and never repeats what it just said', () => {
  assert.equal(dayRange('2026-11-06', '2026-11-06'), '6 Nov 2026');
  assert.equal(dayRange('2026-11-01', '2026-11-30'), '1–30 Nov 2026');
  assert.equal(dayRange('2026-11-07', '2026-12-06'), '7 Nov – 6 Dec 2026');
  assert.equal(dayRange('2025-11-30', '2026-01-06'), '30 Nov 2025 – 6 Jan 2026');
});

// ------------------------------------------------- the fed (UTC) side labels

test('a rolling fed window says so, in UTC, with the instant it starts at', () => {
  // fedWindow's default: since = now−30d, until = "" (open upper bound).
  assert.equal(utcWindowLabel({ since: '2026-11-06T14:23:05Z', until: '' }), '6 Nov 2026, 14:23 → now (UTC)');
  assert.equal(utcWindowLabel({ since: '2026-11-29T09:00:00Z', until: '' }), '29 Nov 2026, 09:00 → now (UTC)');
});

test('a calendar preset prints the days it INCLUDES, not the exclusive bound', () => {
  // month=2026-11 → [1 Nov 00:00Z, 1 Dec 00:00): the reader must not think
  // 1 December is in the window.
  assert.equal(utcWindowLabel({ since: '2026-11-01T00:00:00Z', until: '2026-12-01T00:00:00Z' }), '1–30 Nov 2026 (UTC)');
  // week=2026-W49 → Mon 30 Nov .. Sun 6 Dec.
  assert.equal(utcWindowLabel({ since: '2026-11-30T00:00:00Z', until: '2026-12-07T00:00:00Z' }), '30 Nov – 6 Dec 2026 (UTC)');
  // A single UTC day.
  assert.equal(utcWindowLabel({ since: '2026-11-06T00:00:00Z', until: '2026-11-07T00:00:00Z' }), '6 Nov 2026 (UTC)');
});

test('all-time is named, not printed as year 0', () => {
  assert.equal(utcWindowLabel({ since: ALL_TIME_SINCE, until: '' }), 'all retained history (UTC)');
  assert.equal(utcWindowLabel({ since: '', until: '' }), 'all retained history (UTC)');
});

test('a non-calendar closed bound keeps its clock time', () => {
  assert.equal(
    utcWindowLabel({ since: '2026-11-06T14:23:05Z', until: '2026-12-06T08:00:00Z' }),
    '6 Nov 2026, 14:23 → 6 Dec 2026, 08:00 (UTC)',
  );
});

// ------------------------------------------------ the Usage (local) side labels

test('the Usage window names the local days and the offset it was read at', () => {
  assert.equal(localDayWindowLabel('2026-11-07', '2026-12-06', 120), '7 Nov – 6 Dec 2026 · your local days (UTC+2)');
  assert.equal(localDayWindowLabel('2026-11-07', '2026-12-06', 0), '7 Nov – 6 Dec 2026 · your local days (UTC)');
  assert.equal(localDayWindowLabel('2026-12-01', '2026-12-01', -330), '1 Dec 2026 · your local days (UTC-5:30)');
});

test('the same nominal 30 days reads DIFFERENTLY on the two pages (#154)', () => {
  // The whole point of the ticket: one label, two intervals. If someone ever
  // unifies the windows and reuses one label, this dies — which is the point.
  const fed = utcWindowLabel({ since: '2026-11-06T14:23:05Z', until: '' });
  const local = localDayWindowLabel('2026-11-07', '2026-12-06', 780);
  assert.notEqual(fed, local);
  assert.match(fed, /\(UTC\)$/, 'the ledger label ends in its UTC anchor');
  assert.match(local, /your local days/, 'the Usage label names the local-day anchor');
});

test('the why-they-differ note is one sentence and names both anchors', () => {
  assert.match(ANCHOR_NOTE, /fairness ledger/i);
  assert.match(ANCHOR_NOTE, /UTC/);
  assert.match(ANCHOR_NOTE, /local calendar days/);
  assert.ok(ANCHOR_NOTE.length < 200, `one sentence, not an essay (${ANCHOR_NOTE.length} chars)`);
});

// ------------------------------------------------------- the pages wire it up

test('the fairness panel labels its window from the payload, not the select', () => {
  assert.match(panel, /import \{ ANCHOR_NOTE, utcWindowLabel \} from '\.\.\/windowlabel'/);
  assert.match(panel, /win: ResolvedWindow;/, 'the panel takes the resolved pair as a prop');
  assert.match(panel, /const winLabel = utcWindowLabel\(win\);/);
  // The vague client-side preset label must be gone from this component: it is
  // what made two pages say "last 30 days" while bounding different instants.
  assert.doesNotMatch(panel, /windowLabel\(/, 'no client-side window math in the panel');
  assert.match(panel, /<p className="dim footnote">\{ANCHOR_NOTE\}<\/p>/, 'the note sits under the interval it explains');
});

test('the heading separates the interval with · so the UTC anchor never nests', () => {
  // `… per user (30 Nov – 6 Dec 2026 (UTC))` is unreadable; the interval is
  // already parenthesised by its own anchor.
  assert.match(panel, /served vs consumed per user · \$\{winLabel\}/);
  assert.match(panel, /Your fairness — served vs consumed · \$\{winLabel\}/);
  assert.doesNotMatch(panel, /consumed \(\$\{winLabel\}\)/, 'no nested parens around the interval');
  assert.match(personal, /federated models · \{winLabel\}/);
});

test('both fairness pages hand the panel the payload’s own since/until', () => {
  assert.match(personal, /win=\{\{ since: d\.since, until: d\.until \}\}/);
  assert.match(admin, /const resolved = \{ since: stats\.data\.since, until: stats\.data\.until \};/);
  assert.match(admin, /win=\{resolved\}/);
  for (const [name, src] of [['Fairness.tsx', personal], ['AdminFederation.tsx', admin]] as const) {
    assert.ok(!src.includes('windowLabel'), `${name} must not build a window label client-side`);
  }
});

test('the Usage page prints the resolved window off the summary payload', () => {
  assert.match(usage, /import \{ ANCHOR_NOTE, localDayWindowLabel \} from '\.\.\/windowlabel'/);
  assert.match(usage, /localDayWindowLabel\(\s*daySummary\.data\.from,\s*daySummary\.data\.to,\s*daySummary\.data\.tz_offset,\s*\)/,
    'the printed interval is the server’s resolved from/to/tz_offset');
  assert.match(usage, /\{ANCHOR_NOTE\}/, 'the same note the fairness panel shows');
  // The ban: no component may format a range from the request parameters.
  assert.doesNotMatch(usage, /fmtUtcDay\(|fmtUtcMinute\(|utcWindowLabel\(/,
    'the Usage page has no business formatting a UTC window');
});

test('the payloads carry the resolved window in the types the pages read', () => {
  assert.match(api, /anchor: 'local';/, 'the Usage summary declares its local anchor');
  assert.match(api, /since: string;\s*until: string;\s*\/\*\*|since: string;\s*until: string;/);
  assert.match(api, /from: string;\s*to: string;\s*tz_offset: number;/);
  assert.equal((api.match(/anchor: 'utc';/g) ?? []).length, 4, 'all four fed stats shapes declare the UTC anchor');
});
