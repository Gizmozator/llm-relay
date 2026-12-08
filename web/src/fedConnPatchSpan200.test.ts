// Behavioural pins for #200 (sweep 6): the hub-connection row's enable Toggle
// ran its PATCH through `withPending`, but the PATCH ended with a fire-and-forget
// `conns.reload()` — and `useLoad.reload()` is just `setNonce(n => n + 1)`, so it
// returns synchronously, long before the refreshed list lands. The action promise
// resolved and `release()` ran as soon as the PATCH came back, which re-enabled
// the row while it still showed the PRE-PATCH `enabled` value: the next click
// PATCHed off a value the server had already changed, and a re-read that then
// failed left the stale value on screen with the guard already gone. That is the
// one direction #200's own guard comment ("this affordance is what keeps the PATCH
// off a connection the delete already removed") did not actually cover, and it is
// the shape #181 closed for the peer rows and this row's own `removeConn`.
//
// The fix is the same span: await `conns.reloadAsync()` INSIDE the guarded action
// and route a failed re-read through the shared `staleRefresh` helper.
//
// Unlike the source pins this file's siblings are, the runner can actually RUN
// these two closures: `patchConn` and `withPending` touch only injected values
// (`api`, `toast`, `conns`, `staleRefresh`, `connLabel`, `errMsg`, `pendingRef`),
// so their real bodies are brace-matched out of the page, stripped of the two TS
// annotations the runner cannot parse, and executed against a re-read the test
// releases by hand. Nothing here restates the guard: a `patchConn` that goes back
// to fire-and-forget releases the tag while the re-read is still in flight, and
// every test in this file dies.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

/** Let every pending microtask run (the awaits inside the shipped bodies). */
const settle = (): Promise<void> => new Promise((r) => setImmediate(r));

/** A promise the test settles by hand: no timers, no wall clock. */
const gate = (): {
  p: Promise<unknown>;
  resolve: (v?: unknown) => void;
  reject: (e: unknown) => void;
} => {
  let resolve: (v?: unknown) => void = () => {};
  let reject: (e: unknown) => void = () => {};
  const p = new Promise<unknown>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { p, resolve, reject };
};

/**
 * The two annotations the runner cannot parse: the `catch (e: unknown)` clause
 * and the declared parameter lists. Both are erased mechanically, and the check
 * below refuses to run a body that grew a third one — the test says out loud
 * that it is executing the shipped code, not a paraphrase of it.
 */
const strip = (s: string): string =>
  s
    .replace(/catch \((\w+): unknown\)/g, 'catch ($1)')
    .replace('(c: HubConnection, enabled: boolean)', '(c, enabled)')
    .replace('(tag: string, run: () => Promise<void>)', '(tag, run)');

const checkStripped = (name: string, s: string): string => {
  const out = strip(s);
  assert.ok(
    !/:\s*(unknown|HubConnection|boolean|string|void)\b/.test(out),
    `const ${name} grew a TS annotation the extraction does not strip — update this harness`,
  );
  return out;
};

/** One `const NAME = ... => { ... }` declaration, brace-matched out of the page. */
const arrowOf = (name: 'patchConn' | 'withPending'): string => {
  const decl = `const ${name} = `;
  const at = fed.indexOf(decl);
  assert.ok(at > 0, `const ${name} is still a declaration in the page`);
  const open = fed.indexOf('{', at);
  assert.ok(open > at, `const ${name} still has a block body`);
  let depth = 0;
  for (let i = open; i < fed.length; i++) {
    if (fed[i] === '{') depth += 1;
    else if (fed[i] === '}') {
      depth -= 1;
      if (depth === 0) return checkStripped(name, fed.slice(at + decl.length, i + 1));
    }
  }
  return assert.fail(`const ${name} is brace-balanced`) as never;
};

/** The row guard's own expression (`pendingTags.has(…) || pendingTags.has(…)`). */
const guardExpr = (): string => {
  const at = fed.indexOf('const connRowBusy = (id: number) =>');
  assert.ok(at > 0, 'the hub-connection row guard is still there to inspect');
  const arrow = fed.indexOf('=>', at);
  const end = fed.indexOf(';', arrow);
  assert.ok(arrow > at && end > arrow, 'the row guard is still an arrow ending in a semicolon');
  return fed.slice(arrow + 2, end).trim();
};

/** The guard, evaluated over a set of in-flight tags. */
const guardHolds = (pendingTags: Set<string>, id: number): boolean =>
  new Function('pendingTags', 'id', `return (${guardExpr()});`)(pendingTags, id) as boolean;

interface Harness {
  /** The page's real `patchConn`, with its dependencies injected. */
  patchConn: (c: unknown, enabled: boolean) => Promise<void>;
  /** The page's real `withPending`, over the same `pendingRef`. */
  withPending: (tag: string, run: () => Promise<void>) => void;
  /** What the row's controls read: the guard over both conn tags. */
  rowBusy: (id: number) => boolean;
  /** The `pendingTags` state mirror the affordance renders from. */
  mirror: () => string[];
  toasts: Array<[string, string]>;
  stale: string[];
  calls: { patch: number; reloadAsync: number; reload: number };
  patchGate: ReturnType<typeof gate>;
  reloadGate: ReturnType<typeof gate>;
}

const CONN = { id: 7, label: 'lab-a', slug: 'la', hub_url: 'https://relay.example.fi' };

const harness = (): Harness => {
  const pendingRef = { current: new Set<string>() };
  let mirrored: string[] = [];
  const toasts: Array<[string, string]> = [];
  const stale: string[] = [];
  const calls = { patch: 0, reloadAsync: 0, reload: 0 };
  const patchGate = gate();
  const reloadGate = gate();

  const api = {
    patchHubConnection: (id: number, body: unknown) => {
      assert.equal(typeof id, 'number', 'the PATCH is addressed by connection id');
      assert.ok(body && typeof body === 'object', 'the PATCH carries a body');
      calls.patch += 1;
      return patchGate.p;
    },
  };
  const conns = {
    reload: () => {
      calls.reload += 1;
    },
    reloadAsync: () => {
      calls.reloadAsync += 1;
      return reloadGate.p;
    },
  };
  const toast = {
    push: (kind: string, msg: string): void => {
      toasts.push([kind, msg]);
    },
  };
  // The shared helper's contract, pinned behaviourally: it is handed THIS toast
  // handle and a sentence naming what went stale. (Its import is pinned in
  // fedGuardSpan181.test.ts; the module itself pulls React and cannot load here.)
  const staleRefresh = (t: unknown, what: string): void => {
    assert.equal(t, toast, 'staleRefresh is handed the page toast handle');
    stale.push(what);
  };
  const connLabel = (c: { label: string; slug: string }) => c.label || c.slug;
  const errMsg = (e: unknown) => String(e);

  const patchConn = new Function(
    'api',
    'toast',
    'conns',
    'staleRefresh',
    'connLabel',
    'errMsg',
    `return (${arrowOf('patchConn')});`,
  )(api, toast, conns, staleRefresh, connLabel, errMsg) as (
    c: unknown,
    enabled: boolean,
  ) => Promise<void>;

  const withPending = new Function(
    'pendingRef',
    'setPendingTags',
    'toast',
    `return (${arrowOf('withPending')});`,
  )(
    pendingRef,
    (next: Set<string>) => {
      mirrored = [...next];
    },
    toast,
  ) as (tag: string, run: () => Promise<void>) => void;

  return {
    patchConn,
    withPending,
    rowBusy: (id: number) => guardHolds(pendingRef.current, id),
    mirror: () => mirrored,
    toasts,
    stale,
    calls,
    patchGate,
    reloadGate,
  };
};

const toggle = (h: Harness, enabled = true): void => {
  h.withPending(`conn-${(CONN as { id: number }).id}`, () => h.patchConn(CONN, enabled));
};

test('#200 the enable PATCH holds the row guard until the refreshed list lands', async () => {
  const h = harness();
  toggle(h);
  assert.equal(h.calls.patch, 1, 'the PATCH did not start');
  assert.equal(h.rowBusy(7), true, 'the row is not guarded while the PATCH is in flight');

  // The PATCH comes back. The re-read has been asked for and is still running.
  h.patchGate.resolve();
  await settle();
  assert.equal(h.calls.reloadAsync, 1, 'patchConn must re-read through reloadAsync');
  assert.equal(h.calls.reload, 0, 'patchConn still fires the fire-and-forget reload()');
  assert.equal(
    h.rowBusy(7),
    true,
    'the guard released when the PATCH resolved — the row re-enables while it still shows the pre-PATCH value',
  );
  assert.deepEqual(h.mirror(), ['conn-7'], 'the affordance mirror still names the row busy');
  assert.deepEqual(h.toasts, [], 'nothing is toasted while the re-read is in flight');

  // The refreshed list lands: only now may the row be touched again.
  h.reloadGate.resolve();
  await settle();
  assert.equal(h.rowBusy(7), false, 'the guard never released after the refresh landed');
  assert.deepEqual(h.mirror(), [], 'the affordance mirror cleared with the guard');
});

test('#200 a second toggle click inside the window is dropped, not queued', async () => {
  // The reason the span matters rather than being tidiness: while the re-read is
  // in flight the row is still on screen showing the old value, and a click there
  // would PATCH off that stale value. withPending is what refuses it.
  const h = harness();
  toggle(h, true);
  h.patchGate.resolve();
  await settle();
  toggle(h, false);
  assert.equal(h.calls.patch, 1, 'a second PATCH went out off the stale row value');
  h.reloadGate.resolve();
  await settle();
  toggle(h, false);
  assert.equal(h.calls.patch, 2, 'the row stayed locked after its refresh landed');
});

test('#200 a failed re-read is a stale view, not a failed toggle', async () => {
  const h = harness();
  toggle(h);
  h.patchGate.resolve();
  await settle();
  h.reloadGate.reject(new Error('502 bad gateway'));
  await settle();
  assert.deepEqual(
    h.stale,
    ['Hub “lab-a” updated'],
    'a failed re-read goes to the shared staleRefresh helper, naming the connection',
  );
  assert.deepEqual(h.toasts, [], 'a failed re-read does not toast a plain PATCH error');
  assert.equal(h.rowBusy(7), false, 'the guard releases after a failed re-read too');
});

test('#200 a failed PATCH still toasts, and its re-read is still awaited', async () => {
  // A PATCH can fail after the write committed (a 500, a dropped connection). The
  // table has to be re-read before its controls are live again, so the guard
  // still spans the re-read here — but the operator already has the real error,
  // so the stale-refresh sentence is not piled on top of it.
  const h = harness();
  toggle(h);
  h.patchGate.reject(new Error('404 not found'));
  await settle();
  assert.equal(h.calls.reloadAsync, 1, 'the table is not re-read after a failed PATCH');
  assert.equal(h.rowBusy(7), true, 'the guard released before the reconcile landed');
  assert.deepEqual(h.toasts, [['error', 'Error: 404 not found']], 'the PATCH failure is toasted');
  h.reloadGate.resolve();
  await settle();
  assert.equal(h.rowBusy(7), false, 'the guard releases once the reconcile lands');
  assert.deepEqual(h.stale, [], 'a stale re-read after a failed PATCH is not toasted twice');
});

test('#200 the page keeps the awaited-refresh shape it is pinned to', () => {
  // Source-level backstop for the harness above: the awaited handle is the only
  // one the success path may use, and the shared helper is the one from Toast.
  const body = fed.slice(fed.indexOf('const patchConn = '));
  const end = body.indexOf('\n  };');
  assert.ok(end > 0, 'patchConn is still a block-bodied action');
  const patchConn = body.slice(0, end);
  assert.ok(
    patchConn.includes('await conns.reloadAsync()'),
    'patchConn must await the connections re-read',
  );
  assert.match(
    patchConn,
    /staleRefresh\(toast, `Hub “\$\{connLabel\(c\)\}” updated`, e\)/,
    'a failed re-read is routed through the shared helper',
  );
  assert.match(fed, /import \{ useToast, staleRefresh \} from '\.\.\/components\/Toast'/);
});
