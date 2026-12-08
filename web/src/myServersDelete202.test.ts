// Source + behaviour pins for #202, site C: the My backends page's row Delete
// folded the model_count block into its identity and had nothing for the
// round-trip, so `disabled` stayed false while the DELETE ran. ConfirmButton
// disarms on confirm, which left the button fully live for the whole trip:
//
//   arm → confirm (arm clears, request still running, row still listed)
//       → two more clicks re-arm and fire a SECOND DELETE
//       → a 404/409 toast lands on top of the success toast
//
// The fix is the pattern the other pages already keep: a per-row in-flight flag
// wired to BOTH `disabled` and the identity (the #181/#197 shape), the
// `if (in flight) return;` short-circuit Users.tsx has, and the refresh awaited
// inside the guarded action so the flag spans mutation + refresh.
//
// Two seams. The wiring is pinned at source — the runner has no DOM — and the
// identity is EVALUATED under every guard state, so a guard-blind identity fails
// here instead of in production. On top of that, `deleteAction` runs the page's
// REAL `remove` body against stubs, which is the closest this runner gets to
// clicking the button twice: the second confirm must not reach the API.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, isArmed } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const page = src('./pages/MyServers.tsx');

/** A `<ConfirmButton … />` tag addressed by its label. */
const buttonTag = (label: string): string => {
  const at = page.indexOf(`label="${label}"`);
  assert.ok(at > 0, `the page still has a ${label} button`);
  const start = page.lastIndexOf('<ConfirmButton', at);
  const end = page.indexOf('/>', at);
  assert.ok(start > 0 && end > at, `the ${label} button tag is self-contained`);
  return page.slice(start, end);
};

/** One `{...}` attribute of a tag, brace-matched so `${…}` cannot end it early. */
const attr = (tag: string, name: string): string => {
  const at = tag.indexOf(`${name}={`);
  assert.ok(at >= 0, `the button still passes ${name}={…}`);
  let depth = 0;
  for (let i = at + name.length + 1; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + name.length + 2, i);
    }
  }
  return assert.fail(`the ${name} expression is balanced`) as never;
};

/** The TypeScript the extracted bodies still carry, and its JS equivalent. */
const TS_STRIP: [string, string][] = [
  ['(id: number)', '(id)'],
  ['(e: unknown)', '(e)'],
  ['(b: Backend)', '(b)'],
];

/** Strip the annotations and say so loudly when the source outgrows the strip. */
const stripTs = (decl: string, out: string): string => {
  for (const [from, to] of TS_STRIP) out = out.split(from).join(to);
  assert.ok(
    !/:\s*(unknown|number|Backend)\b/.test(out),
    `${decl} is no longer plain JS after stripping its annotations — teach the strip`,
  );
  return out;
};

/** One brace-less arrow function (`const f = (b) => …;`), sliced to its `;`. */
const exprDeclSrc = (decl: string): string => {
  const at = page.indexOf(decl);
  assert.ok(at > 0, `${decl} is still there to inspect`);
  const end = page.indexOf(';', at);
  assert.ok(end > at, `${decl} still ends with a semicolon`);
  return stripTs(decl, page.slice(at, end + 1));
};

/** One block-bodied function's source, brace-matched from its declaration. */
const declSrc = (decl: string): string => {
  const at = page.indexOf(decl);
  assert.ok(at > 0, `${decl} is still there to inspect`);
  let depth = 0;
  let end = -1;
  for (let i = page.indexOf('{', at); i < page.length; i++) {
    if (page[i] === '{') depth += 1;
    else if (page[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > at, `${decl} is balanced`);
  return stripTs(decl, page.slice(at, end + 1));
};

/** A DELETE endpoint that resolves only when the test says so. */
const gated = () => {
  const state = { calls: 0, release: () => {} };
  const pending = new Promise<void>((r) => {
    state.release = r;
  });
  const call = async (): Promise<void> => {
    state.calls += 1;
    await pending;
  };
  return { state, call };
};

/** Let every pending microtask/then run, i.e. let a render happen. */
const settle = (): Promise<void> => new Promise((r) => setImmediate(r));

interface Harness {
  /** One confirm click, compiled against the flag state the last one left. */
  confirm: (id: number) => Promise<void>;
  /** The page's in-flight set, read between clicks. */
  inflight: () => Set<number>;
}

/**
 * The page's real `remove` action, extracted from its source and run against
 * stubs. `deletingIds` is React state, so the harness models the one thing that
 * matters about it: the updater writes the slot immediately and every call is
 * compiled against the current value — which is what a render between two
 * confirms does. Everything else (api, toast, the loaders) is a stub.
 */
const deleteAction = (deps: Record<string, unknown>): Harness => {
  const body = declSrc('const remove = async (id: number) => {');
  let inflight = new Set<number>();
  const setDeletingIds = (fn: (s: Set<number>) => Set<number>): void => {
    inflight = fn(inflight);
  };
  const make = new Function(
    'api',
    'toast',
    'backends',
    'staleRefresh',
    'errMsg',
    'ApiError',
    'deletingIds',
    'setDeletingIds',
    `${body}\nreturn remove;`,
  ) as (...args: unknown[]) => (id: number) => Promise<void>;
  const render = () =>
    make(
      deps.api,
      deps.toast ?? { push: () => {} },
      deps.backends,
      deps.staleRefresh ?? (() => {}),
      (e: unknown) => String(e),
      deps.ApiError ?? class {},
      inflight,
      setDeletingIds,
    );
  return { confirm: (id: number) => render()(id), inflight: () => inflight };
};

/** The page's one "this Delete cannot run" value, evaluated. */
const evalGuard = (deleting: boolean, modelCount: number): string | undefined =>
  new Function(
    'deletingIds',
    'b',
    `${exprDeclSrc('const deleteGuard = (b: Backend) =>')}\nreturn deleteGuard(b);`,
  )(new Set<number>(deleting ? [7] : []), { id: 7, model_count: modelCount }) as string | undefined;

/** The row's identity expression, evaluated with the guard in one state. */
const evalRowIdentity = (guard: string | undefined): string =>
  new Function(
    'confirmKey',
    'deleteGuard',
    'b',
    `return (${attr(buttonTag('Delete'), 'identity')});`,
  )(confirmKey, () => guard, { id: 7 }) as string;

test('#202 MyServers: the row Delete is disabled while its own request is in flight', () => {
  const tag = buttonTag('Delete');
  assert.match(tag, /disabled=\{deleteGuard\(b\) !== undefined\}/);
  assert.match(tag, /identity=\{confirmKey\('delete', deleteGuard\(b\)\)\}/, 'one guard feeds both');
  assert.equal(evalGuard(false, 0), undefined, 'an ordinary delete is allowed');
  assert.equal(evalGuard(true, 0), 'busy', "this row's own DELETE blocks it");
  assert.equal(evalGuard(false, 2), 'blocked', 'and the #35 model_count block survives');
});

test('#202 MyServers: an arm cannot outlive the delete — the identity changes when it lands', () => {
  // Evaluated through the button's OWN identity expression, so a fold that
  // lives only in the helper and never reaches the button dies here too.
  const idle = evalRowIdentity(evalGuard(false, 0));
  const busy = evalRowIdentity(evalGuard(true, 0));
  const blocked = evalRowIdentity(evalGuard(false, 2));
  assert.notEqual(idle, busy, 'an arm made while the row was idle survives its own DELETE landing');
  assert.notEqual(idle, blocked, 'the #197 block fold still holds');
  assert.notEqual(busy, blocked, 'the two reasons stay distinguishable');
  assert.equal(isArmed(armFor(idle), busy), false);
});

test('#202 MyServers: a second confirm cannot fire a second DELETE', async () => {
  const del = gated();
  const h = deleteAction({
    api: { deleteMyBackend: del.call },
    backends: { reload: () => {}, reloadAsync: async () => {} },
  });
  const first = h.confirm(7);
  assert.ok(h.inflight().has(7), 'the flag is held while the DELETE runs');
  const second = h.confirm(7);
  assert.equal(del.state.calls, 1, 'a second DELETE fired while the first was still in flight');
  del.state.release();
  await Promise.all([first, second]);
  assert.equal(del.state.calls, 1);
  assert.equal(h.inflight().has(7), false, 'the flag releases once the delete settles');
});

test('#202 MyServers: the flag spans the refresh, not just the mutation', async () => {
  let releaseRefresh: () => void = () => {};
  const refresh = new Promise<void>((r) => {
    releaseRefresh = r;
  });
  let deleted = false;
  const h = deleteAction({
    api: {
      deleteMyBackend: async () => {
        deleted = true;
      },
    },
    backends: {
      reload: () => {},
      reloadAsync: async () => {
        await refresh;
      },
    },
  });
  const done = h.confirm(7);
  await settle();
  assert.ok(deleted, 'the DELETE has landed');
  assert.ok(
    h.inflight().has(7),
    'the flag released while the list re-read was still in flight — the deleted row is on screen and live again',
  );
  releaseRefresh();
  await done;
  assert.equal(h.inflight().has(7), false, 'the flag releases once the fresh list arrives');
});

test('#202 MyServers: a failed re-read is a stale table, not a failed delete', () => {
  const body = declSrc('const remove = async (id: number) => {');
  assert.ok(body.indexOf('await backends.reloadAsync()') > 0, 'the re-read is awaited inside the guarded action');
  assert.doesNotMatch(body, /backends\.reload\(\)/, 'no fire-and-forget refetch of the list the row lives in');
  assert.match(body, /staleRefresh\(toast, 'Backend removed', e\)/);
  assert.ok(
    body.indexOf("toast.push('success'") > body.indexOf('await backends.reloadAsync()'),
    'the success toast waits for the refresh',
  );
  assert.match(body, /finally \{/, 'the flag is released on every path');
  assert.match(body, /e\.status === 409/, 'the 409 dead-end advice still rides the error path');
});
