// Source pins for #115 — silent background polls with a persistent failure
// note. Same idiom as hardening.test.ts (no DOM harness: read the source,
// fail the suite when an invariant disappears). The staleness rule itself
// (stale.ts / isStale) is pinned by useLoad.test.ts and is untouched here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// Every non-test source file under pages/ and components/.
const pageSources = (): string[] =>
  ['./pages/', './components/'].flatMap((dir) =>
    readdirSync(new URL(dir, import.meta.url))
      .filter((f) => (f.endsWith('.tsx') || f.endsWith('.ts')) && !f.endsWith('.test.ts'))
      .map((f) => dir + f),
  );

test('#115 no in-flight "Refreshing…" render survives anywhere in pages/ or components/', () => {
  // The blink was the complaint: it inserted a line above the content on
  // every 10 s poll and hid exactly when the refresh actually failed. Zero
  // occurrences of the word in any rendered source file — comments count
  // too, so the habit cannot sneak back with a friendly reminder beside it.
  // (Test files quote the string to pin its absence; they are excluded.)
  for (const f of pageSources()) {
    assert.ok(!src(f).includes('Refreshing'), `${f} still mentions "Refreshing"`);
  }
});

test('#115 the shared note never shipped: every page already had its Banner, so the component is dead code', () => {
  // ocr round 2: the peering drawer ALSO had a retained-branch Banner
  // (pre-existing since #41/#50) - the last place the note lived. With it
  // gone the component has zero consumers, and dead code is deleted, not
  // guarded. The wording must not survive anywhere either.
  for (const f of [...pageSources(), './components/ui.tsx']) {
    assert.ok(!src(f).includes('StaleNote'), `${f} still references StaleNote`);
    assert.ok(!src(f).includes('Auto-refresh failing'), `${f} still carries the note wording`);
  }
});

test('#115 the failure message is SINGLE per page: the retained-branch Banner is it', () => {
  // Every polling surface already carried a retained-branch 'Refresh
  // failed' Banner covering the exact stale && error case - the blink
  // removal adds nothing to them, and a second note would double-message
  // (builder-flagged for five pages, ocr round caught the sixth).
  const bannered = ['./pages/Backends.tsx', './pages/AdminAudit.tsx', './pages/AdminNotices.tsx', './pages/History.tsx', './pages/AdminFederation.tsx', './components/PeeringSection.tsx'];
  for (const f of bannered) {
    assert.ok(!src(f).includes('<StaleNote'), `${f} must not double-message`);
    assert.match(src(f), /Refresh failed/, `${f} keeps its failure Banner`);
  }
});

test('#115 the honest four keep their own stale&&error Banners', () => {
  // The audit's keep-list: these pages already told the failed-refresh
  // story persistently; the blink removal must not have touched that.
  assert.match(src('./pages/Fairness.tsx'), /stats\.stale && stats\.error/);
  assert.match(src('./pages/Usage.tsx'), /Refresh failed — showing the last loaded summary/);
  assert.match(src('./pages/AdminModels.tsx'), /Backend list refresh failed — locks follow the last loaded list/);
  assert.match(src('./pages/AdminFedPerf.tsx'), /Refresh failed — figures are from the last successful load/);
});

test('#115 key-filter options survive a poll (submit-time validity, not render-time erasure)', () => {
  // The dropdowns used to render `stale ? [] : data` — the whole option
  // list vanished for every poll window (the bigger jump of the two). The
  // retained options now keep rendering; the #41/#44 guard moved to where
  // acting on a stale id is actually possible: the select is disabled
  // while stale (keyDropdownDisabled) and key_id only rides the query
  // with the user it belongs to (keyFilterValue) — both pinned for their
  // own semantics in usageKey.test.ts, which is the submit-time half.
  const hist = src('./pages/History.tsx');
  const usage = src('./pages/Usage.tsx');
  assert.doesNotMatch(hist, /keys\.stale \? \[\]/);
  assert.doesNotMatch(usage, /keyOptions\.stale \? \[\]/);
  assert.match(hist, /\(keys\.data \?\? \[\]\)\.map/);
  assert.match(usage, /\(keyOptions\.data \?\? \[\]\)\.map/);
  // The guards that carry the original intent stay wired to the stale flag:
  assert.match(hist, /disabled=\{keyDropdownDisabled\(admin, userId, keys\.stale\)\}/);
  assert.match(usage, /disabled=\{keyDropdownDisabled\(admin, userId, keyOptions\.stale\)\}/);
});

test('#115 first-load Loading guards untouched (loading && !data)', () => {
  // The complaint was the poll blink, never the honest first-load spinner:
  // every touched page keeps its loading && !data gate (ticket item D).
  const gates: Array<[string, RegExp]> = [
    ['./pages/Backends.tsx', /backends\.loading && !backends\.data/],
    ['./pages/Fairness.tsx', /stats\.loading && !d/],
    ['./pages/Usage.tsx', /daySummary\.loading && !daySummary\.data/],
    ['./pages/History.tsx', /rows\.loading && !rows\.data/],
    ['./pages/AdminAudit.tsx', /data\.loading && !data\.data/],
    ['./pages/AdminNotices.tsx', /if \(state\.loading && !state\.data\) return <Loading \/>;/],
    ['./pages/AdminFederation.tsx', /peers\.loading && !peers\.data/],
    ['./pages/AdminFedPerf.tsx', /perf\.loading && !perf\.data/],
    ['./pages/AdminModels.tsx', /models\.loading && !models\.data/],
    ['./components/PeeringSection.tsx', /if \(state\.loading && !state\.data\) return <Loading \/>;/],
  ];
  for (const [f, re] of gates) {
    assert.match(src(f), re, `${f} keeps its first-load guard`);
  }
});
