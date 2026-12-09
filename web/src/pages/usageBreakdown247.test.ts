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
  // (The OCR round added the house eslint-disable for the omitted dep —
  // tolerated here, pinned strictly by the block below.)
  assert.match(
    page,
    /useLayoutEffect\(\(\) => \{\n\s+setLoadedBy\(groupBy\);\n(?:\s+\/\/ eslint-disable-next-line react-hooks\/exhaustive-deps\n)?\s+\}, \[groupSummary\.data\]\);/,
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
  assert.match(page, /error: breakdownError,/, 'the verdict must be fed the arm-selected feed’s error (ocr round)');
});

// ── OCR round (#247, post-approval pass) ─────────────────────────────────
// The two blocks below pin the adjudicated findings: the day arm's error
// feed (medium/bug — groupSummary.error is structurally null in day mode,
// so a failed daySummary REFRESH rendered the buckets as fresh beneath the
// summary panel's banner) and the stamp effect's house disable comment.

/** One rendered state of the selection, as the spy sees it. */
interface Selection {
  dayArm: boolean;
  groupBy: string;
  daySummary: { error: string | null; data: unknown };
  groupSummary: { error: string | null; data: unknown };
  loadedBy: string | null;
  tableGroups: unknown[];
}

/**
 * The SHIPPED feed-selection + verdict statements, extracted from the page
 * and EVALUATED against a spy `breakdownView`: the spy records the exact
 * feed object the component builds and defers the verdict to the real
 * helper (also evaluated from source). Pre-fix the extractor anchors on
 * `const breakdown =` and the spy captures the blind feed; post-fix it
 * anchors on `const breakdownError` and captures the fed one. Same
 * statements, same injection — the difference the assertions see is the
 * page's own.
 */
const evalSelection = (): ((s: Selection) => { captured: Feed; verdict: string }) => {
  const start = page.indexOf('const breakdownError') >= 0 ? page.indexOf('const breakdownError') : at(page, 'const breakdown = breakdownView(', 'the verdict statement');
  // Search for the CALL from `start` on — the first `breakdownView(` in the
  // file is the helper's own declaration, not the panel's call.
  const callStart = page.indexOf('breakdownView(', start);
  assert.ok(callStart >= start, 'the verdict statement calls the helper');
  const objOpen = page.indexOf('{', callStart);
  const close = matchBrace(page, objOpen);
  const end = page.indexOf(');', close);
  assert.ok(end >= close, 'the verdict statement ends with the object close');
  const stmt = page.slice(start, end + 2);
  const realView = evalView();
  const run = new Function(
    'dayArm',
    'groupBy',
    'daySummary',
    'groupSummary',
    'loadedBy',
    'tableGroups',
    'breakdownView',
    `${stmt}\nreturn breakdown;`,
  );
  return (s: Selection) => {
    let captured: Feed | null = null;
    const verdict = run(
      s.dayArm,
      s.groupBy,
      s.daySummary,
      s.groupSummary,
      s.loadedBy,
      s.tableGroups,
      (feed: Feed) => {
        captured = feed;
        return realView(feed);
      },
    ) as string;
    assert.ok(captured, 'the spy saw the feed the component builds');
    return { captured: captured as Feed, verdict };
  };
};

test('#247 OCR: the day arm reports the FEED’S own error — a failed day refresh must not render the buckets as fresh', () => {
  // The mechanism, leg by leg against real source: the day-mode loader
  // short-circuits to Promise.resolve(null) (`rangeInvalid || groupBy ===
  // 'day'`), useLoad clears error on EVERY dep run, so groupSummary.error
  // is structurally null while the day tab is open — yet the day arm's
  // rows come from daySummary.data. The outer gate catches only the
  // no-data cases; a failed daySummary REFRESH with retained data reached
  // the ladder with error=null and the table read as fresh beneath the
  // summary panel's banner (worded about the SUMMARY, never the buckets).
  const select = evalSelection();
  const buckets = { groups: [{ key: 'd1' }] };
  const dayFailure: Selection = {
    dayArm: true,
    groupBy: 'day',
    daySummary: { error: 'upstream exploded', data: buckets },
    groupSummary: { error: null, data: null },
    loadedBy: 'user',
    tableGroups: [{}, {}, {}],
  };
  // CONTROL: the pre-fix wiring fed groupSummary.error unconditionally —
  // replayed here, it is BLIND to this scenario (the dead note).
  const preFixErrorFeed = (s: Selection): string | null => s.groupSummary.error;
  assert.equal(preFixErrorFeed(dayFailure), null, 'control: the pre-fix error feed is structurally null on the day tab');
  // The shipped selection must report the feed whose rows are on screen.
  const day = select(dayFailure);
  assert.equal(
    day.captured.error,
    'upstream exploded',
    'the day arm must be fed daySummary.error — the rows on screen belong to that feed',
  );
  assert.equal(day.verdict, 'rows', 'the buckets are kept (the note rides the fed error in the JSX, pinned below)');
  // The arm exemption survives the fix: a switch INTO day is never
  // stale-dimensioned (daySummary's deps never carry groupBy).
  assert.equal(day.captured.staleDimension, false, 'the day arm stays exempt from the dimension gate');
  // Healthy day tab: no error rides in, verdict unchanged.
  const healthy = select({ ...dayFailure, daySummary: { error: null, data: buckets } });
  assert.equal(healthy.captured.error, null);
  assert.equal(healthy.verdict, 'rows');
  // Non-day arms are UNCHANGED by the fix: the feed is groupSummary.error.
  const nonDay = select({
    dayArm: false,
    groupBy: 'user',
    daySummary: { error: null, data: null },
    groupSummary: { error: 'upstream exploded', data: buckets },
    loadedBy: 'user',
    tableGroups: [{}, {}],
  });
  assert.equal(nonDay.captured.error, 'upstream exploded');
  assert.equal(nonDay.verdict, 'rows');
  // …and the dimension gate still fires on them through the same statements.
  const switched = select({
    dayArm: false,
    groupBy: 'model',
    daySummary: { error: null, data: null },
    groupSummary: { error: null, data: buckets },
    loadedBy: 'user',
    tableGroups: [{}, {}],
  });
  assert.equal(switched.captured.staleDimension, true);
  assert.equal(switched.verdict, 'loading');
});

test('#247 OCR: every message the panel renders reads the fed error, and the stamp omission carries the house disable', () => {
  // The error input follows the arm selection — one value, three render
  // sites, so the verdict and the notes can never disagree about WHO failed.
  assert.match(
    page,
    /const breakdownError = dayArm \? daySummary\.error : groupSummary\.error;/,
    'the fed error must be the arm-selected feed error, declared once',
  );
  assert.match(page, /error: breakdownError,/, 'the verdict must be fed the arm-selected error');
  assert.match(page, /<Banner>\{breakdownError\}<\/Banner>/, 'the bare-banner arm must speak the fed error');
  const noteGates = page.match(/\{breakdownError && \(/g) ?? [];
  assert.equal(
    noteGates.length,
    2,
    'BOTH kept-content arms (rows + retained-empty) must gate their Refresh-failed note on the fed error',
  );
  assert.doesNotMatch(
    page,
    /\{groupSummary\.error && \(/,
    'no breakdown note may read groupSummary directly again — the day arm would go mute',
  );
  // Finding 1: the deliberate dep omission names itself with the house
  // disable, verbatim the useLoad.ts:141 / Drawer.tsx:180 / ui.tsx:162 /
  // AdminModels.tsx:359 form — last line before the deps close.
  assert.match(
    page,
    /setLoadedBy\(groupBy\);\n\s+\/\/ eslint-disable-next-line react-hooks\/exhaustive-deps\n\s+\}, \[groupSummary\.data\]\);/,
    'the stamp effect must carry the house eslint-disable for the omitted groupBy dep',
  );
});