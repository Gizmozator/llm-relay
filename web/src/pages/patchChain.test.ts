// Ordering pins for the red-limit column (#245, completing #140): the number
// editor chained its PATCH onto `modeSettled.current` but NEVER re-assigned
// the ref, so two consecutive commits both chained onto the same settled
// promise and ran CONCURRENTLY against fed_red_limit — they could land out of
// order, and a mislanded write misstates a user's borrowing cap until
// corrected. These tests drive the extracted helper (patchChain.ts) under
// node --test (Node ≥ 23.6 strips the types natively); the wiring half —
// that RedLimitCell routes BOTH writers through chainPatch — is pinned in
// Users.test.ts, the same behaviour-plus-source seam keyRows.test.ts uses.
// There is no DOM harness here (see Backends.test.ts for the pattern).
//
// Each test opens with a CONTROL arm that replays the pre-fix shape and
// asserts its broken behaviour, so the pin demonstrably discriminates the
// defect rather than merely failing on a missing module.
import test from 'node:test';
import assert from 'node:assert/strict';
import { chainPatch } from './patchChain.ts';

/** A gate whose settle the test controls — no timers, no sleeps. */
function gate() {
  let settle!: () => void;
  const promise = new Promise<void>((r) => {
    settle = r;
  });
  return { promise, settle };
}

/** Let queued microtasks (and their .then continuations) run. */
const tick = () => new Promise((r) => setTimeout(r, 0));

test('consecutive commits land in commit order, not concurrently', async () => {
  // CONTROL: the pre-fix onCommit body (Users.tsx :578 pre-#245) — chain onto
  // the ref, never re-assign. Both writes are in flight at once.
  const legacy = { current: Promise.resolve() };
  const legacyStarted: number[] = [];
  const lg = [gate(), gate()];
  const lw = (i: number) => async () => {
    legacyStarted.push(i);
    await lg[i].promise;
  };
  void legacy.current.then(lw(0)); // ← the old shape, verbatim
  void legacy.current.then(lw(1));
  await tick();
  assert.deepEqual(
    legacyStarted,
    [0, 1],
    'control: the pre-fix shape fires both commits before either settles',
  );
  lg[0].settle();
  lg[1].settle();

  // THE FIX: every commit extends the chain, so #2 waits for #1's settle —
  // the writes land in the order the admin made them (#140's law).
  const chain = { current: Promise.resolve() };
  const started: number[] = [];
  const gs = [gate(), gate()];
  const w = (i: number) => async () => {
    started.push(i);
    await gs[i].promise;
    return true;
  };
  const c1 = chainPatch(chain, w(0));
  const c2 = chainPatch(chain, w(1));
  await tick();
  assert.deepEqual(started, [0], '#2 must not start while #1 is in flight');
  gs[0].settle();
  assert.equal(await c1, true);
  await tick(); // let the chain's next link run before judging the start order
  assert.deepEqual(started, [0, 1], '#1 settled → #2 fires, in order');
  gs[1].settle();
  assert.equal(await c2, true);
});

test('a rejected write does not stall the queue — and its caller still sees it', async () => {
  // CONTROL: the ticket's literal snippet (ref.current = mine) propagates a
  // rejection into the tail: the next commit's .then(fn) SKIPS fn — a silent
  // permanent stall for every later write. This is the trap the fix must
  // defuse, pinned here so neither policy can regress unnoticed.
  const legacy = { current: Promise.resolve() };
  let ranLegacy = false;
  const bad = legacy.current.then(async () => {
    throw new Error('refused');
  });
  const skipped = bad.then(() => {
    ranLegacy = true;
  });
  skipped.catch(() => {}); // observe the forwarded rejection, else node flags it
  await tick();
  assert.equal(
    ranLegacy,
    false,
    'control: a poisoned chain silently skips the next write — the stall trap',
  );

  // THE POLICY: the chain LINK swallows (the queue stays alive whatever any
  // writer does), while the promise RETURNED to the caller keeps its verdict
  // (the failing commit still reports, so its draft reverts).
  const chain = { current: Promise.resolve() };
  const landed: string[] = [];
  const c1 = chainPatch(chain, async () => {
    landed.push('first');
    throw new Error('refused');
  });
  const c2 = chainPatch(chain, async () => {
    landed.push('second');
    return true;
  });
  await assert.rejects(c1, /refused/, 'the failing commit still reports to its caller');
  assert.equal(await c2, true, 'the queued commit lands anyway — no stall');
  assert.deepEqual(landed, ['first', 'second'], 'and it lands in commit order');
});

test('the verdict reaches the caller untouched — false, rejection, sync throw alike', async () => {
  const chain = { current: Promise.resolve() };
  assert.equal(
    await chainPatch(chain, async () => false),
    false,
    'resolve(false) is the draft-revert signal — the chain must not soften it',
  );
  await assert.rejects(
    chainPatch<boolean>(chain, () => {
      throw new Error('sync');
    }),
    /sync/,
    'a sync throw inside a writer rejects like any other failure',
  );
  assert.equal(
    await chainPatch(chain, async () => true),
    true,
    'neither kind of failure poisons the queue',
  );
});