// #164 — the Federation performance drawer was the last windowed panel still
// printing a client-derived label ("last 7 days", "November 2026") after #154
// stated every other window. Its payload already echoes the resolved
// since/until pair (fedWindow, UTC-anchored, `until` exclusive), so the fix
// feeds those through windowlabel.ts like the other two pages.
//
// These pins hold three things:
//
//  1. The drawer's label is the payload's own resolved interval — never a
//     window rebuilt from the days=/month= parameter it sent (the
//     duplicated-predicate drift #95/#106 ban, #154's third page).
//  2. The shown-window staleness machinery survives the change: the label
//     flips with the figures, never ahead of them (nextShownWindow stays
//     load-bearing — the label reads the ADOPTED payload, not the live one).
//  3. The exclusive-`until` display rule and the UTC anchor hold for the
//     shapes the perf payload carries — month preset, rolling window,
//     all-time — matching #154's cases.
//
// No DOM harness in this repo (`node --test` only): the page wiring is pinned
// at source level, the way window154.test.ts and nav88.test.ts do.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { utcWindowLabel } from './windowlabel.ts';

const perf = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');

// ------------------------------------------------------- the page wiring

test('the perf drawer labels its window from the payload, not the select (#164)', () => {
  assert.match(perf, /import \{ utcWindowLabel \} from '\.\.\/windowlabel';/);
  // The printed interval is the payload's own echoed since/until — the same
  // shape the other two pages hand utcWindowLabel.
  assert.match(
    perf,
    /utcWindowLabel\(\{ since: shown\.data\.since, until: shown\.data\.until \}\)/,
    'the label is the ADOPTED payload’s resolved window',
  );
  // The ban: no client-side window math. Lowercase w — the call above is
  // utcWindowLabel( with a capital W and does not match, same trick as the
  // #154 pins.
  assert.doesNotMatch(perf, /windowLabel\(/, 'no client-side window math in the drawer');
  // The vague label builder is no longer even imported from the UI kit.
  assert.doesNotMatch(
    perf,
    /import \{[^}]*\bwindowLabel\b[^}]*\} from '\.\.\/components\/ui'/,
    'the drawer does not import the client-side label builder',
  );
});

test('the perf drawer keeps its shown-window staleness machinery (#164)', () => {
  // The label flips with the figures, never ahead: nextShownWindow still
  // adopts the pair only when a fresh payload lands, and the adoption still
  // runs before paint (#141).
  assert.match(perf, /nextShownWindow\(shown, win, perf\.data, perf\.stale\)/);
  assert.match(perf, /useLayoutEffect\(/, 'the adoption runs before paint (#141)');
});

// ------------------------------------- the label rule on perf payload shapes

test('a month preset on the perf drawer prints the days it INCLUDES (#164)', () => {
  // month=2026-11 → [1 Nov 00:00Z, 1 Dec 00:00): the exclusive `until` must
  // not read as an included day — the off-by-one #154 exists to remove.
  assert.equal(
    utcWindowLabel({ since: '2026-11-01T00:00:00Z', until: '2026-12-01T00:00:00Z' }),
    '1–30 Nov 2026 (UTC)',
  );
});

test('a rolling window on the perf drawer says → now, in UTC (#164)', () => {
  // days=N → since = the fetch instant − N×24h, until = "" (open upper
  // bound): the label names the instant it starts at and ends "→ now".
  assert.equal(
    utcWindowLabel({ since: '2026-11-30T14:23:05Z', until: '' }),
    '30 Nov 2026, 14:23 → now (UTC)',
  );
});

test('the perf drawer’s label states its anchor on every shape (#164)', () => {
  // Every window kind the perf payload carries ends in its UTC anchor — the
  // same statement the fairness panel and the admin Federation page make.
  for (const w of [
    { since: '2026-11-01T00:00:00Z', until: '2026-12-01T00:00:00Z' }, // month preset
    { since: '2026-11-30T14:23:05Z', until: '' }, // rolling days=N
    { since: '0000-01-01T00:00:00Z', until: '' }, // all=1 (retained ledger)
  ]) {
    assert.match(utcWindowLabel(w), /\(UTC\)$/, `anchor stated for ${JSON.stringify(w)}`);
  }
});
