// #158 — the dashboard folds a utilization member row under its group instead
// of drawing two peer series for one traffic. The fold is pure (node --test,
// no DOM harness): these pins hold the sub-row ordering, the NEVER-SUM rule
// (the parent's figure is the group's own MAX-per-member load, not a total of
// its children — summing double-counts the way #165 did), and the page wiring
// at source level (Dashboard folds through foldUtil; the payload type carries
// the annotation the fold needs).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { foldUtil, CHILD_PREFIX } from './utilfold.ts';

test('a member row folds under its group as an indented sub-row', () => {
  const out = foldUtil([
    { model: 'Qwen-Active', values: [50], concurrency_limit: 4 },
    { model: 'halogen-qwen38', values: [90], concurrency_limit: 2, group: 'Qwen-Active' },
  ]);
  assert.deepEqual(out, [
    { label: 'Qwen-Active', values: [50] },
    { label: CHILD_PREFIX + 'halogen-qwen38', values: [90], child: true },
  ]);
});

test('the fold NEVER sums: the parent keeps the group’s own figure', () => {
  // The group row is the MAX per-member load (90), the members read 90 and 45.
  // A fold that summed the children into the parent would show 135 — the #165
  // double-count. The parent must stay [90]; the children stay individual.
  const out = foldUtil([
    { model: 'pool', values: [90], concurrency_limit: 4 },
    { model: 'mem-a', values: [90], concurrency_limit: 2, group: 'pool' },
    { model: 'mem-b', values: [45], concurrency_limit: 2, group: 'pool' },
  ]);
  const parent = out.find((s) => s.label === 'pool');
  assert.deepEqual(parent.values, [90]);
  assert.equal(parent.child, undefined);
  assert.deepEqual(out.find((s) => s.label === CHILD_PREFIX + 'mem-a').values, [90]);
  assert.deepEqual(out.find((s) => s.label === CHILD_PREFIX + 'mem-b').values, [45]);
});

test('the group row leads even when its member sorts before it', () => {
  // Server order is by name, so "alpha-mem" can precede "zeta-pool"; the fold
  // still emits the parent first, then its children.
  const out = foldUtil([
    { model: 'alpha-mem', values: [10], concurrency_limit: 1, group: 'zeta-pool' },
    { model: 'zeta-pool', values: [20], concurrency_limit: 4 },
  ]);
  assert.deepEqual(
    out.map((s) => s.label),
    ['zeta-pool', CHILD_PREFIX + 'alpha-mem'],
  );
});

test('multiple members fold under one group, in the order they arrive', () => {
  const out = foldUtil([
    { model: 'pool', values: [90], concurrency_limit: 4 },
    { model: 'mem-a', values: [30], concurrency_limit: 2, group: 'pool' },
    { model: 'mem-b', values: [45], concurrency_limit: 2, group: 'pool' },
  ]);
  assert.deepEqual(
    out.map((s) => s.label),
    ['pool', CHILD_PREFIX + 'mem-a', CHILD_PREFIX + 'mem-b'],
  );
});

test('an orphan member (no group row in the window) stays top-level', () => {
  // The group emitted no row this window (no completed work under its name):
  // the member has no parent to nest under, so it renders as its own row
  // rather than vanishing or inventing a parent.
  const out = foldUtil([
    { model: 'orphan', values: [10], concurrency_limit: 1, group: 'absent-group' },
  ]);
  assert.deepEqual(out, [{ label: 'orphan', values: [10] }]);
});

test('a row whose name IS its group is the pool row, never its own child', () => {
  // The canonical same-name member: the server does not annotate it, but the
  // fold must not nest a row under itself even if one arrives annotated.
  const out = foldUtil([{ model: 'qwen', values: [50], concurrency_limit: 4, group: 'qwen' }]);
  assert.deepEqual(out, [{ label: 'qwen', values: [50] }]);
});

test('standalone rows (no group) pass through untouched', () => {
  const out = foldUtil([
    { model: 'solo-a', values: [10], concurrency_limit: 1 },
    { model: 'solo-b', values: [20], concurrency_limit: 2 },
  ]);
  assert.deepEqual(out, [
    { label: 'solo-a', values: [10] },
    { label: 'solo-b', values: [20] },
  ]);
});

test('empty input folds to empty', () => {
  assert.deepEqual(foldUtil([]), []);
});

// ------------------------------------------------------------- source pins

test('the Dashboard folds through foldUtil, not a raw per-row map', () => {
  const dash = readFileSync(new URL('./pages/Dashboard.tsx', import.meta.url), 'utf8');
  assert.match(dash, /import \{ foldUtil \} from '\.\.\/utilfold';/);
  assert.match(dash, /foldUtil\(data\?\.util \?\? \[\]\)/);
  // The old raw map — one peer series per util row, the #158 bug — is gone.
  assert.doesNotMatch(dash, /\.map\(\(u\) => \(\{ label: u\.model/);
});

test('the LiveUtil payload type carries the group annotation the fold needs', () => {
  const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
  assert.match(api, /export interface LiveUtil \{[^}]*group\?: string/);
});
