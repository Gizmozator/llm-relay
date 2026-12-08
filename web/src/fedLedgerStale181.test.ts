// Source pins for #181 — the admin Federation page's fairness ledger must say
// out loud when its figures froze. Same idiom as staleNote115.test.ts: no DOM
// harness, read the source and fail the suite when an invariant disappears.
//
// The page re-reads stats on its own poll tick (#188 gave it a slower one), and
// useLoad keeps the last good payload when a poll fails, so a failing stats
// endpoint leaves the ledger on
// screen labelled with the RETAINED payload's own since/until (#154). Without
// a note the frozen figures read as live, which is the UI stating something
// untrue. The note is a plain per-page Banner: staleNote115.test.ts bans a
// shared StaleNote component, and that ban still holds.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

// The Ledger component sliced out, so nothing below can be satisfied by a
// banner that belongs to another section of the same page.
const ledgerOf = (s: string): string => {
  const start = s.indexOf('function Ledger({');
  const end = s.indexOf('/** One served/consumed rollup table');
  assert.ok(start > 0 && end > start, 'the Ledger component is still there to inspect');
  return s.slice(start, end);
};

test('#181 a failed ledger poll says so instead of reading as live', () => {
  const ledger = ledgerOf(fed);
  // The gate is a FAILED poll AND retained data: an in-flight refetch is not a
  // failure (#115 — a silent background refresh must not blink), and with no
  // data there is nothing stale to show (the no-data Banner already covers it).
  // Either spelling of "failed poll over a retained payload" satisfies the pin:
  // this page's `error && data`, or the house idiom `stale && error` that
  // staleNote115.test.ts pins elsewhere for this page family — `isStale` is
  // hasData && (loading || hasError), so below the no-data return the two
  // tests are identical. The gate still has to GATE on something: a bare
  // `stats.error` (no retained-data term) fails the pin, and would blink.
  assert.match(
    ledger,
    /stats\.(error && stats\.data|stale && stats\.error)\s*\?\s*\(\s*<Banner>/,
    'the note is gated on a failed poll over a retained payload',
  );
  assert.match(
    ledger,
    /Refresh failed — the ledger below is from the last successful load/,
    'the note names what froze, in the wording the rest of the page uses',
  );
  assert.match(
    ledger,
    /last successful load\. \{stats\.error\}/,
    'the note carries the load error, like the page’s other refresh failures',
  );
});

test('#181 the note sits above the figures and the ledger keeps rendering under it', () => {
  const ledger = ledgerOf(fed);
  const note = ledger.indexOf('Refresh failed — the ledger below');
  assert.ok(note > 0, 'the note exists');
  // Below the no-data early return: a first load that fails keeps its own
  // single Banner rather than a note about figures that never appeared.
  const noData = ledger.indexOf('if (!stats.data)');
  assert.ok(noData > 0 && noData < note, 'the note comes after the no-data early return');
  // One note, not one per role branch: both roles read the same payload.
  assert.equal(
    (ledger.match(/Refresh failed — the ledger below/g) ?? []).length,
    1,
    'the sentence is built once and reused, not copy-pasted per role',
  );
  // Both role branches render it, as a sibling AHEAD of their panels — a note
  // below the figures it describes points at nothing (the AdminFedPerf rule).
  assert.equal(
    (ledger.match(/<>\s*\{staleBanner\}\s*<FairnessPanel/g) ?? []).length,
    2,
    'hub and spoke each open their fragment with the note, above the panels',
  );
  assert.ok(ledger.indexOf('<FairnessPanel') > note, 'the note precedes the first figure panel');
});

test('#181 a failed poll keeps the retained rows on screen — the note is additive', () => {
  const ledger = ledgerOf(fed);
  // The retained payload is the last known truth: the note explains it, it
  // never replaces it. A role branch hidden behind the error would take away
  // the very figures the banner says are merely old.
  for (const role of ['hub', 'spoke']) {
    const at = ledger.indexOf(`stats.data.role === '${role}'`);
    assert.ok(at > 0, `the ${role} branch is still there`);
    const head = ledger.slice(at, ledger.indexOf('<FairnessPanel', at));
    assert.ok(
      !head.includes('stats.error'),
      `the ${role} branch renders its panels regardless of a failed poll`,
    );
  }
});
