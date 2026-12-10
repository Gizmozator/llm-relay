// #288 pins: the strict-equality checklist conversions. The house checklist
// forbids loose equality ("using == and != is forbidden; use strict equality
// === / !==" — the rule the #258 C.75 fix violated at its Keys.tsx:53 gate);
// the scanner noted NO eqeqeq lint config exists anywhere in the repo, so the
// rule is convention-enforced, not tool-enforced. This pin is the
// convention-enforcement half for the CONVERTED sites: source-shape per the
// hardening/uiGaps258/cssTokens259 idiom (readFileSync + fail-closed named
// assertions), one test per converted file, two arms each:
//
//   STRICT arm  — the converted strict spelling is present (count >= the
//                 documented site count): a conversion reverted to loose dies.
//   LOOSE arm   — the loose spelling occurs ZERO times: a regression that
//                 reintroduces `!=` at a converted site dies, fail-closed.
//
// CONVERSION CENSUS (sweep over web/src, strict-pattern grep cross-checked
// against a fixed-string superset scan; full enumeration + per-site decisions
// in the ticket report /tmp/opencode/loop-v053/288-sweep.txt):
//
//   CONVERTED (7 sites, 4 files) — every operand verified `T | null` with NO
//   undefined member, so `!== null` is behaviourally identical AND stricter
//   (the loose form bought nothing at any of them):
//   - pages/Keys.tsx:53        peers.error            LoadState.error: string | null (useLoad.ts:8)
//   - components/ModelCells.tsx:332,337  b.owner_user_id  Backend.owner_user_id: number | null (api.ts:201, required)
//   - pages/Backends.tsx:380,561,564    b.owner_user_id  same Backend type (drawer prop `b: Backend`, :514)
//   - pages/AdminModels.tsx:147         b.owner_user_id  same Backend type (inside the `b &&` guard)
//
//   EXCLUDED, recorded with reasons (NOT pinned — pinning an exclusion would
//   block the very improvement the checklist wants):
//   - 6 comment/prose hits (`==` in chat.test.ts:224,235,
//     chatUsageCeil281.test.ts:100, FairnessPanel.tsx:501, AdminModels.tsx:1075;
//     `!=` in api.ts:1772) — not operators.
//   - 2 regex-literal data pins: vendoredcss156.test.ts:136 (`!=` is POSIX sh
//     test syntax inside the Makefile recipe bytes the regex asserts) and
//     serverowned.test.ts:62 (a doesNotMatch regression guard naming a legacy
//     source shape) — converting either would alter what it pins.
//   - 3 typed-union `!= null` sites the ticket's own exclusion clause covers
//     (operand type genuinely includes undefined; the strict equivalent needs
//     two clauses, and a one-clause `!== null` would FLIP behaviour there):
//     BackendModals.tsx:122 (`backend?: Backend` prop → `backend?.owner_user_id`
//     is number | null | undefined), api.test.ts:52 (`init?.signal` is
//     AbortSignal | null | undefined), AdminModels.tsx:1099 (pricePairs tuple
//     element is number | null | undefined).
//   - AdminModels.tsx:1137 `m.pending_price_in != null` — the ticket's NAMED
//     FENCE, out of demanded scope; `pending_price_in?: number | null`
//     (api.ts:358) is optional, so the operand is undefined-typed and the
//     loose form is the single-expression nullish check. Left with reason.
//
// WHY NOT A WHOLE-TREE PIN: a grep pin over all of web/src would fire on the
// six prose hits above (comments are indistinguishable from code to a plain
// grep), so it would need a comment/string-stripping parser to pass —
// disproportionate for a style class, and the repo has no eslint config to
// hang an eqeqeq rule on anyway. If the owner wants tree-wide enforcement the
// honest answer is an automated check (eslint + @typescript-eslint no-eq-eq),
// not a bespoke grep; disclosed in the ticket report. The proportionate bar
// the ticket offered — a source-shape pin over the converted sites — is what
// this file is.
//
// DETERMINISM: pure synchronous file reads + substring counts; no sleeps, no
// timers, no randomness, no network. RED on pristine main (all eight arms
// fail: zero strict spellings, seven loose spellings present — the Keys arm's
// loose count is 1, the other three files' are 2/3/1). Mutant expectation:
// reverting ANY single conversion drops that file's strict count below its
// documented minimum AND raises its loose count above zero — its named leg
// dies, no other file's arms move.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

/** Exact substring occurrence count — deterministic, no regex escaping games. */
const countOf = (haystack: string, needle: string): number =>
  haystack.split(needle).length - 1;

test('#288 strict equality: the Keys.tsx token-panel gate reads peers.error !== null (no loose !=)', () => {
  const keys = src('./pages/Keys.tsx');
  // LoadState.error is `string | null` (useLoad.ts:8) — never undefined — so
  // the strict form is the exact equivalent of the #258 loose one (#288).
  assert.ok(
    countOf(keys, 'peers.error !== null') >= 1,
    'KEYS-GATE-STRICT: the showServers gate must compare peers.error with !== null (#288)',
  );
  assert.equal(
    countOf(keys, 'peers.error != null'),
    0,
    'KEYS-GATE-LOOSE: loose `peers.error != null` is forbidden by the house checklist (#288)',
  );
});

test('#288 strict equality: ModelCells owner cells compare owner_user_id !== null (both sites)', () => {
  const cells = src('./components/ModelCells.tsx');
  // Backend.owner_user_id is a REQUIRED `number | null` (api.ts:201) — no
  // undefined member, `!== null` exact. Two converted sites: ownerCellLabel
  // (:332) and ownerCellTitle (:337).
  assert.ok(
    countOf(cells, 'b.owner_user_id !== null') >= 2,
    'MODELCELLS-STRICT: both owner cells (label + title) must compare with !== null (#288)',
  );
  assert.equal(
    countOf(cells, 'b.owner_user_id != null'),
    0,
    'MODELCELLS-LOOSE: loose `b.owner_user_id != null` is forbidden by the house checklist (#288)',
  );
});

test('#288 strict equality: Backends owner column and drawer compare owner_user_id !== null (all three sites)', () => {
  const backends = src('./pages/Backends.tsx');
  // Three converted sites on the same required `number | null` field: the
  // Owner column cell (:380), the drawer's ownerValue (:561) and its
  // ownerUser lookup (:564).
  assert.ok(
    countOf(backends, 'b.owner_user_id !== null') >= 3,
    'BACKENDS-STRICT: all three owner_user_id comparisons (column + drawer x2) must use !== null (#288)',
  );
  assert.equal(
    countOf(backends, 'b.owner_user_id != null'),
    0,
    'BACKENDS-LOOSE: loose `b.owner_user_id != null` is forbidden by the house checklist (#288)',
  );
});

test('#288 strict equality: AdminModels owner cell compares owner_user_id !== null', () => {
  const admin = src('./pages/AdminModels.tsx');
  // One converted site: the catalog row's Owner cell (:147, inside the
  // `b &&` guard, so the same required `number | null` Backend field). The
  // file's two OTHER loose `!= null` sites are deliberate exclusions with
  // recorded reasons (typed-union :1099, ticket-fenced :1137) — this pin
  // names the converted site only and must not police the exclusions.
  assert.ok(
    countOf(admin, 'b.owner_user_id !== null') >= 1,
    'ADMINMODELS-STRICT: the Owner cell must compare owner_user_id with !== null (#288)',
  );
  assert.equal(
    countOf(admin, 'b.owner_user_id != null'),
    0,
    'ADMINMODELS-LOOSE: loose `b.owner_user_id != null` is forbidden by the house checklist (#288)',
  );
});
