// #291 pins: the sync modal's ADD-RESULT seam must survive the SAME drift
// law that motivated #265 (LineChart toValues), #286 (fedperf toBucketArray)
// and #289 (this modal's probe/catalog LIST seams, modelRows.ts toModelRows)
// — a wire field that arrives as a truthy non-array must project to NO rows,
// never throw. The seam: after `POST /api/backends/{id}/models`, the
// BackendSyncModal event handler consumes the parsed-JSON AddModelsResult
// OUTSIDE its try (BackendModals.tsx, anchors re-verified on main @
// 0ec8c372 — the ticket's :443/:464 matched the #289 fix-branch tip
// 2b4abb2b, :451 the pre-#289 main e70a5e51; see report-291.md for the
// full old→new table):
//   :444 `for (const c of res.created)` (inside the #37 patchModel block)
//   :465 `onAdded(res.created.length, res.skipped ?? [], metaFailed, metaError)`
//        → the parent pages (Backends.tsx:472-475, MyServers.tsx:454-457)
//        feed addModelsToastText (:271-288), whose :279 `skipped.length` and
//        :280 `skipped.join(', ')` are the LAST raw reads of the seam.
// request<T> (api.ts) JSON.parses and CASTS — the AddModelsResult type is an
// assertion on parsed JSON, not a guard, and api-contract.md:67/:148 document
// the wire shape the server answers.
//
// THE MECHANISM (the #50 freeze class, traced live — 291-red-mechanism.log):
// `??` covers NULLISH only, so every truthy non-array rides into the reads
// verbatim. Two freeze fates skip `setAdding(false)`/`setChecked(new Set())`
// (:469/:470) and leave the modal frozen on "Adding…" with
// `dismissable={!adding}` (:478) locking EVERY other exit:
//   (a) a non-iterable `created` (number, boolean, plain object, array-like)
//       throws a handler-phase TypeError at :444 — the consumption sits
//       OUTSIDE the try DELIBERATELY (:462-464: a throw from the parent's
//       handler must not surface as an add-failure banner and re-arm the
//       button for a duplicate submit), so the throw escapes the handler and
//       the state updates below never run;
//   (b) a string or length-carrying array-like `skipped` reaches the toast's
//       `skipped.join(', ')` (:280) — String has no .join — and the
//       TypeError propagates back THROUGH the onAdded call at :465, same
//       frozen fate.
// Iterable junk ('nope', '') slips past (a) but lands on (b) or corrupts the
// count read at :465 (`'nope'.length === 4` → "Added 4 model(s)" — a LIE,
// the non-freezing harm of this seam). Nullish controls (failed/empty add,
// `skipped` omitted) were already green under `?? []` and stay green.
//
// The fix folds the result ONCE at consumption: `foldAddResult` (NEW pure
// leaf web/src/addResult.ts) delegates BOTH list fields to #289's
// `toModelRows` (web/src/modelRows.ts — reused, not duplicated; the leaf's
// contract is untouched) after guarding the container read the fields hang
// off (a drifted result OBJECT folds to empty lists too — the fields cannot
// be consumed safely off a non-object envelope, and `res.created` on null is
// the same freeze; disclosed as part of the seam, NOT whole-object
// validation: element-FIELD reads inside rows stay the app-wide
// whole-object-validation posture, out of scope per the ticket). Same
// projection law as #289: real arrays pass through BY REFERENCE, drift
// projects to ZERO rows — never parsed into invented rows, never padded.
//
// PIN SHAPE — DIRECT IMPORT of the extracted pure leaf (the #289 sanctioned
// form), disclosed: BackendModals.tsx itself is NOT importable (hooks + JSX;
// the house has no DOM harness), so the behaviour arms import and EXECUTE
// foldAddResult against every drift shape, and the wiring claim the
// behaviour pins cannot make — that ALL consumption of res.created/res.skipped
// in the component routes through the one fold — rides the comment-stripped
// source shape with exact-spelling needles, a call-site count and a
// zero-raw-reads negative (STRONGER than #289's arm: :451-era `res.skipped ??
// []`, which #289 deliberately left unbanned and reported §11, is now
// needle-BANNED — this ticket owns it). Pre-fix the module does not exist and
// the lazy loader converts the missing-module link error into a LOUD
// assertion per test (the lineChartDrift265 "assertion RED, never a link
// error" discipline). STRIP SAFETY re-verified for THIS file at 0ec8c372:
// its only `//`-inside-string is the :155 placeholder literal (truncation is
// inert w.r.t. every pattern asserted below); all 19 `/*` hits are genuine
// comment starts.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - No React is executed: the pins prove the fold's behaviour and the
//   component's source wiring, not a rendered modal. The freeze itself
//   (adding stuck true, dismissable locked) is modelled by the mechanism
//   arm's throw assertions, not by a state machine.
// - addModelsToastText's composition is NOT replicated as a pin (it lives in
//   the non-importable .tsx; replicating it would be reconstruction) — the
//   parity arm pins what the seam hands IT: identical arrays, identical
//   branch selection, identical joined text on healthy payloads.
// - The mechanism arm passes PRE-FIX BY DESIGN: it documents the defect
//   (?? covers NULLISH only; the raw reads really do throw or lie), so the
//   RED file's story is five loud failures + one intentional green.
// - The wiring arm freezes the shipped spelling (import line, one fold call,
//   loop + onAdded spellings); a deliberate restructure must re-pin.
// - The #286 M-lesson is honoured structurally: the shape needles carry NO
//   semantic teeth alone (an inverted fold still leaves the wiring green),
//   and the behaviour pins carry no wiring teeth (a reverted call site still
//   leaves the fold green) — the mutant table proves both halves die in
//   their own direction.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

/** Lazy import with the fail-closed anchor: pre-fix the module does not exist
 *  and the link error becomes a named assertion failure, per test. */
async function loadFolder(): Promise<(v: unknown) => { created: unknown[]; skipped: string[] }> {
  const mod = await import('./addResult.ts').catch(() =>
    assert.fail('web/src/addResult.ts does not exist — the #291 fix has not landed (fail-closed anchor)'),
  );
  assert.equal(
    typeof (mod as { foldAddResult?: unknown }).foldAddResult,
    'function',
    'web/src/addResult.ts exports no `foldAddResult` — the #291 fix has not landed (fail-closed anchor)',
  );
  return (mod as { foldAddResult: (v: unknown) => { created: unknown[]; skipped: string[] } }).foldAddResult;
}

// The drift set — #286's eight shapes, the same class #289 pinned for the
// probe/catalog seams: the ticket's named truthy non-arrays plus the falsy
// non-nullish shapes (0, '', false) that `??` also misses.
const DRIFT: unknown[] = ['nope', '', 42, 0, false, {}, { 0: 1 }, { length: 2, 0: 'a', 1: 'b' }];

/** The container shapes the fold must also survive: drift plus the nullish
 *  envelopes (a 204-style empty body parses to null; request<T> casts it). */
const CONTAINERS: unknown[] = [...DRIFT, null, undefined, [], [1]];

/** Generic created-row fixtures — .invalid names, no identity, no host. */
type CreatedRow = { id: number; name: string; upstream_model: string };
const ROW_A: CreatedRow = { id: 1, name: 'alpha.invalid', upstream_model: 'alpha.invalid' };
const ROW_B: CreatedRow = { id: 2, name: 'beta.invalid', upstream_model: 'beta.invalid' };
const HEALTHY_CREATED: CreatedRow[] = [ROW_A, ROW_B];

test('#291 foldAddResult folds drifted created to [] and preserves the healthy array by reference', async () => {
  const foldAddResult = await loadFolder();
  // Pre-fix, the equivalent consumption dies with the ACTUAL handler-phase
  // TypeError ("created is not iterable"-class) or lies through .length —
  // see 291-red-mechanism.log.
  for (const d of DRIFT) {
    const folded = foldAddResult({ created: d, skipped: [] });
    assert.deepEqual(folded.created, [], `drift ${JSON.stringify(d)} must fold created to [], got ${JSON.stringify(folded.created)}`);
  }
  // A real array passes through UNCHANGED — same reference, elements never
  // rewritten, no copy: "healthy input observably unchanged" is an identity.
  const ok = { created: HEALTHY_CREATED, skipped: [] };
  assert.equal(foldAddResult(ok).created, HEALTHY_CREATED, 'a healthy created array must pass through by reference');
  assert.deepEqual(foldAddResult(ok).created, HEALTHY_CREATED);
  // The fold is PURE: the input envelope is never mutated.
  const snapshot = JSON.stringify(ok);
  foldAddResult(ok);
  assert.equal(JSON.stringify(ok), snapshot, 'foldAddResult must not mutate its input');
});

test('#291 foldAddResult folds drifted skipped to [] — the nullish-only ?? [] guard is gone', async () => {
  const foldAddResult = await loadFolder();
  for (const d of DRIFT) {
    const folded = foldAddResult({ created: [], skipped: d });
    assert.deepEqual(folded.skipped, [], `drift ${JSON.stringify(d)} must fold skipped to [], got ${JSON.stringify(folded.skipped)}`);
  }
  // The nullish controls were ALREADY green pre-fix (`res.skipped ?? []`
  // covered undefined when the server omits the field, and null) and must
  // stay green — the fix widens the guard, it never narrows it.
  assert.deepEqual(foldAddResult({ created: [], skipped: undefined }).skipped, []);
  assert.deepEqual(foldAddResult({ created: [], skipped: null }).skipped, []);
  assert.deepEqual(foldAddResult({ created: [] }).skipped, [], 'an omitted skipped field folds to []');
  // Healthy skipped arrays pass through by reference too.
  const skipped = ['beta.invalid'];
  assert.equal(foldAddResult({ created: [], skipped }).skipped, skipped);
});

test('#291 a drifted result object folds to EMPTY lists — the container read cannot throw either', async () => {
  const foldAddResult = await loadFolder();
  // `res.created` on a null/non-object envelope is the SAME handler-phase
  // freeze (TypeError reading a property of null), so the fold guards the
  // container read the two fields hang off — disclosed scope inclusion, NOT
  // whole-object validation of rows.
  for (const c of CONTAINERS) {
    const folded = foldAddResult(c);
    assert.deepEqual(folded, { created: [], skipped: [] }, `container ${JSON.stringify(c)} must fold to empty lists`);
  }
});

test('#291 mechanism: the raw add-result reads really do throw or lie — ?? covers NULLISH only (#50 freeze class)', () => {
  // GREEN PRE-FIX BY DESIGN (disclosed in the header): this arm documents
  // the defect mechanism itself, so the RED story is never vacuous.
  // `??` passes every non-nullish value through VERBATIM — drift included:
  for (const d of DRIFT) {
    assert.equal(d ?? [], d, `?? must let drift ${JSON.stringify(d)} ride through untouched`);
  }
  // Fate (a), :444-class for-of: every non-iterable shape throws a
  // handler-phase TypeError — outside the try, so setAdding(false)/setChecked
  // never run and the modal freezes on "Adding…" with every exit locked.
  for (const d of [42, 0, false, {}, { 0: 1 }, { length: 2, 0: 'a', 1: 'b' }]) {
    assert.throws(
      () => {
        for (const _ of d as never[]) void _;
      },
      TypeError,
      `the :444-class for-of must throw on drift ${JSON.stringify(d)}`,
    );
  }
  // Iterable junk slips past (a) — and lands on (b) or the lying count:
  assert.equal(('nope' as unknown as string[] | null ?? []).length, 4, 'the :465 count read must LIE on "nope" (pre-fix harm)');
  assert.throws(
    () => ('nope' as unknown as string[] ?? []).join(', '),
    TypeError,
    'the :280 toast join must throw on a drifted string (String has no .join)',
  );
  assert.throws(
    () => ({ length: 2, 0: 'a', 1: 'b' } as unknown as string[] ?? []).join(', '),
    TypeError,
    'the :280 toast join must throw on an array-like (no .join method)',
  );
  // The nullish controls were already green pre-fix and stay green:
  assert.deepEqual((null ?? []).join(', '), '');
  assert.deepEqual((undefined ?? []).length, 0);
});

test('#291 healthy add results are observably unchanged: folded consumption equals the raw reads', async () => {
  const foldAddResult = await loadFolder();
  // What the seam hands the parent pages + addModelsToastText on HEALTHY
  // payloads, pre-fix (raw reads) vs post-fix (folded) — identical.
  const RES = { created: HEALTHY_CREATED, skipped: ['beta.invalid'] };
  const folded = foldAddResult(RES);
  assert.equal(folded.created, RES.created, 'created must be the SAME array (reference identity)');
  assert.equal(folded.skipped, RES.skipped, 'skipped must be the SAME array (reference identity)');
  // :444 loop visits, in order, over both spellings:
  const rawVisits: string[] = [];
  for (const c of RES.created) rawVisits.push(c.upstream_model);
  const postVisits: string[] = [];
  for (const c of folded.created as CreatedRow[]) postVisits.push(c.upstream_model);
  assert.deepEqual(postVisits, rawVisits);
  // :465 count + the toast branch selection (:279) + joined text (:280):
  assert.equal(folded.created.length, RES.created.length);
  const rawText = (RES.skipped ?? []).length > 0 ? `skipped ${(RES.skipped ?? []).length}: ${(RES.skipped ?? []).join(', ')}` : 'base';
  const postText = folded.skipped.length > 0 ? `skipped ${folded.skipped.length}: ${folded.skipped.join(', ')}` : 'base';
  assert.equal(postText, rawText);
  // The omitted-skipped control (server answers created-only): raw `?? []`
  // and the fold agree exactly.
  const NOSKIP = { created: [ROW_A] };
  assert.deepEqual(foldAddResult(NOSKIP).skipped, NOSKIP.skipped ?? []);
});

test('#291 wiring: the add-result seam routes through foldAddResult — zero raw res.created/res.skipped reads remain', () => {
  const raw = readFileSync(new URL('./components/BackendModals.tsx', import.meta.url), 'utf8');
  // Comments stripped so neither prose nor a stale comment can stand in for
  // (or against) a real call site. Blunt-strip safety VERIFIED for this file
  // at 0ec8c372: the only `//`-in-string is the :155 placeholder literal
  // (truncation inert w.r.t. every pattern below); all `/*` hits are genuine
  // comment starts.
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
  // Fail-closed anchor: pre-fix the import does not exist and this dies
  // loudly (assertion RED, never a vacuous pass).
  assert.match(
    code,
    /import \{ foldAddResult \} from '\.\.\/addResult';/,
    'BackendModals.tsx does not import the #291 folder — the fix has not landed (fail-closed anchor)',
  );
  // ONE fold at consumption, feeding every consumer downstream:
  assert.match(code, /const \{ created, skipped \} = foldAddResult\(res\);/, 'the fold destructure does not match the shipped spelling');
  assert.match(code, /for \(const c of created\)/, 'the :444-class loop does not consume the FOLDED created');
  assert.match(code, /onAdded\(created\.length, skipped, metaFailed, metaError\);/, 'the :465-class onAdded call does not consume the FOLDED lists');
  // Exactly one fold call module-wide: a second raw consumer or a bypassed
  // seam moves this count — re-pin deliberately (the #265/#286/#289 count idiom).
  // The import line itself does not match (no `(` follows the name there).
  assert.equal(
    (code.match(/foldAddResult\s*\(/g) ?? []).length,
    1,
    'expected exactly one foldAddResult call site (the consumption fold)',
  );
  // ZERO raw reads of the two wire fields remain — stronger than #289's arm,
  // which deliberately left :451-era `res.skipped ?? []` unbanned (reported
  // §11); THIS ticket owns that seam, so the negative needle now bans it.
  assert.doesNotMatch(code, /res\.created/, 'a raw `res.created` read survived — the nullish-only posture is the #291 defect');
  assert.doesNotMatch(code, /res\.skipped/, 'a raw `res.skipped` read survived — the nullish-only `?? []` guard is the #291 defect');
});