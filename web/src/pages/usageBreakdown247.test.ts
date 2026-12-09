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

// ── Ticket #278: the server-cap notice speaks only for a trusted payload ───
// The #49 bucket-list cap banner sat OUTSIDE the #247 verdict ladder, right
// under the "Breakdown by {x}" heading that flips INSTANTLY with Group by,
// reading neither the verdict nor the stamp: it rendered from the RETAINED
// payload's `truncated` flag whatever verdict the panel showed. A switch
// away from a capped dimension kept the previous dimension's cap fact beside
// the Loading spinner — a cap claim about buckets no one can see, under the
// flipped heading — and through a FAILED refetch the stale notice persisted
// beside the bare error banner for the whole outage. useLoad keeps `data`
// across dep changes AND after failed refetches: exactly the window #247
// pinned for ROWS. The rows got gated; the notice did not.
// Fix shape (pinned here): the notice renders only in the verdict's blessed
// arms ('rows' | 'empty'), where the retained payload IS the current
// dimension's — and its payload selector is IDENTICAL to `tableGroups`', so
// flag and rows can never disagree once the gate passes. Same idiom as the
// top of this file: the shipped guard is cut out of the page and EVALUATED
// against the verdict the shipped feed-selection statements compute; the
// pre-fix selector is replayed verbatim as the control arm.

/** Minimal bucket-payload shape the cap flag rides. */
interface CapPayload {
  groups: { key: string }[];
  truncated?: boolean;
}

/** What the extracted guard predicate sees. */
interface CapEnv {
  breakdown: string;
  groupBy: string;
  daySummary: { data: unknown };
  groupSummary: { data: unknown };
}

/**
 * A Selection whose tableGroups mirror whichever feed's groups the page
 * reads — the same derivation the page's `tableGroups` memo performs, so
 * rowCount cannot drift from the payload under test.
 */
const withRows = (s: Selection): Selection => ({
  ...s,
  tableGroups:
    ((s.dayArm ? s.daySummary.data : s.groupSummary.data) as CapPayload | null)?.groups ?? [],
});

/**
 * The SHIPPED cap-notice guard, extracted from the page and evaluated. The
 * slice runs from the `{` that opens the guard's JSX expression — skipping
 * any JSX comment between it and the heading — to the `<Banner kind="info">`
 * element, tracking quotes and comments and bracket depth. The operand chain
 * is cut at its LAST top-level `&&`: everything past that operator is the
 * banner slot (an open paren plus comments), which carries no decision, and
 * the remainder re-closes as `… && true`. Pre-fix that leaves the bare
 * payload selector — no verdict anywhere; post-fix the verdict gate is part
 * of the conjunction the evaluator sees.
 */
const evalCapGuard = (): ((env: CapEnv) => boolean) => {
  const head = '>Breakdown by {breakdownBy}</h3>';
  let i = at(page, head, 'the breakdown heading') + head.length;
  let open = -1;
  for (;;) {
    const c = page.indexOf('{', i);
    assert.ok(c >= 0, 'the cap guard must sit under the breakdown heading');
    if (page.startsWith('/*', c + 1)) {
      const close = page.indexOf('*/}', c + 2);
      assert.ok(close >= 0, 'a JSX comment before the guard must close');
      i = close + 3;
      continue;
    }
    open = c;
    break;
  }
  const bannerAt = at(page, '<Banner kind="info">', 'the cap banner');
  assert.ok(bannerAt > open, 'the cap banner must follow the guard');
  const bounds: number[] = [];
  let depth = 0;
  let quote = '';
  for (let j = open + 1; j < bannerAt; j++) {
    const ch = page[j] as string;
    if (quote) {
      if (ch === '\\') j += 1;
      else if (ch === quote) quote = '';
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') quote = ch;
    else if (ch === '/' && page[j + 1] === '/') {
      const nl = page.indexOf('\n', j);
      assert.ok(nl >= 0 && nl < bannerAt, 'a line comment inside the guard closes before the banner');
      j = nl;
    } else if (ch === '/' && page[j + 1] === '*') {
      const end = page.indexOf('*/', j);
      assert.ok(end >= 0 && end + 1 < bannerAt, 'a block comment inside the guard closes before the banner');
      j = end + 1;
    } else if (ch === '(' || ch === '[' || ch === '{') depth += 1;
    else if (ch === ')' || ch === ']' || ch === '}') depth -= 1;
    else if (depth === 0 && ch === '&' && page[j + 1] === '&') {
      bounds.push(j);
      j += 1;
    }
  }
  assert.ok(bounds.length >= 1, 'the cap guard must be a conjunction');
  const last = bounds[bounds.length - 1] as number;
  const js = `return Boolean(${page.slice(open + 1, last)} && true);`;
  const pred = new Function('breakdown', 'groupBy', 'daySummary', 'groupSummary', js) as (
    breakdown: string,
    groupBy: string,
    daySummary: { data: unknown },
    groupSummary: { data: unknown },
  ) => boolean;
  return (env: CapEnv) => pred(env.breakdown, env.groupBy, env.daySummary, env.groupSummary);
};

/** The shipped guard over a selection and the verdict the panel computes. */
const noticeFor = (guard: (env: CapEnv) => boolean, s: Selection, verdict: string): boolean =>
  guard({ breakdown: verdict, groupBy: s.groupBy, daySummary: s.daySummary, groupSummary: s.groupSummary });

/**
 * The PRE-FIX cap-notice selector, replayed verbatim as the control arm: it
 * reads the flag and NOTHING else — no verdict, no stamp. Not a strawman:
 * this is what shipped, and the divergence assertions below hinge on it.
 */
const preFixNotice = (s: Selection): boolean =>
  Boolean(
    (s.groupBy === 'day'
      ? (s.daySummary.data as CapPayload | null)?.truncated
      : (s.groupSummary.data as CapPayload | null)?.truncated),
  );

test('#278 a stale dimension suppresses the cap notice — the pre-fix guard printed it under the flipped heading', () => {
  const select = evalSelection();
  const guard = evalCapGuard();
  const usersCapped: CapPayload = { groups: [{ key: 'u1' }, { key: 'u2' }], truncated: true };

  // Defect scenario (a): a capped USER payload is retained, the user picks
  // Model — the heading has flipped, the refetch is in flight, the verdict
  // is the load state and NO table is on screen.
  const switched = withRows({
    dayArm: false,
    groupBy: 'model',
    daySummary: { error: null, data: null },
    groupSummary: { error: null, data: usersCapped },
    loadedBy: 'user',
    tableGroups: [],
  });
  assert.equal(select(switched).verdict, 'loading', 'premise: the panel is in the load state, no table');
  assert.equal(preFixNotice(switched), true, 'control: the pre-fix guard printed the invisible buckets’ cap fact');
  assert.equal(
    noticeFor(guard, switched, select(switched).verdict),
    false,
    'the shipped guard must suppress the notice while the verdict is untrusted',
  );

  // Defect scenario (b): the same switch and the refetch FAILS — the bare
  // error banner is the whole panel, and pre-fix the stale cap notice
  // persisted beside it for the entire outage.
  const failed = withRows({ ...switched, groupSummary: { error: 'upstream exploded', data: usersCapped } });
  assert.equal(select(failed).verdict, 'error');
  assert.equal(preFixNotice(failed), true, 'control: the stale notice survived the outage pre-fix');
  assert.equal(
    noticeFor(guard, failed, select(failed).verdict),
    false,
    'an error verdict vouches for nothing — the notice hides',
  );

  // Honesty leg: with no payload at all the flag is undefined and BOTH the
  // pre-fix and shipped guards stay quiet — that window was never broken.
  const noData = withRows({
    dayArm: false,
    groupBy: 'model',
    daySummary: { error: null, data: null },
    groupSummary: { error: null, data: null },
    loadedBy: 'user',
    tableGroups: [],
  });
  assert.equal(preFixNotice(noData), false);
  assert.equal(noticeFor(guard, noData, select(noData).verdict), false);
});

test('#278 the blessed arms still render the notice — rows, retained-empty and the day arm (no over-suppression)', () => {
  const select = evalSelection();
  const guard = evalCapGuard();
  const dayCapped: CapPayload = { groups: [{ key: 'd1' }], truncated: true };

  // Current dimension, capped, rows on screen: the notice belongs here.
  const rows = withRows({
    dayArm: false,
    groupBy: 'user',
    daySummary: { error: null, data: null },
    groupSummary: { error: null, data: { groups: [{ key: 'u1' }], truncated: true } },
    loadedBy: 'user',
    tableGroups: [],
  });
  assert.equal(select(rows).verdict, 'rows');
  assert.equal(noticeFor(guard, rows, select(rows).verdict), true, 'the blessed rows arm renders the cap fact');

  // Retained ZERO rows are still retained data (#50-ocr): the flag rides the
  // same trusted payload and must still speak — a rows-only gate dies here.
  const zero = withRows({
    dayArm: false,
    groupBy: 'user',
    daySummary: { error: null, data: null },
    groupSummary: { error: null, data: { groups: [], truncated: true } },
    loadedBy: 'user',
    tableGroups: [],
  });
  assert.equal(select(zero).verdict, 'empty');
  assert.equal(noticeFor(guard, zero, select(zero).verdict), true, 'the retained-empty arm renders the cap fact too');

  // Day arm — unchanged IN SUBSTANCE: its feed is never dimension-stale, so
  // its flag always described the day buckets on screen. Healthy tab:
  const dayOk = withRows({
    dayArm: true,
    groupBy: 'day',
    daySummary: { error: null, data: dayCapped },
    groupSummary: { error: null, data: null },
    loadedBy: 'user',
    tableGroups: [],
  });
  assert.equal(select(dayOk).verdict, 'rows');
  assert.equal(noticeFor(guard, dayOk, select(dayOk).verdict), true, 'the day arm’s cap fact still renders');

  // …and through a failed refresh the day buckets are KEPT (the trust gate
  // exempts the arm), so the notice stays beside the kept-rows note exactly
  // as it always did — the gate changes nothing the day arm used to say.
  const dayFailed = withRows({
    ...dayOk,
    daySummary: { error: 'upstream exploded', data: dayCapped },
  });
  assert.equal(select(dayFailed).verdict, 'rows');
  assert.equal(noticeFor(guard, dayFailed, select(dayFailed).verdict), true, 'day-arm substance unchanged across a failed refresh');
});

test('#278 the cap notice’s guard reads the ladder’s OWN verdict, ahead of the flag, on the table’s selector', () => {
  // Shape half (the behaviour half is the evaluator above): the gate must be
  // the verdict object the ladder consumes — same identifier, both blessed
  // arms — and must PRECEDE the `.truncated` read, not trail it.
  assert.match(
    page,
    /\{\s*\(breakdown === 'rows' \|\| breakdown === 'empty'\)\s*&&/,
    'the cap notice must be gated on the verdict — the same object the ladder below renders',
  );
  const gateAt = at(page, "breakdown === 'rows'", 'the verdict gate');
  const flagAt = at(page, '.truncated', 'the cap flag read');
  assert.ok(gateAt < flagAt, 'the gate must precede the flag read — a trailing condition vouches for nothing');
  // Selector identity: the flag reads the SAME arm-selected payload the
  // table does — that is why a passed gate makes flag and rows agree.
  assert.match(
    page,
    /\(groupBy === 'day' \? daySummary\.data\?\.truncated : groupSummary\.data\?\.truncated\)/,
    'the cap flag must keep reading the arm-selected payload',
  );
  assert.match(
    page,
    /const src = groupBy === 'day' \? daySummary\.data\?\.groups : groupSummary\.data\?\.groups;/,
    'the table’s own selector — the identity the fix’s claim rests on',
  );
});