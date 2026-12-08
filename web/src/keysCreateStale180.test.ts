// #180 follow-up (end-of-run sweep): the revoked-fold branch on the Keys page
// carried a hazard comment claiming a failed reload could never leave it
// asserting a stale count — "unreachable today, nothing calls keys.reload()
// while allHidden". That was false: create() reloads after a successful key
// creation, and that reload can fail while every retained key is revoked.
//
// Repro the fix must close:
//   1. every key is revoked and showRevoked is off  -> view.allHidden is true,
//      the panel renders "No active keys — all N of your keys are revoked.";
//   2. the operator creates a key -> the POST succeeds, the secret modal shows;
//   3. the follow-up reload FAILS -> keys.data still holds the old all-revoked
//      list, so allHidden stays true and the panel keeps asserting a count that
//      is now wrong (the new key is missing).
//
// Before the fix create() fired keys.reload()/peers.reload() and forgot about
// it (unlike revoke/purgeKey, which await reloadAsync() and route the failure
// through staleRefresh), so step 3 was silent: no inline note in that branch and
// no toast. The root fix makes create() await the reload and hand a failure to
// the shared stale-refresh helper, so the operator is told the figures may be
// stale on EVERY branch — not only the ones that happen to read keys.error.
//
// No DOM harness here (node --test only), so the invariant is source-pinned —
// the same seam as keys180.test.ts / hardening.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const keys = src('./pages/Keys.tsx');

/** The create() body, sliced between its own declaration and revoke()'s. */
const createBody = (): string => {
  const start = keys.indexOf('const create = async (e: FormEvent) => {');
  const end = keys.indexOf('const revoke = async', start);
  assert.ok(start >= 0 && end > start, 'create() is still present to inspect');
  return keys.slice(start, end);
};

test('#180 create() awaits the keys reload instead of firing it off', () => {
  const body = createBody();
  // The awaited form is what lets a failed re-read be caught and reported.
  assert.match(body, /await keys\.reloadAsync\(\)/, 'the key branch must await reloadAsync()');
  // The fire-and-forget call that made the failure silent must be gone from
  // create(). (reloadAsync() does not match: "reload" is followed by "Async".)
  assert.doesNotMatch(
    body,
    /keys\.reload\(\)/,
    'create() must not fire keys.reload() and forget about it',
  );
});

test('#180 create() awaits the peers reload too (same shape, same fix)', () => {
  const body = createBody();
  assert.match(body, /await peers\.reloadAsync\(\)/, 'the peer branch must await reloadAsync()');
  assert.doesNotMatch(
    body,
    /peers\.reload\(\)/,
    'create() must not fire peers.reload() and forget about it',
  );
});

test('#180 a failed reload after create is told as a stale view, not swallowed', () => {
  // staleRefresh is the shared helper whose toast reads "...the values shown
  // may be stale" (components/Toast.tsx) — the one sentence revoke/purgeKey
  // already use. Routing create's reload failure through it is what makes the
  // revoked-fold branch's count honest: the operator hears the figures may be
  // stale even though that branch renders no inline note of its own.
  const body = createBody();
  assert.match(
    body,
    /staleRefresh\(toast, 'Key created'/,
    'a failed key-list reload must go through staleRefresh',
  );
  assert.match(
    body,
    /staleRefresh\(toast, 'Server token created'/,
    'a failed server-token reload must go through staleRefresh',
  );
  // The mutation itself still reports through the outer catch; only the reload
  // failure is re-routed, so the create error path is untouched.
  assert.match(body, /catch \(err: unknown\) \{\s*toast\.push\('error', errMsg\(err\)\)/);
});

test('#180 the false "unreachable" claim is gone from the revoked-fold comment', () => {
  // The comment asserted the stale-count state was unreachable because nothing
  // reloaded while allHidden. create() disproves that, so the sentence must not
  // survive to mislead the next reader.
  assert.doesNotMatch(keys, /[Uu]nreachable today/, 'the false unreachability claim must be deleted');
  // What guards the state now: create() awaits the reload and routes its
  // failure through staleRefresh. The comment should say so.
  assert.match(
    keys,
    /reloadAsync[\s\S]{0,400}staleRefresh|staleRefresh[\s\S]{0,400}reloadAsync/,
    'the hazard comment should name the reload/staleRefresh guard that replaced the false claim',
  );
});
