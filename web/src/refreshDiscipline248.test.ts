// Behavioural + source pins for #248 (refresh discipline): four row mutations
// fired their refetch WITHOUT awaiting it while their row guard released when
// the PATCH resolved — `reload()` only bumps a useLoad nonce and returns
// synchronously, so the guard let go with the re-read still in flight: the row
// rendered its PRE-mutation value, a second click issued a mutation computed
// from that stale value (the peer toggle can flip the channel back), and a
// failed re-read was discarded with no staleRefresh note the siblings use.
//
// The four sites (each mirrors a confirmed sibling, never a new shape):
//   A. AdminFederation `patch` — mirrors patchConn/removeConn (#200/#181); the
//      await sits INSIDE withPending's critical section, and the harness chains
//      the action to the REAL withPending closure, so "the guard spans the
//      re-read" is proven end to end.
//   B. Keys `rotatePeer` — mirrors deletePeer (#141): mutate → await refetch →
//      guard release (end() in the finally, after the awaited re-read). The
//      mint-once token is still handed over before the refresh — the
//      AdminFederation rotate's ordering.
//   C. PeeringSection `rotate` — mirrors act()'s documented invariant
//      (mutate → await refetch → toast) minus the success toast: the minted
//      token modal IS the hand-over, and AdminFederation's rotate is the same
//      bypass shape.
//   D. AdminNotices `save` — mirrors remove(): the success toast waits for the
//      re-read and a failed re-read goes to the shared staleRefresh helper.
//
// What these arms prove, and what they cannot:
//   - The behavioural arms RUN the shipped closures: each action body is
//     brace-matched out of the page, mechanically stripped of its TS
//     annotations (the checker refuses a body that grew a third one), and
//     executed against gated I/O the test releases by hand. That proves the
//     await sits inside the action's promise — for (A) chained to the real
//     withPending, so the row tag provably outlives the re-read; for (B/C/D)
//     the guard primitives (begin/end, busyId, the modal close) are thin
//     recorders, so the proof is that the release call sits AFTER the awaited
//     re-read settles in the action's own control flow — not React rendering.
//   - Source-shape alone cannot see runtime ordering, and no closure can see
//     its CALL SITE: the withPending / onConfirm / onSaved wiring is pinned as
//     source strings per page.
//   - useLoad's reload/reloadAsync semantics (nonce bump vs awaitable
//     generation) are the documented contract these tests rely on, pinned in
//     the useLoad/hardening suites — not restated here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');
const keys = src('./pages/Keys.tsx');
const peer = src('./components/PeeringSection.tsx');
const notices = src('./pages/AdminNotices.tsx');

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

/** The `catch (e: unknown)` clause — the only annotation shape shared by all four pages. */
const stripCatch = (s: string): string => s.replace(/catch \((\w+): unknown\)/g, 'catch ($1)');

/**
 * One `const NAME = … => { … }` declaration, brace-matched out of a page.
 * `sigStrips` erases the parameter lists mechanically; the checker below
 * refuses a body that still carries a type annotation, so the test says out
 * loud that it executes the shipped code and not a paraphrase of it.
 */
const arrowOf = (text: string, name: string, sigStrips: [string, string][]): string => {
  const decl = `const ${name} = `;
  const at = text.indexOf(decl);
  assert.ok(at > 0, `const ${name} is still a declaration in the page`);
  const open = text.indexOf('{', at);
  assert.ok(open > at, `const ${name} still has a block body`);
  let depth = 0;
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth += 1;
    else if (text[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        let out = stripCatch(text.slice(at + decl.length, i + 1));
        for (const [from, to] of sigStrips) out = out.split(from).join(to);
        assert.ok(
          !/:\s*(unknown|number|string|boolean|void|FedPeer|PeerLink)\b/.test(out),
          `const ${name} grew a TS annotation the extraction does not strip — update this harness`,
        );
        return out;
      }
    }
  }
  return assert.fail(`const ${name} is brace-balanced`) as never;
};

/** A toast handle that records, plus the staleRefresh contract the pages share. */
const toastRig = () => {
  const toasts: Array<[string, string]> = [];
  const stale: string[] = [];
  const toast = { push: (kind: string, msg: string): void => void toasts.push([kind, msg]) };
  const staleRefresh = (t: unknown, what: string, err: unknown): void => {
    assert.equal(t, toast, 'staleRefresh is handed the page toast handle');
    assert.ok(err instanceof Error, 'staleRefresh carries the real error for the console');
    stale.push(what);
  };
  return { toasts, stale, toast, staleRefresh };
};

const errMsg = (e: unknown): string => String(e);

// ─────────────────────────── A. AdminFederation `patch` ───────────────────────

const PEER = { id: 7, name: 'lab-peer' };

/** The toggle PATCH and the re-read, in both signature shapes the pin accepts
 *  (pre-fix `(id, enabled)`, post-fix `(p, enabled)`): the harness must RED
 *  for the discipline defect, not for a fixture mismatch. */
const fedPatch = (): string =>
  arrowOf(fed, 'patch', [
    ['(id: number, enabled: boolean)', '(id, enabled)'],
    ['(p: FedPeer, enabled: boolean)', '(p, enabled)'],
  ]);

const fedWithPending = (): string =>
  arrowOf(fed, 'withPending', [['(tag: string, run: () => Promise<void>)', '(tag, run)']]);

interface FedHarness {
  /** One Toggle click, through the page's real withPending over a real ref set. */
  toggle: (enabled?: boolean) => void;
  /** The row tag the Toggle's guard holds, read between clicks. */
  tagHeld: () => boolean;
  /** The affordance mirror the row renders from. */
  mirror: () => string[];
  toasts: Array<[string, string]>;
  stale: string[];
  calls: { patch: number; lastArg: unknown; reloadAsync: number; reload: number };
  patchGate: ReturnType<typeof gate>;
  reloadGate: ReturnType<typeof gate>;
}

/** The factory binds withPending's setPendingTags to a mirror recorder, so the
 *  affordance assertions read the same state the row renders from. */
const makeFedHarness = (): FedHarness => {
  const pendingRef = { current: new Set<string>() };
  const state = { mirror: [] as string[] };
  const { toasts, stale, toast, staleRefresh } = toastRig();
  const calls = { patch: 0, lastArg: null as unknown, reloadAsync: 0, reload: 0 };
  const patchGate = gate();
  const reloadGate = gate();
  const api = {
    adminPatchPeer: (id: unknown, enabled: unknown): Promise<unknown> => {
      assert.equal(typeof enabled, 'boolean', 'the toggle PATCH carries a boolean');
      calls.patch += 1;
      calls.lastArg = id;
      return patchGate.p;
    },
  };
  const peers = {
    reload: (): void => {
      calls.reload += 1;
    },
    reloadAsync: (): Promise<unknown> => {
      calls.reloadAsync += 1;
      return reloadGate.p;
    },
  };
  const patch = new Function(
    'api',
    'toast',
    'peers',
    'staleRefresh',
    'errMsg',
    `return (${fedPatch()});`,
  )(api, toast, peers, staleRefresh, errMsg) as (p: unknown, enabled: boolean) => Promise<void>;
  const withPending = new Function(
    'pendingRef',
    'setPendingTags',
    'toast',
    `return (${fedWithPending()});`,
  )(
    pendingRef,
    (next: Set<string>): void => {
      state.mirror = [...next];
    },
    toast,
  ) as (tag: string, run: () => Promise<void>) => void;
  return {
    toggle: (enabled = true): void => withPending(`peer-${PEER.id}`, () => patch(PEER, enabled)),
    tagHeld: (): boolean => pendingRef.current.has(`peer-${PEER.id}`),
    mirror: (): string[] => state.mirror,
    toasts,
    stale,
    calls,
    patchGate,
    reloadGate,
  };
};

test('#248 AdminFederation: the peer toggle PATCH holds the row guard until the refreshed list lands', async () => {
  const h = makeFedHarness();
  h.toggle();
  assert.equal(h.calls.patch, 1, 'the PATCH did not start');
  assert.equal(h.calls.lastArg, PEER.id, 'the PATCH is addressed by the peer row id');
  assert.ok(h.tagHeld(), 'the row is not guarded while the PATCH is in flight');

  // The PATCH comes back. The re-read has been asked for and is still running.
  h.patchGate.resolve();
  await settle();
  assert.equal(h.calls.reloadAsync, 1, 'patch() must re-read through reloadAsync');
  assert.equal(h.calls.reload, 0, 'patch() still fires the fire-and-forget reload()');
  assert.ok(
    h.tagHeld(),
    'the guard released when the PATCH resolved — the toggle re-enables while it still shows the pre-PATCH value',
  );
  assert.deepEqual(h.mirror(), [`peer-${PEER.id}`], 'the affordance mirror still names the row busy');
  assert.deepEqual(h.toasts, [], 'nothing is toasted while the re-read is in flight');

  // The refreshed list lands: only now may the row be touched again.
  h.reloadGate.resolve();
  await settle();
  assert.ok(!h.tagHeld(), 'the guard never released after the refresh landed');
  assert.deepEqual(h.mirror(), [], 'the affordance mirror cleared with the guard');
});

test('#248 AdminFederation: a second toggle inside the refresh window is dropped, not queued', async () => {
  const h = makeFedHarness();
  h.toggle(true);
  h.patchGate.resolve();
  await settle();
  h.toggle(false);
  assert.equal(h.calls.patch, 1, 'a second PATCH went out off the stale row value');
  h.reloadGate.resolve();
  await settle();
  h.toggle(false);
  assert.equal(h.calls.patch, 2, 'the row stayed locked after its refresh landed');
});

test('#248 AdminFederation: a failed peer re-read is a stale view, not a failed toggle', async () => {
  const h = makeFedHarness();
  h.toggle();
  h.patchGate.resolve();
  await settle();
  h.reloadGate.reject(new Error('502 bad gateway'));
  await settle();
  assert.deepEqual(
    h.stale,
    [`Server “${PEER.name}” updated`],
    'a failed re-read goes to the shared staleRefresh helper, naming the peer',
  );
  assert.deepEqual(h.toasts, [], 'a failed re-read does not toast a plain PATCH error');
  assert.ok(!h.tagHeld(), 'the guard releases after a failed re-read too');
});

test('#248 AdminFederation: a failed PATCH still toasts, and its re-read is still awaited', async () => {
  const h = makeFedHarness();
  h.toggle();
  h.patchGate.reject(new Error('404 not found'));
  await settle();
  assert.equal(h.calls.reloadAsync, 1, 'the table is not re-read after a failed PATCH');
  assert.ok(h.tagHeld(), 'the guard released before the reconcile landed');
  assert.deepEqual(h.toasts, [['error', 'Error: 404 not found']], 'the PATCH failure is toasted');
  h.reloadGate.resolve();
  await settle();
  assert.ok(!h.tagHeld(), 'the guard releases once the reconcile lands');
  assert.deepEqual(h.stale, [], 'a stale re-read after a failed PATCH is not toasted twice');
});

test('#248 AdminFederation: the patch source keeps the awaited shape and its guard wiring', () => {
  const body = fedPatch();
  assert.ok(
    body.includes('await peers.reloadAsync()'),
    'patch() must await the peers re-read, not fire reload() and resolve',
  );
  assert.doesNotMatch(body, /peers\.reload\(\)/, 'no fire-and-forget refetch in the mutation path');
  assert.match(
    body,
    /staleRefresh\(toast, `Server “\$\{p\.name\}” updated`, e\)/,
    'a failed re-read is routed through the shared helper, naming the peer',
  );
  // The guard wiring: the toggle still runs the action inside withPending.
  assert.match(
    fed,
    /withPending\(`peer-\$\{p\.id\}`, \(\) => patch\(p, v\)\)/,
    'the peer Toggle must keep firing patch() through the row guard',
  );
});

// ─────────────────────────── B. Keys `rotatePeer` ─────────────────────────────

const keysRotatePeerBody = (): string =>
  arrowOf(keys, 'rotatePeer', [['(id: number, peerName: string)', '(id, peerName)']]);

const keysRig = () => {
  const events: string[] = [];
  const { toasts, stale, toast, staleRefresh } = toastRig();
  const calls = { rotate: 0, reloadAsync: 0, reload: 0, shown: null as unknown };
  const rotGate = gate();
  const relGate = gate();
  const begin = (tag: string): boolean => {
    events.push(`begin:${tag}`);
    return true;
  };
  const end = (tag: string): void => {
    events.push(`end:${tag}`);
  };
  const setShown = (v: unknown): void => {
    events.push('shown');
    calls.shown = v;
  };
  const api = {
    rotateMyPeer: (id: number): Promise<unknown> => {
      assert.equal(typeof id, 'number', 'the rotate is addressed by peer id');
      calls.rotate += 1;
      events.push('rotate');
      return rotGate.p;
    },
  };
  const peers = {
    reload: (): void => {
      calls.reload += 1;
    },
    reloadAsync: (): Promise<unknown> => {
      calls.reloadAsync += 1;
      events.push('reloadAsync');
      return relGate.p;
    },
  };
  const rotatePeer = new Function(
    'begin',
    'end',
    'setShown',
    'api',
    'toast',
    'peers',
    'staleRefresh',
    'errMsg',
    `return (${keysRotatePeerBody()});`,
  )(begin, end, setShown, api, toast, peers, staleRefresh, errMsg) as (
    id: number,
    peerName: string,
  ) => Promise<void>;
  return { events, toasts, stale, calls, rotGate, relGate, rotatePeer };
};

test('#248 Keys: the source keeps the awaited shape, the token first, and the guard last', () => {
  const body = keysRotatePeerBody();
  assert.ok(
    body.includes('await peers.reloadAsync()'),
    'rotatePeer() must await the peers re-read, not fire reload() and resolve',
  );
  assert.doesNotMatch(body, /peers\.reload\(\)/, 'no fire-and-forget refetch in the mutation path');
  assert.match(
    body,
    /staleRefresh\(toast, 'Server token rotated', e\)/,
    'a failed re-read is routed through the shared helper',
  );
  // The mint-once token precedes the awaited refresh (the AdminFederation
  // rotate ordering): a round-trip must not delay the hand-over.
  assert.ok(
    body.indexOf('setShown(') < body.indexOf('await peers.reloadAsync()'),
    'the minted token is shown before the awaited refresh, not after it',
  );
  // deletePeer ordering: the row guard releases in the finally — i.e. after
  // the awaited re-read settles, on every path.
  assert.match(body, /finally \{/, 'the guard is released on every path');
  assert.ok(
    body.indexOf('end(`peer-${id}`)') > body.indexOf('await peers.reloadAsync()'),
    'end() sits after the awaited refresh in the action control flow',
  );
});

test('#248 Keys: the row guard outlives the re-read and the token precedes it', async () => {
  const h = keysRig();
  const done = h.rotatePeer(3, 'peer-a');
  await settle();
  h.rotGate.resolve({ token: 'minted-token' });
  await settle();
  assert.deepEqual(
    h.events,
    ['begin:peer-3', 'rotate', 'shown', 'reloadAsync'],
    'the sequence is mutate, hand over the minted token, await the re-read — with the guard still held',
  );
  assert.equal(h.calls.reload, 0, 'rotatePeer() still fires the fire-and-forget reload()');
  assert.deepEqual(h.calls.shown, { title: 'Token rotated — peer-a', secret: 'minted-token' });
  assert.ok(
    !h.events.includes('end:peer-3'),
    'the row guard released while the list re-read was still in flight',
  );
  h.relGate.resolve();
  await done;
  assert.deepEqual(h.events.slice(-1), ['end:peer-3'], 'the guard releases once the refresh lands');
});

test('#248 Keys: a failed re-read is reported through the shared helper and still releases the guard', async () => {
  const h = keysRig();
  const done = h.rotatePeer(3, 'peer-a');
  h.rotGate.resolve({ token: 't' });
  await settle();
  h.relGate.reject(new Error('502 bad gateway'));
  await done;
  assert.deepEqual(h.stale, ['Server token rotated'], 'the failed re-read names what went stale');
  assert.deepEqual(h.toasts, [], 'a failed re-read does not masquerade as a failed rotate');
  assert.deepEqual(h.events.slice(-1), ['end:peer-3'], 'the guard releases after a failed re-read too');
});

test('#248 Keys: a failed rotate keeps its own error toast and skips the re-read, as deletePeer does', async () => {
  const h = keysRig();
  const done = h.rotatePeer(3, 'peer-a');
  h.rotGate.reject(new Error('403 forbidden'));
  await done;
  assert.deepEqual(h.toasts, [['error', 'Error: 403 forbidden']], 'the PATCH failure is toasted');
  assert.equal(h.calls.reloadAsync, 0, 'the re-read belongs to the success path, mirroring deletePeer');
  assert.deepEqual(h.events.slice(-1), ['end:peer-3'], 'the guard releases on the failure path too');
});

// ─────────────────────────── C. PeeringSection `rotate` ───────────────────────

const LINK = { id: 5, name: 'partner-a' };

const peeringRotateBody = (): string => arrowOf(peer, 'rotate', [['(l: PeerLink)', '(l)']]);

const peeringRig = () => {
  const events: string[] = [];
  const { toasts, stale, toast, staleRefresh } = toastRig();
  const calls = { rotate: 0, reloadAsync: 0, reload: 0, minted: null as unknown };
  let busy: Record<number, boolean> = {};
  const rotGate = gate();
  const relGate = gate();
  const setBusyId = (fn: (b: Record<number, boolean>) => Record<number, boolean>): void => {
    busy = fn(busy);
    events.push(busy[LINK.id] ? 'busy-on' : 'busy-off');
  };
  const setMinted = (v: unknown): void => {
    events.push('minted');
    calls.minted = v;
  };
  const api = {
    rotatePeerLink: (id: number): Promise<unknown> => {
      assert.equal(typeof id, 'number', 'the rotate is addressed by link id');
      calls.rotate += 1;
      events.push('rotate');
      return rotGate.p;
    },
  };
  const links = {
    reload: (): void => {
      calls.reload += 1;
    },
    reloadAsync: (): Promise<unknown> => {
      calls.reloadAsync += 1;
      events.push('reloadAsync');
      return relGate.p;
    },
  };
  const rotate = new Function(
    'setBusyId',
    'setMinted',
    'api',
    'links',
    'toast',
    'staleRefresh',
    'errMsg',
    `return (${peeringRotateBody()});`,
  )(setBusyId, setMinted, api, links, toast, staleRefresh, errMsg) as (l: unknown) => Promise<void>;
  return { events, toasts, stale, calls, rotGate, relGate, rotate, busy: (): Record<number, boolean> => busy };
};

test('#248 Peering: the source keeps act() mutate-then-await sequence inside rotate', () => {
  const body = peeringRotateBody();
  assert.ok(
    body.includes('await links.reloadAsync()'),
    'rotate() must await the links re-read, not fire reload() and resolve',
  );
  assert.doesNotMatch(body, /links\.reload\(\)/, 'no fire-and-forget refetch in the mutation path');
  assert.match(
    body,
    /staleRefresh\(toast, `Link “\$\{l\.name\}” token rotated`, e\)/,
    'a failed re-read is routed through the shared helper, naming the link',
  );
  // The mint-once token precedes the awaited refresh (AdminFederation rotate).
  assert.ok(
    body.indexOf('setMinted(') < body.indexOf('await links.reloadAsync()'),
    'the minted token reaches the modal before the awaited refresh',
  );
});

test('#248 Peering: the row stays busy until the refreshed list lands', async () => {
  const h = peeringRig();
  const done = h.rotate(LINK);
  await settle();
  assert.deepEqual(
    h.events,
    ['busy-on', 'rotate'],
    'the row is marked busy before the PATCH starts',
  );
  h.rotGate.resolve({ peer_token: 'pt' });
  await settle();
  assert.deepEqual(
    h.events,
    ['busy-on', 'rotate', 'minted', 'reloadAsync'],
    'the sequence is mutate, mint-once hand-over, await the re-read',
  );
  assert.equal(h.calls.reload, 0, 'rotate() still fires the fire-and-forget reload()');
  assert.deepEqual(h.calls.minted, { name: LINK.name, token: 'pt' });
  assert.equal(h.busy()[LINK.id], true, 'the row released while the list re-read was still in flight');
  h.relGate.resolve();
  await done;
  assert.equal(h.busy()[LINK.id], undefined, 'the guard releases once the refresh lands');
  assert.deepEqual(h.events.slice(-1), ['busy-off']);
});

test('#248 Peering: a failed re-read is reported and the row is released', async () => {
  const h = peeringRig();
  const done = h.rotate(LINK);
  h.rotGate.resolve({ peer_token: 'pt' });
  await settle();
  h.relGate.reject(new Error('500 boom'));
  await done;
  assert.deepEqual(h.stale, [`Link “${LINK.name}” token rotated`], 'the failed re-read names the link');
  assert.deepEqual(h.toasts, [], 'a failed re-read does not masquerade as a failed rotate');
  assert.equal(h.busy()[LINK.id], undefined, 'the guard releases after a failed re-read too');
});

// ─────────────────────────── D. AdminNotices `save` ───────────────────────────

const noticesSaveBody = (): string => arrowOf(notices, 'save', [['(msg: string)', '(msg)']]);

const noticesRig = () => {
  const events: string[] = [];
  const { toasts, stale, toast, staleRefresh } = toastRig();
  const calls = { reloadAsync: 0, reload: 0 };
  const relGate = gate();
  const setEditing = (v: unknown): void => {
    events.push(v === null ? 'editing-closed' : `editing:${String(v)}`);
  };
  const list = {
    reload: (): void => {
      calls.reload += 1;
    },
    reloadAsync: (): Promise<unknown> => {
      calls.reloadAsync += 1;
      events.push('reloadAsync');
      return relGate.p;
    },
  };
  const save = new Function(
    'setEditing',
    'notices',
    'toast',
    'staleRefresh',
    `return (${noticesSaveBody()});`,
  )(setEditing, list, toast, staleRefresh) as (msg: string) => Promise<void>;
  return { events, toasts, stale, calls, relGate, save };
};

test('#248 Notices: the save handler is the awaited shape remove() already keeps', () => {
  assert.match(notices, /onSaved=\{save\}/, 'the modal save routes through the named action');
  const body = noticesSaveBody();
  assert.ok(
    body.includes('await notices.reloadAsync()'),
    'save() must await the notices re-read, not fire reload() and resolve',
  );
  assert.doesNotMatch(notices, /notices\.reload\(\)/, 'no fire-and-forget refetch is left on the page');
  assert.ok(
    body.indexOf("toast.push('success'") > body.indexOf('await notices.reloadAsync()'),
    'the success toast waits for the refresh — the remove() contract',
  );
  assert.ok(
    body.includes("staleRefresh(toast, msg.replace(/\\.$/, ''), e)"),
    'a failed re-read is routed through the shared helper (trailing period trimmed for the sentence)',
  );
});

test('#248 Notices: the success toast waits for the refreshed list', async () => {
  const h = noticesRig();
  const done = h.save('Notice updated.');
  await settle();
  assert.deepEqual(
    h.events,
    ['editing-closed', 'reloadAsync'],
    'the modal closes and the re-read is awaited before anything is claimed',
  );
  assert.equal(h.calls.reload, 0, 'save() still fires the fire-and-forget reload()');
  assert.deepEqual(h.toasts, [], 'success is claimed before the refreshed list lands');
  h.relGate.resolve();
  await done;
  assert.deepEqual(h.toasts, [['success', 'Notice updated.']], 'the success toast lands with the fresh list');
});

test('#248 Notices: a failed re-read says so once and never claims success', async () => {
  const h = noticesRig();
  const done = h.save('Notice updated.');
  await settle();
  h.relGate.reject(new Error('503 unavailable'));
  await done;
  assert.deepEqual(h.toasts, [], 'a failed re-read must not read as a clean save');
  assert.deepEqual(h.stale, ['Notice updated'], 'the shared helper names what went stale, period trimmed');
  assert.deepEqual(h.events, ['editing-closed', 'reloadAsync'], 'the modal still closed on the landed write');
});