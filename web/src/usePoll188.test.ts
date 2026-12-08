// Behaviour + wiring pins for #188: the polling that five pages hand-rolled
// (and the Keys page never had) now lives in one hook, `usePoll`.
//
// The runner has no DOM and cannot import a .tsx page, so this file does what
// fedArmGuard181.test.ts does for ConfirmButton: it reads the REAL source of
// the hook, pulls out the function body, and runs it through `new Function`
// with injected fakes for the four things it touches — `useRef`/`useEffect`
// (a slot-and-deps model of React), `setInterval`/`clearInterval`, and
// `document` with its `visibilitychange` listeners. Nothing here restates the
// scheduling logic: a hook that drops a check dies in the behaviour tests, and
// a page that stops calling the hook dies in the source pins at the bottom.
//
// The behaviours under test are the three the ticket names — skip while hidden,
// tick the instant the tab is un-hidden, skip while a load is in flight — plus
// the three the five call sites forced on the design: `enabled` (a hook cannot
// be called conditionally, and AdminFederation has nothing to poll while
// standalone), a reactive `ms` (MyServers slows to 60 s while disabled), and
// `immediate` defaulting to OFF (every other page's poll is a `useLoad` reload,
// and useLoad already loaded on mount — an immediate tick there is a second
// request for the same rows).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const hookSrc = src('./usePoll.ts');

/** The pages that poll, and the ones that must not hand-roll a timer again. */
const PAGES = [
  './pages/Dashboard.tsx',
  './pages/AdminModels.tsx',
  './pages/Backends.tsx',
  './pages/Models.tsx',
  './pages/MyServers.tsx',
  './pages/AdminFederation.tsx',
  './pages/Keys.tsx',
];

/**
 * The body of `usePoll`, brace-matched out of the source. It is deliberately
 * plain JS (no annotations inside), so the only thing between the file and the
 * harness is the slice itself — a hook that grows a type annotation in its body
 * has to teach `strip` below, which is the point: the test says out loud that
 * it is running the shipped code.
 */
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
    'usePoll body is no longer plain JS — update the extraction',
  );
  return body;
};

/** A timer queue you can fire by hand: no wall clock, no fake-timer library. */
interface TimerBox {
  setInterval: (fn: () => void, ms: number) => number;
  clearInterval: (id: number) => void;
  /** The period of every live timer — a re-arm must leave exactly one. */
  periods: () => number[];
  /** How many timers were ever armed: a re-arm on every render shows up here,
   *  which is the only way to see the bug a wall-clock-free harness cannot
   *  (an interval that is cleared before its period elapses never fires). */
  arms: () => number;
  /** Fire every live timer whose period is `ms`. */
  fire: (ms: number) => void;
  fireAll: () => void;
}

const timerBox = (): TimerBox => {
  const live = new Map<number, { fn: () => void; ms: number }>();
  let next = 1;
  let armed = 0;
  return {
    setInterval: (fn: () => void, ms: number) => {
      const id = next++;
      armed += 1;
      live.set(id, { fn, ms });
      return id;
    },
    clearInterval: (id: number) => {
      live.delete(id);
    },
    periods: () => [...live.values()].map((t) => t.ms).sort((a, b) => a - b),
    arms: () => armed,
    fire: (ms: number) => {
      for (const t of [...live.values()]) if (t.ms === ms) t.fn();
    },
    fireAll: () => {
      for (const t of [...live.values()]) t.fn();
    },
  };
};

/** `document` as the hook sees it: a hidden flag and visibility listeners. */
interface DocBox {
  readonly hidden: boolean;
  addEventListener: (type: string, fn: () => void) => void;
  removeEventListener: (type: string, fn: () => void) => void;
  listeners: () => number;
  hide: () => void;
  /** Becomes visible AND fires the listeners, like a browser alt-tab. */
  show: () => void;
  /** Fires the listeners without unhiding (a hide event must not tick). */
  fire: () => void;
}

const docBox = (hidden = false): DocBox => {
  let h = hidden;
  const listeners: Array<() => void> = [];
  return {
    get hidden() {
      return h;
    },
    addEventListener: (_type: string, fn: () => void) => {
      listeners.push(fn);
    },
    removeEventListener: (_type: string, fn: () => void) => {
      const i = listeners.indexOf(fn);
      if (i >= 0) listeners.splice(i, 1);
    },
    listeners: () => listeners.length,
    hide: () => {
      h = true;
    },
    show: () => {
      h = false;
      for (const fn of [...listeners]) fn();
    },
    fire: () => {
      for (const fn of [...listeners]) fn();
    },
  };
};

interface Effect {
  fn: () => (() => void) | void;
  deps: readonly unknown[] | undefined;
  cleanup: (() => void) | void;
}

interface Fibre {
  /** One render of the hook; effects are reconciled the way React does it. */
  render: (fn: () => unknown, ms: number, opts?: Record<string, unknown>) => void;
  /** Unmount: every live effect's cleanup, once. */
  unmount: () => void;
  timers: TimerBox;
  doc: DocBox;
}

/**
 * Mount the real hook body against fake React. `useRef` is a slot list (the
 * same object comes back at the same position on every render), `useEffect`
 * records its function and deps and runs it only when the deps change — which
 * is what makes the two scheduling traps visible: an effect that depended on
 * `fn` re-runs every render, and one that ignored `ms` never re-arms.
 */
const mount = (doc = docBox()): Fibre => {
  const timers = timerBox();
  const slots: Array<{ current: unknown }> = [];
  const effects: Effect[] = [];
  let declared: Array<{ fn: () => (() => void) | void; deps?: readonly unknown[] }> = [];
  let cursor = 0;

  const useRef = (init: unknown) => {
    if (cursor >= slots.length) slots.push({ current: init });
    return slots[cursor++];
  };
  const useEffect = (fn: () => (() => void) | void, deps?: readonly unknown[]): void => {
    declared.push({ fn, deps });
  };

  let run: (
    fn: () => unknown,
    ms: number,
    opts: Record<string, unknown>,
    useRef: typeof useRef,
    useEffect: typeof useEffect,
    setInterval: TimerBox['setInterval'],
    clearInterval: TimerBox['clearInterval'],
    document: DocBox,
  ) => void;
  try {
    run = new Function(
      'fn',
      'ms',
      'opts',
      'useRef',
      'useEffect',
      'setInterval',
      'clearInterval',
      'document',
      `${hookBody()}\nreturn;`,
    ) as typeof run;
  } catch (e) {
    return assert.fail(`usePoll's body is not plain JS any more: ${String(e)}`) as never;
  }

  const render = (fn: () => unknown, ms: number, opts: Record<string, unknown> = {}): void => {
    cursor = 0;
    declared = [];
    run(fn, ms, opts, useRef, useEffect, timers.setInterval, timers.clearInterval, doc);
    for (let i = 0; i < declared.length; i++) {
      const next = declared[i];
      const prev = effects[i];
      if (!prev) {
        effects[i] = { fn: next.fn, deps: next.deps, cleanup: next.fn() };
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
  };

  return {
    render,
    unmount: () => {
      for (const e of effects) if (e.cleanup) e.cleanup();
      effects.length = 0;
    },
    timers,
    doc,
  };
};

/** Let every pending microtask/macrotask run. */
const settle = (): Promise<void> => new Promise((r) => setImmediate(r));

/** A poll function that counts its calls. */
const counter = (): { fn: () => void; calls: () => number } => {
  let n = 0;
  return { fn: () => void (n += 1), calls: () => n };
};

/** A poll function returning a promise the test releases by hand. */
const gated = (): { fn: () => Promise<void>; calls: () => number; release: () => void } => {
  let n = 0;
  const releases: Array<() => void> = [];
  return {
    fn: () => {
      n += 1;
      return new Promise<void>((r) => releases.push(r));
    },
    calls: () => n,
    release: () => {
      for (const r of releases.splice(0)) r();
    },
  };
};

// ── the three behaviours the ticket names ────────────────────────────────────

test('#188 a hidden tab never ticks — the interval fires and nothing is requested', () => {
  const h = mount(docBox(true));
  const poll = counter();
  h.render(poll.fn, 10_000);
  assert.equal(h.timers.periods().length, 1, 'the poll is armed');
  for (let i = 0; i < 5; i++) h.timers.fireAll();
  assert.equal(poll.calls(), 0, 'a backgrounded tab fired a request');
});

test('#188 un-hiding fires exactly one tick at once, without waiting for the interval', async () => {
  const h = mount(docBox(true));
  const poll = counter();
  h.render(poll.fn, 10_000);
  h.timers.fireAll();
  assert.equal(poll.calls(), 0);
  h.doc.show();
  assert.equal(poll.calls(), 1, 'the tab came back and nothing was fetched');
  assert.equal(h.timers.periods().length, 1, 'the focus must not stack a second timer');
  await settle();
  h.doc.show();
  assert.equal(poll.calls(), 2, 'every later focus ticks again — the page is not one-shot');
  await settle();
  h.doc.hide();
  h.doc.fire();
  assert.equal(poll.calls(), 2, 'a visibilitychange that leaves the tab hidden must not tick');
});

test('#188 a tick while a load is in flight is skipped, and the guard releases after it', async () => {
  const h = mount();
  const poll = gated();
  h.render(poll.fn, 10_000);
  h.timers.fireAll();
  assert.equal(poll.calls(), 1, 'the first tick runs');
  h.timers.fireAll();
  h.timers.fireAll();
  assert.equal(poll.calls(), 1, 'ticks piled up while the reply was still on its way');
  poll.release();
  await settle();
  h.timers.fireAll();
  assert.equal(poll.calls(), 2, 'the guard never released — the poll stopped forever');
});

// ── the options the five call sites forced on the design ─────────────────────

test('#188 no tick on mount by default: useLoad already loaded, a second one is a bug', () => {
  const h = mount();
  const poll = counter();
  h.render(poll.fn, 10_000);
  assert.equal(poll.calls(), 0, 'the hook fired a request on mount — every useLoad page now asks twice');
  assert.equal(h.timers.periods()[0], 10_000, 'but the interval is armed');
});

test('#188 immediate: true ticks once when the poll is armed (Dashboard, whose poll is its loader)', () => {
  const h = mount();
  const poll = counter();
  h.render(poll.fn, 5_000, { immediate: true });
  assert.equal(poll.calls(), 1, 'Dashboard would show nothing until the first interval tick');
  assert.equal(h.timers.periods()[0], 5_000);
});

test('#188 enabled: false arms nothing — no interval, no listener, no focus tick', () => {
  const h = mount();
  const poll = counter();
  h.render(poll.fn, 10_000, { enabled: false });
  assert.deepEqual(h.timers.periods(), [], 'a disabled poll still armed a timer');
  assert.equal(h.doc.listeners(), 0, 'a disabled poll still listens for visibilitychange');
  h.timers.fireAll();
  h.doc.show();
  h.doc.fire();
  assert.equal(poll.calls(), 0, 'a standalone page fired a federation request on a tab focus');
});

test('#188 flipping enabled off stops the poll; flipping it back on re-arms it', () => {
  const h = mount();
  const poll = counter();
  h.render(poll.fn, 10_000, { enabled: true });
  h.timers.fireAll();
  assert.equal(poll.calls(), 1);
  h.render(poll.fn, 10_000, { enabled: false });
  assert.deepEqual(h.timers.periods(), [], 'the timer survived the role going standalone');
  assert.equal(h.doc.listeners(), 0, 'the listener survived the role going standalone');
  h.doc.show();
  assert.equal(poll.calls(), 1, 'a focus after the poll was disabled still ticked');
  h.render(poll.fn, 10_000, { enabled: true });
  assert.deepEqual(h.timers.periods(), [10_000], 'the poll did not come back when the role did');
  h.timers.fireAll();
  assert.equal(poll.calls(), 2);
});

test('#188 a changed ms re-arms at the new period and the old one is gone (MyServers 60 s)', () => {
  const h = mount();
  const poll = counter();
  h.render(poll.fn, 10_000);
  h.render(poll.fn, 60_000);
  assert.deepEqual(h.timers.periods(), [60_000], 'the old 10 s timer kept running beside the new one');
  assert.equal(h.timers.arms(), 2, 'the period change must re-arm exactly once, not on every render');
  h.timers.fire(10_000);
  assert.equal(poll.calls(), 0, 'the disabled-surface cadence never took effect');
  h.timers.fire(60_000);
  assert.equal(poll.calls(), 1);
});

test('#188 a new fn does not re-arm the timer, but the next tick runs the new one', () => {
  // The trap that makes a naive hook silent: pages pass a fresh arrow every
  // render, so an effect that depends on fn re-arms constantly and the
  // interval is cleared before it ever reaches its period. `arms()` is what
  // makes that visible without a wall clock: one arm for one poll, however
  // many renders the page puts between ticks.
  const h = mount();
  const first = counter();
  const second = counter();
  h.render(first.fn, 10_000);
  assert.deepEqual(h.timers.periods(), [10_000]);
  for (let i = 0; i < 4; i++) h.render(second.fn, 10_000);
  assert.equal(h.timers.arms(), 1, 'a re-render re-armed the timer — it would never fire');
  assert.deepEqual(h.timers.periods(), [10_000], 'a re-render left more than one timer live');
  h.timers.fireAll();
  assert.equal(first.calls(), 0, 'the tick still runs the stale closure');
  assert.equal(second.calls(), 1, 'the tick did not pick up the newest closure');
});

// ── the failure paths a poll can take ────────────────────────────────────────

test('#188 a rejected poll is swallowed: no unhandled rejection, and the guard releases', async () => {
  const seen: unknown[] = [];
  const onRejection = (reason: unknown): void => void seen.push(reason);
  process.on('unhandledRejection', onRejection);
  try {
    const h = mount();
    let n = 0;
    h.render(() => {
      n += 1;
      return Promise.reject(new Error('backend down'));
    }, 10_000);
    h.timers.fireAll();
    await settle();
    assert.equal(n, 1);
    h.timers.fireAll();
    await settle();
    assert.equal(n, 2, 'a failed poll wedged the in-flight guard and stopped polling');
    await settle();
    assert.deepEqual(seen, [], 'a rejected poll surfaced as an unhandled rejection');
  } finally {
    process.off('unhandledRejection', onRejection);
  }
});

test('#188 a synchronous throw from fn does not wedge the in-flight guard', () => {
  const h = mount();
  let n = 0;
  h.render(() => {
    n += 1;
    throw new Error('bad accessor');
  }, 10_000);
  h.timers.fireAll();
  h.timers.fireAll();
  assert.equal(n, 2, 'a throw left inflight set and the page stopped polling forever');
});

test('#188 cleanup clears the interval, removes the listener, and refuses late ticks', async () => {
  const h = mount();
  const poll = gated();
  h.render(poll.fn, 10_000);
  h.timers.fireAll();
  assert.equal(poll.calls(), 1);
  h.unmount();
  assert.deepEqual(h.timers.periods(), [], 'the interval survived unmount');
  assert.equal(h.doc.listeners(), 0, 'the visibilitychange listener survived unmount');
  h.doc.show();
  h.timers.fireAll();
  assert.equal(poll.calls(), 1, 'a tick fired after unmount');
  poll.release();
  await settle();
  assert.equal(poll.calls(), 1, 'a reply landing after unmount restarted the poll');
});

// ── the call sites ───────────────────────────────────────────────────────────

test('#188 every page drives its polling through usePoll — no hand-rolled interval anywhere', () => {
  const dir = new URL('./pages/', import.meta.url);
  const all = readdirSync(dir).filter((f) => f.endsWith('.tsx'));
  for (const f of all) {
    const body = readFileSync(new URL(f, dir), 'utf8');
    assert.ok(!/setInterval/.test(body), `pages/${f} still hand-rolls a timer`);
    assert.ok(!/document\.hidden/.test(body), `pages/${f} still hand-rolls a visibility check`);
  }
  for (const f of PAGES) {
    assert.match(src(f), /usePoll\(/, `${f} does not use the shared poll hook`);
    assert.match(src(f), /from '\.\.\/usePoll'/, `${f} must import the shared hook`);
  }
});

test('#188 a useLoad page polls with reloadAsync so the in-flight guard has something to hold', () => {
  // `reload()` is `setNonce(n => n + 1)`: it returns synchronously, so the
  // guard would be set and released inside one tick and pile-up prevention
  // would be a no-op. The poll must hand the hook a promise.
  for (const f of [
    './pages/AdminModels.tsx',
    './pages/Backends.tsx',
    './pages/Models.tsx',
    './pages/MyServers.tsx',
  ]) {
    assert.match(src(f), /usePoll\(\(\) => \w+\.reloadAsync\(\)/, `${f} polls fire-and-forget`);
  }
  // The group polls wait for the whole group, so the guard spans every request
  // in the tick — and allSettled (not all) so one failure cannot cut the tick
  // short while the other three are still running.
  for (const f of ['./pages/AdminFederation.tsx', './pages/Keys.tsx']) {
    assert.match(src(f), /usePoll\(\s*\(\)\s*=>\s*Promise\.allSettled\(/, `${f} must poll its group as one`);
  }
  // One hook per tick GROUP — not one per page. AdminFederation split its
  // expensive stats leg onto a slower tick of its own (#188 sweep) so a slow
  // aggregate cannot hold the cheap status badges behind it (that split and its
  // cadences are pinned by fedPollSplit188.test.ts, which RUNS both polls);
  // Keys has one group and must not grow a second one.
  assert.equal(
    (src('./pages/Keys.tsx').match(/usePoll\(/g) ?? []).length,
    1,
    'Keys must keep ONE hook for its one tick group',
  );
  assert.equal(
    (src('./pages/AdminFederation.tsx').match(/usePoll\(/g) ?? []).length,
    2,
    'AdminFederation runs exactly two tick groups: the cheap one and the stats one',
  );
});

test('#188 only Dashboard ticks on mount; the useLoad pages must not ask twice', () => {
  assert.match(src('./pages/Dashboard.tsx'), /usePoll\(load, POLL_MS, \{ immediate: true \}\)/);
  for (const f of PAGES.filter((p) => p !== './pages/Dashboard.tsx')) {
    assert.ok(
      !/immediate:\s*true/.test(src(f)),
      `${f} asks for an immediate tick on top of useLoad's mount load`,
    );
  }
});

test('#188 AdminFederation gates every tick on the role — standalone polls nothing', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // Two tick groups since the #188 sweep (cheap + stats); BOTH must carry the
  // gate, or a standalone keeps polling one of them — and the stats one is the
  // request nobody wants from a box with no federation to measure.
  assert.equal(
    (fed.match(/enabled: curRole !== 'standalone'/g) ?? []).length,
    2,
    'every tick group on this page is gated on the role',
  );
  for (const r of ['settings', 'conns', 'peers', 'stats']) {
    assert.ok(fed.includes(`${r}.reloadAsync()`), `the polls no longer refresh ${r}`);
  }
});

test('#188 MyServers keeps its variable cadence and its recovery path', () => {
  const mine = src('./pages/MyServers.tsx');
  assert.match(mine, /usePoll\(\(\) => backends\.reloadAsync\(\), disabled \? 60_000 : HEALTH_POLL_MS\)/);
  // #140: slowing down while disabled is fine, stopping is not — the loader's
  // setDisabled(false) needs a poll to fire or the disabled view is a dead end.
  assert.ok(!/enabled: !disabled/.test(mine), 'the poll was gated off while disabled: dead end again');
});

test('#188 the Keys page polls the two live tables it renders and nothing else', () => {
  const keys = src('./pages/Keys.tsx');
  const at = keys.indexOf('Promise.allSettled([');
  assert.ok(at > 0, 'the Keys poll is one allSettled group');
  const group = keys.slice(at, keys.indexOf('])', at));
  assert.ok(group.includes('keys.reloadAsync()'), 'the key list must refresh: Last used is the point');
  assert.ok(group.includes('peers.reloadAsync()'), 'server tokens must refresh: Last seen is the point');
  // The page's other two loads are static for its lifetime (currency, role);
  // polling them would be load the page never displays.
  assert.ok(!group.includes('info.'), 'the poll fires a request the page does not display');
  assert.ok(!group.includes('fedRole.'), 'the poll fires a request the page does not display');
  // The token table is not on screen for a standalone with no tokens, so the
  // poll must not fetch it there either.
  assert.match(keys, /showServers \? \[peers\.reloadAsync\(\)\] : \[\]/);
});
