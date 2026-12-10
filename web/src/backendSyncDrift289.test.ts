// #289 pins: the backend-sync modal's model-list seams must survive the SAME
// drift law that motivated #265 (LineChart toValues) and #286 (fedperf
// toBucketArray) — a wire field that arrives as a truthy non-array (string,
// number, boolean, object, array-like) must project to NO rows, never throw.
// Two arms of one defect class in BackendSyncModal (web/src/components/
// BackendModals.tsx, anchors on main @ e70a5e51, all re-verified pre-edit):
//   ARM B (render phase, the real defect): :362 `probe_?.models ?? []` folds
//   NULLISH only, so a truthy non-array `models` rides into :364
//   `discovered.map(...)` (useMemo, render) and :459 `discovered.filter(...)`
//   (component body) → TypeError → the ErrorBoundary stack (main.tsx:40
//   top-level + Layout's per-route RouteBoundary) replaces the view with its
//   fallback until reload — bounded, NOT a blank page; the CHANGELOG and this
//   header keep that honesty.
//   ARM A (banner-degraded, less severe): :347 `(p.models ?? []).filter(...)`
//   inside probe().then() — the throw rejects the chain and the .catch at
//   :349-351 degrades it to setError(errMsg(e)): a visible error banner
//   instead of a probe result. Probed live (289-red-mechanism.log): all eight
//   drift shapes take exactly these two fates, and the catalog seam (:369
//   `catalog ?? []` → :373 `.filter` in render, guarded by probe_?.ok) throws
//   the third — included per the ticket's bounded-audit instruction, because
//   the caller trace PROVES a straight wire pass-through: Backends.tsx:107
//   `useLoad(() => api.models().then((r) => r.models))` → :462
//   `catalog={models.data ?? []}` → prop; request<T> JSON.parses and casts,
//   useLoad stores the loader result verbatim — nothing between the wire and
//   :373 sanitises (the CatalogModel[] type is an assertion, not a guard).
// The fix routes all three seams through ONE exported normaliser,
// `toModelRows` (web/src/modelRows.ts, `Array.isArray(v) ? v : []`) — the
// same rule as LineChart's toValues and fedperf's toBucketArray, in a NEW
// pure-leaf module: deliberately NOT imported from or coupled into fedperf.ts
// (different module, list-of-objects shape, not numeric buckets — the #286
// ticket's own guidance).
//
// PIN SHAPE — REAL BEHAVIOUR via DIRECT IMPORT of an extracted pure helper
// (the strongest sanctioned form, #286 lineage). Disclosure of the choice:
// BackendModals.tsx itself is NOT importable (hooks + JSX; chartA11y211's
// no-import rule for .tsx binds), but the ticket sanctions extraction where
// the seam lives in a helper — it does — so the normaliser is a pure leaf
// module (no React, no imports; the tsconfig "pure leaf modules import each
// other with an explicit .ts specifier" case) and the behaviour arms import
// and EXECUTE it against every drift shape: the defect arms die on the
// ACTUAL consumption TypeErrors, not on a format needle. Pre-fix the module
// does not exist, and the lazy loader below converts the missing-module link
// error into a LOUD assertion (the lineChartDrift265 "assertion RED, never a
// link error" discipline) — each behaviour test fails individually with the
// fail-closed anchor message. The wiring claim a behaviour pin cannot make —
// that ALL THREE seams in the component route through the one helper — rides
// the comment-stripped source shape (vendoredcss156/lineChartDrift265 idiom)
// with per-seam exact-spelling needles + a call-site count + fail-closed
// import anchor. STRIP SAFETY verified for THIS file (unlike fedperf.ts, a
// blunt strip is not automatically safe here): its only `//`-inside-string is
// the placeholder="http://localhost:8080" literal (:154), whose truncation
// is inert w.r.t. every pattern asserted below; all 19 `/*` hits are genuine
// comment starts.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - No React is executed: the pins prove the normaliser's behaviour and the
//   component's source wiring, not a rendered modal. ErrorBoundary
//   containment of a render throw is cited from main.tsx:40 + Layout's
//   RouteBoundary, not asserted here.
// - The mechanism arm (?? covers NULLISH only) passes PRE-FIX BY DESIGN: it
//   documents why the raw folds are the defect, so the RED file's story is
//   four loud failures + one intentional green, never a vacuous suite.
// - The wiring arm freezes the shipped spelling (import line, three exact
//   call sites, count of exactly 3); a deliberate restructure must re-pin.
// - The #286 M-lesson is honoured structurally: the shape needles carry NO
//   semantic teeth alone (a reverted call site still leaves the helper green;
//   an inverted helper still leaves the wiring green) — the behaviour arms
//   and the wiring arm are COMPLEMENTARY, and the mutant table proves both
//   halves die in their own direction.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

/** Lazy import with the fail-closed anchor: pre-fix the module does not exist
 *  and the link error becomes a named assertion failure, per test. */
async function loadNormaliser(): Promise<<T>(v: unknown) => T[]> {
  const mod = await import('./modelRows.ts').catch(() =>
    assert.fail('web/src/modelRows.ts does not exist — the #289 fix has not landed (fail-closed anchor)'),
  );
  assert.equal(
    typeof (mod as { toModelRows?: unknown }).toModelRows,
    'function',
    'web/src/modelRows.ts exports no `toModelRows` — the #289 fix has not landed (fail-closed anchor)',
  );
  return (mod as { toModelRows: <T>(v: unknown) => T[] }).toModelRows;
}

// The drift set — #286's eight shapes: the ticket's named class (truthy
// non-arrays) plus the falsy non-nullish shapes (0, '', false) that ?? also
// misses. Every one of them pre-fix rode into the folds verbatim.
const DRIFT: unknown[] = ['nope', '', 42, 0, false, {}, { 0: 1 }, { length: 2, 0: 'a', 1: 'b' }];

/** Generic fixture rows — .invalid ids, no identity, no host anywhere. */
type Row = {
  id: string;
  in_catalog: boolean;
  detected?: boolean;
  backend_id?: number;
  upstream_model?: string;
};
const ROW_A: Row = { id: 'alpha.invalid', in_catalog: false, detected: true, backend_id: 1, upstream_model: 'alpha' };
const ROW_B: Row = { id: 'beta.invalid', in_catalog: true, backend_id: 1, upstream_model: 'beta' };
const HEALTHY: Row[] = [ROW_A, ROW_B];

test('#289 toModelRows folds truthy non-array drift to [] and never throws (the arm-B seam)', async () => {
  const toModelRows = await loadNormaliser();
  // Pre-fix, the equivalent consumption dies with the ACTUAL render-phase
  // TypeError ("discovered.map is not a function") — see 289-red-mechanism.log.
  for (const d of DRIFT) {
    assert.deepEqual(toModelRows(d), [], `drift ${JSON.stringify(d)} must fold to [], got ${JSON.stringify(toModelRows(d))}`);
  }
  // The nullish controls were ALREADY green pre-fix (?? covers null/undefined:
  // a failed or empty probe) and must stay green — the fix widens the guard,
  // it never narrows it.
  assert.deepEqual(toModelRows(null), []);
  assert.deepEqual(toModelRows(undefined), []);
  // Healthy arrays pass through UNCHANGED — same reference, elements never
  // rewritten, no copy: the acceptance criterion "healthy input observably
  // unchanged" is an identity, not just a deepEqual.
  assert.equal(toModelRows(HEALTHY), HEALTHY, 'a healthy array must pass through by reference');
  assert.deepEqual(toModelRows([]), []);
});

test('#289 every sync-modal consumer over drift reads EMPTY, never throws (both arms + catalog)', async () => {
  const toModelRows = await loadNormaliser();
  for (const d of DRIFT) {
    // ARM B render-phase consumers, post-fix spellings of :362→:364/:459/:399/:428.
    const discovered = toModelRows<Row>(d);
    const ids = new Set(discovered.map((m) => m.id)); // :364
    assert.equal(ids.size, 0, `drift ${JSON.stringify(d)}: discoveredIds must be empty`);
    assert.equal(discovered.filter((m) => !m.in_catalog).length, 0, `drift ${JSON.stringify(d)}: newCount must be 0`); // :459
    const seeds: Record<string, unknown> = {}; // :399 seed loop
    for (const m of discovered) {
      if (m.detected) seeds[m.id] = true;
    }
    assert.deepEqual(seeds, {}, `drift ${JSON.stringify(d)}: no seed may be invented`);
    assert.equal(new Map(discovered.map((m) => [m.id, m])).size, 0, `drift ${JSON.stringify(d)}: meta map must be empty`); // :428
    // ARM A effect consumer, post-fix spelling of :347 — an EMPTY checked set,
    // never a chain rejection into the error banner.
    const checked = new Set(toModelRows<Row>(d).filter((m) => !m.in_catalog).map((m) => m.id));
    assert.equal(checked.size, 0, `drift ${JSON.stringify(d)}: checked set must be empty`);
    // CATALOG seam (:369→:373): a drifted catalog prop feeds the vanished diff
    // NOTHING — no render throw, no invented vanished rows.
    const catalogRows = toModelRows<Row>(d);
    const vanished = catalogRows.filter((m) => m.backend_id === 1 && !ids.has(m.upstream_model ?? ''));
    assert.equal(vanished.length, 0, `drift ${JSON.stringify(d)}: vanished block must be empty`);
  }
});

test('#289 mechanism: ?? covers NULLISH only — the raw folds really do throw on every drift shape', () => {
  // GREEN PRE-FIX BY DESIGN (disclosed in the header): this arm documents the
  // defect mechanism itself, so the suite can never be accused of passing
  // vacuously — and it keeps teeth if a raw fold is ever reintroduced, because
  // the wiring arm's needles die alongside it.
  for (const d of DRIFT) {
    assert.throws(
      () => (d as Row[] | null ?? []).map((m) => m.id),
      TypeError,
      `the :364-class fold must throw on drift ${JSON.stringify(d)}`,
    );
    assert.throws(
      () => (d as Row[] | null ?? []).filter((m) => !m.in_catalog),
      TypeError,
      `the :347/:459-class fold must throw on drift ${JSON.stringify(d)}`,
    );
  }
  // The operator is not broken, it is NARROW: nullish folds were already safe.
  assert.deepEqual((null ?? []).map((m: Row) => m.id), []);
  assert.deepEqual((undefined ?? []).filter((m: Row) => !m.in_catalog), []);
});

test('#289 healthy input is observably unchanged: folded consumption equals the pre-fix folds', async () => {
  const toModelRows = await loadNormaliser();
  // The pre-fix spellings evaluated on HEALTHY data (what users see today) …
  const preChecked = new Set((HEALTHY ?? []).filter((m) => !m.in_catalog).map((m) => m.id));
  const preIds = new Set((HEALTHY ?? []).map((m) => m.id));
  const preNewCount = (HEALTHY ?? []).filter((m) => !m.in_catalog).length;
  const preSeeds = HEALTHY.filter((m) => m.detected).map((m) => m.id);
  // … and the post-fix spellings over the same payload: identical, by value.
  const postChecked = new Set(toModelRows<Row>(HEALTHY).filter((m) => !m.in_catalog).map((m) => m.id));
  const postIds = new Set(toModelRows<Row>(HEALTHY).map((m) => m.id));
  const postNewCount = toModelRows<Row>(HEALTHY).filter((m) => !m.in_catalog).length;
  const postSeeds = toModelRows<Row>(HEALTHY).filter((m) => m.detected).map((m) => m.id);
  assert.deepEqual([...postChecked].sort(), [...preChecked].sort());
  assert.deepEqual([...postIds].sort(), [...preIds].sort());
  assert.equal(postNewCount, preNewCount);
  assert.deepEqual(postSeeds, preSeeds);
  // The nullish control (failed/empty probe → models: null) reads the same
  // both ways: the ?? fold already covered it and the guard preserves that.
  const nullPre = new Set((null ?? []).filter((m: Row) => !m.in_catalog).map((m) => m.id));
  const nullPost = new Set(toModelRows<Row>(null).filter((m) => !m.in_catalog).map((m) => m.id));
  assert.deepEqual([...nullPost], [...nullPre]);
  assert.equal(nullPost.size, 0);
});

test('#289 wiring: BackendSyncModal routes all three model-list seams through toModelRows', () => {
  const raw = readFileSync(new URL('./components/BackendModals.tsx', import.meta.url), 'utf8');
  // Comments stripped so neither prose nor a stale comment can stand in for (or
  // against) a real call site. Blunt-strip safety VERIFIED for this file: the
  // only `//`-in-string is the :154 placeholder literal (truncation inert
  // w.r.t. every pattern below); all `/*` hits are genuine comment starts.
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
  // Fail-closed anchor: pre-fix the import does not exist and this dies
  // loudly (assertion RED, never a vacuous pass).
  assert.match(
    code,
    /import \{ toModelRows \} from '\.\.\/modelRows';/,
    'BackendModals.tsx does not import the #289 normaliser — the fix has not landed (fail-closed anchor)',
  );
  // One call site per seam, each with its honest element type: the effect
  // pre-check (arm A), the render memo (arm B) and the catalog rows.
  assert.match(code, /toModelRows<ProbeModel>\(p\.models\)/, 'the arm-A seam (:347) does not route through toModelRows');
  assert.match(code, /toModelRows<ProbeModel>\(probe_\?\.models\)/, 'the arm-B seam (:362) does not route through toModelRows');
  assert.match(code, /toModelRows<CatalogModel>\(catalog\)/, 'the catalog seam (:369) does not route through toModelRows');
  // Exactly three call sites module-wide: a fourth raw consumer or a bypassed
  // seam moves this count — re-pin deliberately (the #265/#286 count idiom).
  // The import line itself does not match (no `<`/`(` follows the name there).
  assert.equal(
    (code.match(/toModelRows\s*[<(]/g) ?? []).length,
    3,
    'expected exactly three toModelRows call sites (arm A, arm B, catalog)',
  );
  // The nullish-only folds ARE the defect (#289, same law as #265/#286): gone
  // from every model-list seam. Targeted needles — the module's OTHER `?? []`
  // (:451 res.skipped, an add-result toast field outside this ticket's
  // audited seams, reported §11) is deliberately NOT needle-banned here.
  assert.doesNotMatch(code, /\.models \?\?/, 'a `.models ?? ` seam survived — the nullish-only guard is the defect (#289)');
  assert.doesNotMatch(code, /catalog \?\?/, 'a `catalog ?? ` seam survived — the nullish-only guard is the defect (#289)');
});
