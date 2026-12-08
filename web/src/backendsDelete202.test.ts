// Source + behaviour pins for #202, site B: the admin Backends page's model
// drawer folded the rotation lock into its Delete identity and had nothing for
// the round-trip, so `disabled` stayed false while the DELETE ran.
// ConfirmButton disarms on confirm, which left the button fully live for the
// whole trip:
//
//   arm → confirm (arm clears, request still running, row still listed)
//       → two more clicks re-arm and fire a SECOND DELETE
//       → a 404 toast lands on top of the success toast
//
// …and worse here than on a keyed table row: the drawer is unkeyed and
// re-pointable, so the second DELETE can also be aimed at another backend.
//
// The fix is the pattern the other pages already keep: a per-row in-flight flag
// wired to BOTH `disabled` and the identity (the #181/#197 shape), the
// `if (in flight) return;` short-circuit Users.tsx has, and the refresh awaited
// inside the guarded action so the flag spans mutation + refresh.
//
// Two seams. The wiring is pinned at source — the runner has no DOM — and the
// identity is EVALUATED under both flag states, so a guard-blind identity fails
// here instead of in production. On top of that, `deleteAction` runs the page's
// REAL `remove` body against stubs, which is the closest this runner gets to
// clicking the button twice: the second confirm must not reach the API.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, isArmed } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const page = src('./pages/Backends.tsx');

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
];

/** One function's source, brace-matched from its declaration. */
const declSrc = (decl: string, strip: [string, string][] = []): string => {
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
  let out = page.slice(at, end + 1);
  for (const [from, to] of strip) out = out.split(from).join(to);
  assert.ok(
    !/:\s*(unknown|number|Backend)\b/.test(out),
    `${decl} is no longer plain JS after stripping its annotations — teach the strip`,
  );
  return out;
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
  const body = declSrc('const remove = async (id: number) => {', TS_STRIP);
  let inflight = new Set<number>();
  const setDeletingIds = (fn: (s: Set<number>) => Set<number>): void => {
    inflight = fn(inflight);
  };
  const make = new Function(
    'api',
    'toast',
    'backends',
    'models',
    'staleRefresh',
    'errMsg',
    'deletingIds',
    'setDeletingIds',
    `${body}\nreturn remove;`,
  ) as (...args: unknown[]) => (id: number) => Promise<void>;
  const render = () =>
    make(
      deps.api,
      deps.toast ?? { push: () => {} },
      deps.backends,
      deps.models,
      deps.staleRefresh ?? (() => {}),
      (e: unknown) => String(e),
      inflight,
      setDeletingIds,
    );
  return { confirm: (id: number) => render()(id), inflight: () => inflight };
};

/** The drawer's one "this Delete cannot run" value, evaluated. */
const blockedExpr = (): string => {
  const at = page.indexOf('const deleteBlocked = ');
  assert.ok(at > 0, 'the drawer still derives one delete-blocked value');
  const end = page.indexOf(';', at);
  assert.ok(end > at, 'the delete-blocked value ends with a semicolon');
  return page.slice(at + 'const deleteBlocked = '.length, end);
};
const evalBlocked = (tokenPending: boolean, deleting: boolean): boolean =>
  new Function('tokenPending', 'deleting', `return (${blockedExpr()});`)(tokenPending, deleting) as boolean;

/** The drawer's identity, evaluated with the block in one state. */
const evalDrawerIdentity = (blocked: boolean, id = 7): string =>
  new Function(
    'confirmKey',
    'deleteBlocked',
    'b',
    `return (${attr(buttonTag('Delete backend'), 'identity')});`,
  )(confirmKey, blocked, { id }) as string;

test('#202 Backends: the drawer Delete is disabled while its own request is in flight', () => {
  // The fold is one value read by both halves of the fix, so the token lock and
  // the in-flight flag cannot drift apart between the click gate and the arm.
  assert.match(buttonTag('Delete backend'), /disabled=\{deleteBlocked\}/);
  assert.match(
    buttonTag('Delete backend'),
    /identity=\{confirmKey\('delete', deleteBlocked \? `\$\{b\.id\}-busy` : b\.id\)\}/,
  );
  assert.equal(evalBlocked(false, true), true, 'the in-flight flag blocks the delete');
  assert.equal(evalBlocked(true, false), true, 'the #55 token lock still blocks it');
  assert.equal(evalBlocked(false, false), false, 'and neither one blocks an ordinary delete');
});

test('#202 Backends: an arm cannot outlive the delete — the identity changes when it lands', () => {
  const idle = evalDrawerIdentity(false);
  const busy = evalDrawerIdentity(true);
  assert.notEqual(idle, busy, `identity ${idle} in both states — an arm made before the delete landed survives it`);
  assert.equal(isArmed(armFor(idle), busy), false);
  assert.equal(isArmed(armFor(busy), idle), false);
  // The id stays in the identity: the drawer is unkeyed and re-pointable, so an
  // arm made for one backend must not fit the next one's Delete (#197).
  assert.notEqual(
    evalDrawerIdentity(false, 7),
    evalDrawerIdentity(false, 8),
    'the drawer can be re-pointed at another backend while an arm is live',
  );
});

test('#202 Backends: the flag is threaded from the page to the row it belongs to', () => {
  assert.match(page, /const \[deletingIds, setDeletingIds\] = useState<Set<number>>\(new Set\(\)\);/);
  assert.match(
    page,
    /deleting=\{deletingIds\.has\(drawerBackend\.id\)\}/,
    'the drawer is told about ITS OWN row, not about any delete on the page',
  );
  assert.match(page, /deleting: boolean;/, 'the drawer declares the prop');
});

test('#202 Backends: a second confirm cannot fire a second DELETE', async () => {
  const del = gated();
  const h = deleteAction({
    api: { deleteBackend: del.call },
    backends: { reload: () => {}, reloadAsync: async () => {} },
    models: { reload: () => {} },
  });
  const first = h.confirm(7);
  assert.ok(h.inflight().has(7), 'the flag is held while the DELETE runs');
  const second = h.confirm(7); // arm → confirm → arm → confirm, one render apart
  assert.equal(del.state.calls, 1, 'a second DELETE fired while the first was still in flight');
  del.state.release();
  await Promise.all([first, second]);
  assert.equal(del.state.calls, 1, 'and the count stayed at one after both settled');
  assert.equal(h.inflight().has(7), false, 'the flag releases once the delete settles');
});

test('#202 Backends: the flag spans the refresh, not just the mutation', async () => {
  let releaseRefresh: () => void = () => {};
  const refresh = new Promise<void>((r) => {
    releaseRefresh = r;
  });
  let deleted = false;
  const h = deleteAction({
    api: {
      deleteBackend: async () => {
        deleted = true;
      },
    },
    backends: {
      reload: () => {},
      reloadAsync: async () => {
        await refresh;
      },
    },
    models: { reload: () => {} },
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

test('#202 Backends: a failed re-read is a stale table, not a failed delete', () => {
  const body = declSrc('const remove = async (id: number) => {', TS_STRIP);
  assert.ok(body.indexOf('await backends.reloadAsync()') > 0, 'the re-read is awaited inside the guarded action');
  assert.doesNotMatch(body, /backends\.reload\(\)/, 'no fire-and-forget refetch of the list the row lives in');
  assert.match(body, /staleRefresh\(toast, 'Backend deleted', e\)/);
  assert.ok(
    body.indexOf("toast.push('success'") > body.indexOf('await backends.reloadAsync()'),
    'the success toast waits for the refresh',
  );
  assert.match(body, /finally \{/, 'the flag is released on every path');
});
