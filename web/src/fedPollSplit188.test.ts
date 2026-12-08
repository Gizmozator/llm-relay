// Behavioural pins for #188 (sweep 6): the Federation page polled settings,
// conns, peers and stats as ONE `Promise.allSettled` group, so the hook's single
// in-flight guard stayed set until the SLOWEST leg settled. `stats` is the
// heaviest read in the backend — `FedUserSpend` + `SummarizeUsage` rolled up
// over the window, under the 30 s default request timeout — so while it was
// slow the cheap legs (the online / last-seen / version badges that are the
// whole reason the page polls, #140) were skipped too, and the panel looked
// frozen for up to that window.
//
// The reason given for the coupling when it was written — four independent
// fire-and-forget reloads "landing out of order" — does not hold: every `useLoad`
// has its OWN generation guard (`useLoad.ts` `genRef`), so a late reply from one
// endpoint can never overwrite a fresher reply from another. Cross-resource
// ordering was already safe; the shared guard only bought per-resource pile-up
// protection, which a per-leg guard buys just as well without throttling the
// cheap legs behind the expensive one.
//
// So the page now runs two polls, and this file RUNS them: the real `usePoll`
// body is brace-matched out of `usePoll.ts` and driven by a fake React (slot
// refs, deps-diffed effects, a timer queue, a `document` with visibility
// listeners — the harness `usePoll188.test.ts` uses), and the page's own poll
// statements are brace-matched out of `AdminFederation.tsx` and executed against
// it. Nothing here paraphrases the wiring: a page that puts `stats` back in the
// shared group has the cheap legs go silent behind it, and the first test dies.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
// #210: the page's poll statements now NAME their cadences, so the harness
// below injects the real constants into the executed source — the statements
// run with the shipped values, and a rename at the call site changes what
// actually executes.
import { HEALTH_POLL_MS, FED_STATS_POLL_MS } from './usePoll.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const hookSrc = src('./usePoll.ts');
const fed = src('./pages/AdminFederation.tsx');

/** Let every pending microtask/macrotask run. */
const settle = (): Promise<void> => new Promise((r) => setImmediate(r));

// ── the page's poll statements, as shipped ───────────────────────────────────

/**
 * Every `usePoll(...)` call in the page, verbatim, in source order. They are
 * executed as the body of a function whose parameters are the page's loaders,
 * so the cadences, the `enabled` gate and the group membership are the real ones.
 */
const pollStatements = (): string[] => {
  const needle = 'usePoll(';
  const out: string[] = [];
  let from = 0;
  for (;;) {
    const at = fed.indexOf(needle, from);
    if (at < 0) break;
    let depth = 0;
    let i = at + needle.length - 1;
    for (; i < fed.length; i++) {
      if (fed[i] === '(') depth += 1;
      else if (fed[i] === ')') {
        depth -= 1;
        if (depth === 0) break;
      }
    }
    assert.ok(depth === 0 && i < fed.length, 'every usePoll call is paren-balanced');
    const semi = fed.indexOf(';', i);
    assert.ok(semi > i, 'every usePoll call ends in a semicolon');
    out.push(fed.slice(at, semi + 1));
    from = semi + 1;
  }
  return out;
};

// ── the fake React the real hook runs on ─────────────────────────────────────

const hookBody = (): string => {
  const at = hookSrc.indexOf('export function usePoll(');
  assert.ok(at > 0, 'usePoll is still an exported function in usePoll.ts');
  const open = hookSrc.indexOf('{', hookSrc.indexOf('): void', at));
  assert.ok(open > at, 'usePoll still ends its signature with `): void {`');
  let depth = 0;
  let end = -1;
  for (let i = open; i < hookSrc.length; i++) {
    if (hookSrc[i] === '{') depth += 1;
    else if (hookSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > open, 'usePoll is brace-balanced');
  const body = hookSrc.slice(open + 1, end);
  assert.ok(
    !/:\s*(void|unknown|boolean|number)\b/.test(body),
    "usePoll's body is no longer plain JS — update the extraction",
  );
  return body;
};

interface TimerBox {
  setInterval: (fn: () => void, ms: number) => number;
  clearInterval: (id: number) => void;
  periods: () => number[];
  fire: (ms: number) => void;
}

const timerBox = (): TimerBox => {
  const live = new Map<number, { fn: () => void; ms: number }>();
  let next = 1;
  return {
    setInterval: (fn, ms) => {
      const id = next++;
      live.set(id, { fn, ms });
      return id;
    },
    clearInterval: (id) => {
      live.delete(id);
    },
    periods: () => [...live.values()].map((t) => t.ms).sort((a, b) => a - b),
    fire: (ms) => {
      for (const t of [...live.values()]) if (t.ms === ms) t.fn();
    },
  };
};

interface DocBox {
  readonly hidden: boolean;
  addEventListener: (type: string, fn: () => void) => void;
  removeEventListener: (type: string, fn: () => void) => void;
  show: () => void;
}

const docBox = (hidden = false): DocBox => {
  let h = hidden;
  const listeners: Array<() => void> = [];
  return {
    get hidden() {
      return h;
    },
    addEventListener: (_t, fn) => void listeners.push(fn),
    removeEventListener: (_t, fn) => {
      const i = listeners.indexOf(fn);
      if (i >= 0) listeners.splice(i, 1);
    },
    show: () => {
      h = false;
      for (const fn of [...listeners]) fn();
    },
  };
};

/** One `useLoad` leg: a reloadAsync the test settles by hand, plus a call count. */
interface Leg {
  reloadAsync: () => Promise<void>;
  calls: () => number;
  pending: () => number;
  release: () => void;
  reject: (e: unknown) => void;
}

const leg = (): Leg => {
  let n = 0;
  const q: Array<{ ok: () => void; bad: (e: unknown) => void }> = [];
  return {
    reloadAsync: () =>
      new Promise<void>((res, rej) => {
        n += 1;
        q.push({ ok: res, bad: rej });
      }),
    calls: () => n,
    pending: () => q.length,
    release: () => {
      const d = q.shift();
      if (d) d.ok();
    },
    reject: (e) => {
      const d = q.shift();
      if (d) d.bad(e);
    },
  };
};

interface Page {
  role: string;
  timers: TimerBox;
  doc: DocBox;
  settings: Leg;
  conns: Leg;
  peers: Leg;
  stats: Leg;
  /** Resolve every cheap leg that is in flight (the status-badge reads). */
  releaseCheap: () => void;
  cheapCalls: () => number;
  statsCalls: () => number;
}

/**
 * Mount the page's real poll statements on the real hook: one render, effects
 * reconciled the way React does it, and the four loaders as gated legs.
 */
const mount = (role = 'hub'): Page => {
  const timers = timerBox();
  const doc = docBox();
  const settings = leg();
  const conns = leg();
  const peers = leg();
  const stats = leg();

  const slots: Array<{ current: unknown }> = [];
  const effects: Array<{ fn: () => (() => void) | void; deps?: readonly unknown[]; cleanup: (() => void) | void }> = [];
  let declared: Array<{ fn: () => (() => void) | void; deps?: readonly unknown[] }> = [];
  let cursor = 0;
  const useRef = (init: unknown) => {
    if (cursor >= slots.length) slots.push({ current: init });
    return slots[cursor++];
  };
  const useEffect = (fn: () => (() => void) | void, deps?: readonly unknown[]): void => {
    declared.push({ fn, deps });
  };

  const runHook = new Function(
    'fn',
    'ms',
    'opts',
    'useRef',
    'useEffect',
    'setInterval',
    'clearInterval',
    'document',
    `${hookBody()}\nreturn;`,
  ) as (
    fn: () => unknown,
    ms: number,
    opts: Record<string, unknown>,
    useRef: typeof useRef,
    useEffect: typeof useEffect,
    setInterval: TimerBox['setInterval'],
    clearInterval: TimerBox['clearInterval'],
    document: DocBox,
  ) => void;

  const usePoll = (fn: () => unknown, ms: number, opts: Record<string, unknown> = {}): void =>
    runHook(fn, ms, opts, useRef, useEffect, timers.setInterval, timers.clearInterval, doc);

  const statements = pollStatements();
  assert.ok(statements.length > 0, 'the page has no usePoll call to run');
  const pagePolls = new Function(
    'usePoll',
    'settings',
    'conns',
    'peers',
    'stats',
    'curRole',
    'HEALTH_POLL_MS',
    'FED_STATS_POLL_MS',
    statements.join('\n'),
  ) as (
    usePoll: typeof usePoll,
    settings: Leg,
    conns: Leg,
    peers: Leg,
    stats: Leg,
    curRole: string,
    healthPollMs: number,
    fedStatsPollMs: number,
  ) => void;

  // One render: the statements declare their effects, then React runs them.
  cursor = 0;
  declared = [];
  pagePolls(usePoll, settings, conns, peers, stats, role, HEALTH_POLL_MS, FED_STATS_POLL_MS);
  for (let i = 0; i < declared.length; i++) {
    const next = declared[i];
    const prev = effects[i];
    if (!prev) {
      effects.push({ fn: next.fn, deps: next.deps, cleanup: next.fn() });
      continue;
    }
    const changed =
      next.deps === undefined ||
      prev.deps === undefined ||
      next.deps.length !== prev.deps.length ||
      next.deps.some((d, j) => !Object.is(d, prev.deps[j]));
    if (changed) {
      if (prev.cleanup) prev.cleanup();
      effects[i] = { fn: next.fn, deps: next.deps, cleanup: next.fn() };
    }
  }

  const cheapCalls = () => settings.calls() + conns.calls() + peers.calls();
  return {
    role,
    timers,
    doc,
    settings,
    conns,
    peers,
    stats,
    releaseCheap: () => {
      for (const l of [settings, conns, peers]) while (l.pending() > 0) l.release();
    },
    cheapCalls,
    statsCalls: stats.calls,
  };
};

// ── the behaviour the split exists to buy ────────────────────────────────────

test('#188 a slow stats rollup does not hold the cheap legs', async () => {
  const p = mount();
  assert.deepEqual(p.timers.periods(), [10_000, 60_000], 'the page runs two ticks: cheap and stats');

  p.timers.fire(10_000);
  p.timers.fire(60_000);
  assert.equal(p.cheapCalls(), 3, 'the cheap tick did not refresh settings, conns and peers');
  assert.equal(p.statsCalls(), 1, 'the stats tick did not refresh the ledger');

  // The status reads come back; the 30-day rollup is still grinding.
  p.releaseCheap();
  await settle();
  assert.equal(p.stats.pending(), 1, 'stats was expected to still be in flight');

  p.timers.fire(10_000);
  assert.equal(
    p.settings.calls(),
    2,
    'the settings leg was skipped because the stats aggregate is still running — the badges freeze behind it',
  );
  assert.equal(p.conns.calls(), 2, 'the connection list froze behind the slow aggregate');
  assert.equal(p.peers.calls(), 2, 'the peer list froze behind the slow aggregate');
  assert.equal(p.statsCalls(), 1, 'stats rode the cheap tick after all');

  // …and the stats tick keeps its own cadence once its reply lands.
  p.stats.release();
  await settle();
  p.timers.fire(60_000);
  assert.equal(p.statsCalls(), 2, 'the stats tick never came back after its slow reply');
});

test('#188 each tick still refuses to pile up behind its own slow reply', async () => {
  // The one thing the shared guard actually bought, per group now: a slow reply
  // must not let ticks stack on the SAME resource (out-of-order landings).
  const p = mount();
  p.timers.fire(10_000);
  p.timers.fire(10_000);
  assert.equal(p.cheapCalls(), 3, 'cheap ticks piled up while their own reply was in flight');
  p.timers.fire(60_000);
  p.timers.fire(60_000);
  assert.equal(p.statsCalls(), 1, 'stats ticks piled up on the aggregate');
  p.releaseCheap();
  p.stats.release();
  await settle();
  p.timers.fire(10_000);
  p.timers.fire(60_000);
  assert.equal(p.cheapCalls(), 6, 'the cheap guard never released');
  assert.equal(p.statsCalls(), 2, 'the stats guard never released');
});

test('#188 a standalone still polls nothing — both ticks are gated', () => {
  // The gate cannot be left on one of the two polls: the stats tick would keep
  // firing a 30-day aggregate at a box that has no federation to measure.
  const p = mount('standalone');
  assert.deepEqual(p.timers.periods(), [], 'a standalone armed a poll');
  p.timers.fire(10_000);
  p.timers.fire(60_000);
  p.doc.show();
  assert.equal(p.cheapCalls(), 0, 'a standalone fetched the cheap group');
  assert.equal(p.statsCalls(), 0, 'a standalone fetched the federation aggregate');
});

test('#188 a tab focus refreshes both groups at once', async () => {
  // The honest cost of the split: a focus is two ticks instead of one — the same
  // four requests, in two groups. Nothing may be LOST to the split.
  const p = mount();
  p.doc.show();
  assert.equal(p.cheapCalls(), 3);
  assert.equal(p.statsCalls(), 1);
});

test('#188 one failing cheap endpoint neither cuts the tick short nor escapes', async () => {
  const seen: unknown[] = [];
  const onRejection = (reason: unknown): void => void seen.push(reason);
  process.on('unhandledRejection', onRejection);
  try {
    const p = mount();
    p.timers.fire(10_000);
    assert.equal(p.peers.pending(), 1, 'allSettled must start every leg, not stop at the first');
    p.conns.reject(new Error('500 internal'));
    p.settings.release();
    p.peers.release();
    await settle();
    assert.equal(p.conns.calls(), 1);
    p.timers.fire(10_000);
    assert.equal(p.cheapCalls(), 6, 'a rejected leg wedged the cheap guard and stopped the poll');
    await settle();
    assert.deepEqual(seen, [], 'a rejected leg escaped the tick as an unhandled rejection');
  } finally {
    process.off('unhandledRejection', onRejection);
  }
});

// ── the wiring, pinned at source ─────────────────────────────────────────────

test('#188 the cheap group is settings + conns + peers, and stats is on its own', () => {
  const calls = pollStatements();
  assert.equal(calls.length, 2, 'the page runs two tick groups');
  const cheap = calls.find((c) => c.includes('Promise.allSettled'));
  assert.ok(cheap, 'the cheap group is still one allSettled batch');
  assert.ok(!cheap.includes('stats.'), 'stats is back in the shared group — the cheap legs freeze behind it');
  for (const r of ['settings', 'conns', 'peers']) {
    assert.ok(cheap.includes(`${r}.reloadAsync()`), `the cheap group no longer refreshes ${r}`);
  }
  const statsPoll = calls.find((c) => !c.includes('Promise.allSettled'));
  assert.ok(statsPoll, 'the stats tick is its own poll');
  assert.match(statsPoll, /stats\.reloadAsync\(\)/);
});

test('#188 both ticks are gated on the role, and the cadences are the shipped ones', () => {
  const calls = pollStatements();
  for (const c of calls) {
    assert.match(c, /enabled: curRole !== 'standalone'/, 'a tick group lost its role gate');
  }
  // #210: the cadences are NAMED, and the pin reads the period SLOT rather
  // than matching digits anywhere in the file — `fed.includes('10_000')`
  // passed a page that hand-copied the number locally while still importing
  // the constant for someone else. Slot-parsing (the shape #206 settled on)
  // is what makes a regression here die.
  const periods = calls.map((c) => periodSlot(c));
  assert.deepEqual(
    [...periods].sort(),
    ['FED_STATS_POLL_MS', 'HEALTH_POLL_MS'],
    `the page no longer polls at the named cadences; found ${JSON.stringify(periods)}`,
  );
});

/** The period argument of one `usePoll(...)` statement: strip the call
 *  wrapper, split on top-level commas (a nested call's commas belong to the
 *  call), take slot 1. */
function periodSlot(statement: string): string {
  const args = statement.replace(/^usePoll\(/, '').replace(/;$/, '');
  const out: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < args.length; i++) {
    const c = args[i];
    if (c === '(' || c === '[' || c === '{') depth += 1;
    else if (c === ')' || c === ']' || c === '}') depth -= 1;
    else if (c === ',' && depth === 0) {
      out.push(args.slice(start, i).trim());
      start = i + 1;
    }
  }
  out.push(args.slice(start).trim());
  return out[1] ?? '';
}

test('#188 the comment tells the real reason the legs are separated', () => {
  // The old comment sold the coupling as deliberate ("land out of order"). That
  // justification was wrong, so the page must not still be repeating it: what
  // belongs there is why the split is SAFE (each useLoad has its own generation
  // guard) and what each cadence is for.
  assert.doesNotMatch(fed, /out of order/, 'the page still repeats the disproved justification');
  const at = fed.indexOf('usePoll(');
  assert.ok(at > 0);
  const lines = fed.slice(0, at).split('\n');
  const block: string[] = [];
  for (let i = lines.length - 2; i >= 0; i--) {
    const line = lines[i].trim();
    if (!line.startsWith('//')) break;
    block.unshift(line);
  }
  const comment = block.join('\n');
  assert.ok(comment.length > 200, 'the polls lost their comment');
  assert.match(comment, /generation|genRef/i, 'the comment must say why separating the legs is safe');
  assert.match(comment, /rollup|aggregate/, 'and name what makes the stats leg the heavy one');
});
