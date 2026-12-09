// Ticket #247: the Usage breakdown panel rendered whatever payload happened
// to exist under whatever label happened to be current. useLoad keeps `data`
// across a dep change (its documented contract since #41), so a Group-by
// switch showed the PREVIOUS dimension's buckets under the new
// "Breakdown by {x}" heading and column header until the refetch landed —
// mislabeled rows with no signal (usernames under a "by key" heading, or
// vice versa). And the error arm lacked the `!data` guard its sibling
// panels carry, so a failed REFETCH replaced a fully-populated table with a
// bare banner — against the #50-ocr policy this same file documents for the
// detail panel: "a failed refetch keeps the rows and says what happened".
//
// The runner has no DOM and cannot import a .tsx page, so — the idiom of
// usageGroupLabel212.test.ts and backendsDeleteTip202.test.ts — the REAL
// `breakdownView` is extracted from the shipped source, its type annotations
// stripped, and EVALUATED: the verdicts asserted below are the ones the page
// renders, not a restatement. The wiring pins tie the component to the
// helper (routing, the stamp effect, the staleDimension computation), and
// the CONTROL arms replay the PRE-FIX ladder verbatim and prove the two
// logics diverge on exactly the two defect scenarios — a pin whose controls
// only assert the happy path would not discriminate.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./Usage.tsx', import.meta.url), 'utf8');

/** Index of `needle`, failing with a named message instead of a bare -1. */
const at = (s: string, needle: string, what: string): number => {
  const i = s.indexOf(needle);
  assert.ok(i >= 0, `expected ${what} to be present — teach the extraction: ${needle}`);
  return i;
};

/** Index just past the `{ … }` block that opens at `open`. */
const matchBrace = (s: string, open: number): number => {
  let depth = 0;
  for (let i = open; i < s.length; i++) {
    if (s[i] === '{') depth += 1;
    else if (s[i] === '}') {
      depth -= 1;
      if (depth === 0) return i + 1;
    }
  }
  return assert.fail('the helper block is balanced') as never;
};

/** The verdict inputs, mirroring the helper's BreakdownFeed. */
interface Feed {
  error: string | null;
  hasData: boolean;
  rowCount: number;
  staleDimension: boolean;
}

/** The shipped `breakdownView`, evaluated from the source as plain JS. */
const evalView = (): ((feed: Feed) => string) => {
  const start = at(page, 'function breakdownView(', 'the breakdown render-decision helper');
  const paramClose = page.indexOf(')', start);
  const open = page.indexOf('{', paramClose);
  assert.ok(paramClose > start && open > paramClose, 'the helper signature is (feed): Verdict {');
  const raw = page.slice(start, matchBrace(page, open));
  const js = raw
    .replace('(feed: BreakdownFeed)', '(feed)')
    .replace('): BreakdownView {', ') {');
  assert.notEqual(js, raw, 'the annotation strip did not fire — the helper signature moved; teach the strip');
  assert.ok(
    !/:\s*(BreakdownFeed|BreakdownView|string|number|boolean)\b/.test(js),
    'the helper still carries type annotations after stripping — teach the strip',
  );
  return new Function(`${js}\nreturn breakdownView;`)() as (feed: Feed) => string;
};

/**
 * The PRE-FIX ladder, verbatim in behaviour: Loading while
 * `loading && !data`; then ANY error wins over retained rows (no `!data`
 * guard); then the row count decides. Reproduced here — not as a strawman
 * — so the control arms can prove the new helper DISCRIMINATES on the two
 * defect scenarios instead of merely passing its own contract.
 */
const preFixView = (s: {
  loading: boolean;
  error: string | null;
  hasData: boolean;
  rowCount: number;
}): string => (s.loading && !s.hasData ? 'loading' : s.error ? 'error' : s.rowCount === 0 ? 'empty' : 'rows');

test('#247 a grouping switch refuses the previous dimension rows (and the pre-fix ladder did not)', () => {
  // The defect scenario: Key rows are retained, the user picks Model, the
  // refetch is in flight. The heading and column header have ALREADY flipped
  // with the select.
  const switched: Feed = { error: null, hasData: true, rowCount: 5, staleDimension: true };
  assert.equal(
    preFixView({ loading: true, error: null, hasData: true, rowCount: 5 }),
    'rows',
    'control: the pre-fix ladder renders the retained rows — the mislabel this ticket removes',
  );
  assert.equal(
    evalView()(switched),
    'loading',
    'the helper must refuse another grouping’s buckets while the stamp disagrees with the heading',
  );
  // …and with no payload at all the very same verdict is the load state.
  assert.equal(
    evalView()({ error: null, hasData: false, rowCount: 0, staleDimension: true }),
    'loading',
  );
});

test('#247 a failed refetch keeps trustworthy rows — the pre-fix ladder banner-swallowed them', () => {
  // Defect scenario (b): the table is fully populated and the refetch fails.
  const populated: Feed = { error: 'upstream exploded', hasData: true, rowCount: 5, staleDimension: false };
  assert.equal(
    preFixView({ loading: false, error: 'upstream exploded', hasData: true, rowCount: 5 }),
    'error',
    'control: the pre-fix error arm replaces the populated table with a bare banner',
  );
  assert.equal(
    evalView()(populated),
    'rows',
    'the #50-ocr policy: a failed refetch keeps the rows (the component says so beside them)',
  );
  // Retained ZERO rows stay zero — the empty state, still carrying the note.
  assert.equal(
    evalView()({ error: 'upstream exploded', hasData: true, rowCount: 0, staleDimension: false }),
    'empty',
  );
});

test('#247 an error with nothing trustworthy to keep is still the bare banner', () => {
  // The sibling panels' `error && !data` arm — preserved, not widened away.
  const feed = { error: 'upstream exploded', hasData: false, rowCount: 0, staleDimension: false } as Feed;
  assert.equal(evalView()(feed), 'error');
  assert.equal(preFixView({ loading: false, error: feed.error, hasData: false, rowCount: 0 }), 'error');
  // A switch whose refetch FAILED: the error speaks, the wrong-dimension
  // rows never do — stale rows are not "kept" just because they exist.
  assert.equal(
    evalView()({ error: 'upstream exploded', hasData: true, rowCount: 5, staleDimension: true }),
    'error',
  );
});

test('#247 the healthy verdicts are unchanged, and an in-flight same-dimension refresh stays silent', () => {
  const view = evalView();
  // First load, nothing on screen.
  assert.equal(view({ error: null, hasData: false, rowCount: 0, staleDimension: false }), 'loading');
  assert.equal(preFixView({ loading: true, error: null, hasData: false, rowCount: 0 }), 'loading');
  // Happy path.
  assert.equal(view({ error: null, hasData: true, rowCount: 3, staleDimension: false }), 'rows');
  assert.equal(preFixView({ loading: false, error: null, hasData: true, rowCount: 3 }), 'rows');
  // A healthy empty result.
  assert.equal(view({ error: null, hasData: true, rowCount: 0, staleDimension: false }), 'empty');
  // #115: a refetch over retained SAME-dimension rows renders the rows and
  // says nothing — the fix must not reintroduce the blink.
  assert.equal(view({ error: null, hasData: true, rowCount: 3, staleDimension: false }), 'rows');
  assert.equal(preFixView({ loading: true, error: null, hasData: true, rowCount: 3 }), 'rows');
});

test('#247 the component routes the panel through the helper, not an inline ladder', () => {
  // The wiring half: a helper nobody calls is decoration.
  assert.match(
    page,
    /const breakdown = breakdownView\(\{/,
    'the breakdown panel must derive its verdict from the pure helper',
  );
  assert.match(page, /breakdown === 'loading' \? \(/, "the ladder's loading arm must read the verdict");
  assert.match(page, /breakdown === 'error' \? \(/, "the ladder's error arm must read the verdict");
  assert.match(page, /breakdown === 'empty' \? \(/, "the ladder's empty arm must read the verdict");
  // The pre-fix shapes must not come back beside the helper.
  assert.doesNotMatch(
    page,
    /groupSummary\.loading && !groupSummary\.data \? \(/,
    'the pre-fix Loading head must not reappear next to the verdict',
  );
  assert.doesNotMatch(
    page,
    /\) : groupSummary\.error \? \(/,
    'the pre-fix unconditional error arm must not reappear next to the verdict',
  );
  // The kept-rows note mirrors the detail panel's #50-ocr policy.
  assert.match(
    page,
    /Refresh failed — showing the last loaded buckets\./,
    'a failed refetch over kept rows must say so (the detail panel’s policy, mirrored)',
  );
});

test('#247 the grouping stamp rides the payload identity, before paint, and gates the verdict', () => {
  // useLayoutEffect, not useEffect (#141, AdminFedPerf's stated reasoning):
  // a passive effect runs AFTER the browser paints, so the frame a fresh
  // payload lands on would paint rows still stamped with the old grouping.
  assert.match(
    page,
    /useLayoutEffect\(\(\) => \{\n\s+setLoadedBy\(groupBy\);\n\s+\}, \[groupSummary\.data\]\);/,
    'the stamp must land with the payload, before paint, keyed on the payload identity alone — groupBy is deliberately NOT a dep (stamping on the switch would bless the old rows as the new dimension’s)',
  );
  // The trust inputs: the payload feeding the CURRENT heading, and the gate
  // that excludes the day arm (daySummary's deps never carry groupBy, so a
  // switch cannot stale its labels).
  assert.match(
    page,
    /staleDimension: !dayArm && loadedBy !== groupBy,/,
    'the dimension gate must compare the stamp to the heading and spare the day arm',
  );
  assert.match(
    page,
    /hasData: \(dayArm \? daySummary\.data : groupSummary\.data\) !== null,/,
    'the trust input must be the payload the CURRENT heading names',
  );
  assert.match(page, /error: groupSummary\.error,/, 'the verdict must be fed the feed’s own error');
});