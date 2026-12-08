// Source pins for the #181 follow-up (sweep 3, finding 3). The Servers row's
// `rotate` and `remove` ended with a fire-and-forget `peers.reload()`, and
// `useLoad.reload()` is just `setNonce(n => n + 1)` — it returns synchronously,
// long before the refetch lands. So the guarded action resolved and
// withPending's `release()` ran while the re-read was still in flight, and for
// that window the peer was already deleted server-side while its row was still
// rendered with all three controls re-enabled: the enable PATCH could still land
// on a deleted peer and toast the spurious error the guard's own comment claims
// is prevented. If the refresh then failed, the stale row stayed on screen and
// interactive indefinitely with the guard already released.
//
// Cross-action exclusion does not save it either: `peer-<id>`, `peer-<id>-rotate`
// and `peer-<id>-delete` are three separate tags, so withPending never refuses a
// delete while a PATCH holds its own tag — the exclusion is the `disabled`
// affordance, which makes release timing the only thing between a released guard
// and a second action on a dead row.
//
// The fix is the shape Keys.tsx's revoke / purgeKey / deletePeer already use:
// await the refresh INSIDE the guarded action (so the guard spans mutation +
// refresh) and route a failed re-read through the shared staleRefresh helper.
// Pinned at source — the runner has no DOM — as the two halves of the span: the
// await is inside the action's promise, and the guard releases on that promise.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

/** One row action's full source, brace-matched from its declaration. */
const actionBody = (name: 'rotate' | 'remove'): string => {
  const at = fed.indexOf(`const ${name} = async (p: FedPeer) => {`);
  assert.ok(at > 0, `const ${name} is still an async row action`);
  let depth = 0;
  for (let i = fed.indexOf('{', at); i < fed.length; i++) {
    if (fed[i] === '{') depth += 1;
    else if (fed[i] === '}') {
      depth -= 1;
      if (depth === 0) return fed.slice(at, i + 1);
    }
  }
  return assert.fail(`the ${name} body is balanced`) as never;
};

/**
 * The awaited refresh: `reloadAsync()` is the only useLoad handle that resolves
 * after the data is committed, and `reload()` is the one that only bumps a nonce.
 * `peers\.reload\(\)` cannot match `peers.reloadAsync()` ("reload" is followed by
 * "Async"), so a bare hit is a fire-and-forget refetch.
 */
const awaitedRefresh = (body: string): number => body.indexOf('await peers.reloadAsync()');

test('#181 delete holds the row guard across the refresh', () => {
  const body = actionBody('remove');
  assert.ok(
    awaitedRefresh(body) > 0,
    'remove() must await the peers re-read, not fire reload() and resolve',
  );
  assert.doesNotMatch(
    body,
    /peers\.reload\(\)/,
    'remove() must not fire peers.reload() and forget about it',
  );
});

test('#181 rotate holds the row guard across the refresh', () => {
  const body = actionBody('rotate');
  assert.ok(awaitedRefresh(body) > 0, 'rotate() must await the peers re-read');
  assert.doesNotMatch(
    body,
    /peers\.reload\(\)/,
    'rotate() must not fire peers.reload() and forget about it',
  );
  // The rotated token is shown exactly once, so it is handed to the modal before
  // the refresh — awaiting must not push the minted token behind a second
  // round-trip the operator has to wait through.
  const body2 = actionBody('rotate');
  assert.ok(
    body2.indexOf('setRotateToken(') < awaitedRefresh(body2),
    'the minted token is shown before the awaited refresh, not after it',
  );
});

test('#181 the guard releases only when the action promise settles', () => {
  // The other half of the span: withPending releases in the action promise's
  // `finally`, so anything awaited inside the action body is inside the guard.
  // Break this and the awaited refresh above stops meaning anything.
  assert.match(fed, /void run\(\)\.finally\(release\)/);
  assert.match(fed, /const withPending = \(tag: string, run: \(\) => Promise<void>\) => \{/);
});

test('#181 a failed re-read is a stale view, not a failed mutation', () => {
  // Same contract as Keys.tsx's revoke / purgeKey / deletePeer: the write landed,
  // so the failure goes to the shared helper (which keeps the real error in the
  // console) and the plain success toast only prints once the refresh landed.
  for (const name of ['rotate', 'remove'] as const) {
    const body = actionBody(name);
    const at = awaitedRefresh(body);
    assert.ok(at > 0, `${name} awaits its refresh`);
    assert.match(
      body,
      /staleRefresh\(toast, `Server “\$\{p\.name}”/,
      `${name} routes a failed re-read through staleRefresh`,
    );
    assert.ok(
      body.indexOf('staleRefresh(') > at,
      `${name}: the stale-refresh branch belongs to the awaited re-read`,
    );
  }
  const removed = actionBody('remove');
  assert.ok(
    removed.indexOf("toast.push('success'") > awaitedRefresh(removed),
    'the success toast waits for the refresh, so a stale table never reads as a clean delete',
  );
  assert.match(removed, /stats\.reload\(\)/, 'the stats panel is still refreshed after a delete');
});

test('#181 the shared helper is imported, not hand-rolled here', () => {
  // Two hand-rolled copies of the stale-refresh sentence drift (the #51 lesson).
  assert.match(
    fed,
    /import \{ useToast, staleRefresh \} from '\.\.\/components\/Toast'/,
    'AdminFederation uses the shared staleRefresh helper',
  );
});
