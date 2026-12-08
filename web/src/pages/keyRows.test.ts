// Node's built-in test runner over the My keys list policy (#148): revoked keys
// sink below the live ones, hidden-by-default never reads as lost, and the
// delete affordance follows the server's has_usage verdict. Pure logic first,
// then source-level pins on Keys.tsx (no DOM harness here — the same seam as
// MyServers.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, isArmed } from '../components/confirm.ts';
import { keyDeletable, keyListView } from './keyRows.ts';
import type { ApiKey } from '../api';

const key = (id: number, over: { revoked_at?: string | null; has_usage?: boolean } = {}) => ({
  id,
  name: 'k' + id,
  prefix: 'sk-' + id,
  created_at: '2026-12-0' + id + 'T10:00:00Z',
  last_used_at: null,
  revoked_at: null,
  has_usage: false,
  ...over,
});

test('revoked keys sink below the live ones, creation order kept inside each half', () => {
  // Server order is already revoked-last; the helper must not reshuffle the
  // two halves (a revoked key created first still precedes a later revoked one).
  const keys = [
    key(1, { revoked_at: '2026-12-02T10:00:00Z' }),
    key(2),
    key(3, { revoked_at: '2026-12-04T10:00:00Z' }),
    key(4),
  ];
  assert.deepEqual(
    keyListView(keys, true).rows.map((k) => k.id),
    [2, 4, 1, 3],
  );
});

test('revoked keys are hidden by default and counted, not silently dropped', () => {
  const keys = [key(1), key(2, { revoked_at: '2026-12-02T10:00:00Z' })];
  const view = keyListView(keys, false);
  assert.deepEqual(view.rows.map((k) => k.id), [1]);
  assert.equal(view.revoked, 1);
  assert.equal(view.allHidden, false);
});

test('showing revoked reveals them, still below the live ones', () => {
  const keys = [key(2, { revoked_at: '2026-12-02T10:00:00Z' }), key(1)];
  const view = keyListView(keys, true);
  assert.deepEqual(view.rows.map((k) => k.id), [1, 2]);
  assert.equal(view.revoked, 1);
});

test('an all-revoked account is "all hidden", not an empty list', () => {
  const keys = [key(1, { revoked_at: '2026-12-02T10:00:00Z' })];
  const hidden = keyListView(keys, false);
  assert.equal(hidden.rows.length, 0);
  assert.equal(hidden.revoked, 1);
  assert.equal(hidden.allHidden, true, 'the page must say what is folded away');
  assert.equal(keyListView(keys, true).allHidden, false);
});

test('no keys at all is a real empty list', () => {
  const view = keyListView([], false);
  assert.deepEqual(view.rows, []);
  assert.equal(view.revoked, 0);
  assert.equal(view.allHidden, false);
});

test('the input array is not reordered in place', () => {
  const keys = [key(1, { revoked_at: '2026-12-02T10:00:00Z' }), key(2)];
  keyListView(keys, false);
  assert.deepEqual(keys.map((k) => k.id), [1, 2]);
});

test('only a revoked key with no usage may be deleted', () => {
  assert.equal(keyDeletable(key(1, { revoked_at: '2026-12-02T10:00:00Z' })), true);
  assert.equal(
    keyDeletable(key(1, { revoked_at: '2026-12-02T10:00:00Z', has_usage: true })),
    false,
    'usage rows still name this key — the purge would 409',
  );
  assert.equal(keyDeletable(key(1)), false, 'a live key is revoked first, on the page');
});

// --- source pins on the page itself -----------------------------------------

const page = readFileSync(new URL('./Keys.tsx', import.meta.url), 'utf8');

test('the client calls are named after what they do (#148)', () => {
  assert.match(page, /api\.revokeKey\(id\)/, 'revoke is called revoke');
  assert.match(page, /api\.purgeKey\(id\)/, 'the hard delete is its own call');
  assert.doesNotMatch(page, /api\.deleteKey/, 'the old name promised a removal it never did');
});

test('Delete is offered only on a deletable revoked row, behind the confirm', () => {
  assert.match(page, /\{keyDeletable\(k\) && \(/, 'the button follows the server verdict');
  assert.match(page, /label="Delete"[\s\S]{0,400}onConfirm=\{\(\) => purgeKey\(k\.id\)\}/);
  assert.doesNotMatch(page, /label="Delete"[^>]*onConfirm=\{\(\) => revoke\(/);
});

test('the delete row guard is the same tag revoke holds, and it is released', () => {
  // One action per row at a time (#55): a delete must not be able to interleave
  // with a revoke on the same key, and the guard must clear in a finally.
  assert.match(page, /if \(!begin\(`key-\$\{id\}`, 'delete'\)\) return;/);
  assert.match(page, /finally \{\s*\n\s*end\(`key-\$\{id\}`\);\s*\n\s*\}/);
});

test('a revoked key that served says why it stays', () => {
  assert.match(page, /k\.revoked_at && k\.has_usage &&/);
  assert.match(page, /kept for usage history/);
  assert.match(page, /keep the name in that history/, 'the explanation gives the real reason');
});

test('the revoked toggle carries the count and survives an empty table', () => {
  assert.match(page, /Show revoked \(\$\{view\.revoked\}\)/);
  assert.match(page, /Hide revoked \(\$\{view\.revoked\}\)/);
  assert.match(page, /\{view\.revoked > 0 && \(/, 'visible even when every row is hidden');
  assert.match(page, /\) : view\.allHidden \? \(/, 'the empty branch knows it is a hidden state');
  assert.match(page, /No active keys — all \$\{view\.revoked\}/, 'the empty table tells the truth');
});

test('the delete refresh is awaited before the success toast (#141)', () => {
  const purge = page.slice(page.indexOf('const purgeKey = async'));
  assert.match(purge, /await keys\.reloadAsync\(\);\s*\n\s*toast\.push\('success'/);
});

// --- the ConfirmButton identity namespace (#148 review, #197 mechanism) ------
// Revoke and Delete live in the same cell and exactly one of them renders, so a
// live→revoked transition hands React `[Revoke, -, -]` and asks for
// `[-, Delete, -]`. Whatever React reuses there, the arm must not come along,
// and since #197 it cannot be the React key that decides: ConfirmButton labels
// the arm with the identity it was armed for and renders armed only while that
// label matches the identity it is now rendered with. So the identities of the
// buttons in one cell must be disjoint, and an identity must change when the row
// guard lands (#181: `disabled` gates the click, nothing else — an arm made
// before the guard arrived would otherwise still be armed when it lifted).
//
// Pinned as pure logic here, the same seam as the list policy above (no DOM
// harness); confirmIdentity197.test.ts checks the component's own derivation
// against a fiber React actually reused. Mutating confirmKey back to its old
// action-blind body kills the tests below, and so does a guard-blind one.

/** Every guard value the row's pending map can hold for a key row. */
const GUARDS = [undefined, 'create', 'revoke', 'rotate', 'delete'];

/** Every action that arms a ConfirmButton through confirmKey. The servers cell
 *  gained 'rotate' in #180, so the disjointness rule has to cover it too. */
const ACTIONS = ['revoke', 'delete', 'rotate'] as const;

test('Revoke and Delete can never be handed the same identity', () => {
  // The whole fix in one line: for every guard state, the two actions in the
  // cell must produce different identities — otherwise one arm fits both.
  for (const guard of GUARDS) {
    assert.notEqual(
      confirmKey('revoke', guard),
      confirmKey('delete', guard),
      `revoke and delete collide on guard ${String(guard)}`,
    );
  }
});

test('the identity namespace is injective over (action, guard)', () => {
  // Stronger than pairwise: no two distinct (action, guard) pairs share an
  // identity, so an arm can never fit a different action OR survive a change of
  // guard — which is the #181 half of the rule.
  const seen = new Map<string, string>();
  for (const action of ACTIONS) {
    for (const guard of GUARDS) {
      const identity = confirmKey(action, guard);
      const owner = `${action}/${String(guard)}`;
      const prior = seen.get(identity);
      assert.equal(prior, undefined, `${identity} claimed by ${prior} and ${owner}`);
      seen.set(identity, owner);
    }
  }
  assert.equal(seen.size, ACTIONS.length * GUARDS.length, 'every pair produced its own identity');
});

test('a guard that lands mid-arm changes the identity the arm is labelled with', () => {
  // The original purpose of the guard fold, kept intact by the prefix: an arm
  // made before the row guard arrived must not survive it.
  for (const action of ACTIONS) {
    assert.notEqual(confirmKey(action, undefined), confirmKey(action, 'revoke'));
    assert.notEqual(confirmKey(action, undefined), confirmKey(action, 'delete'));
  }
});

/**
 * React's keyed-array rule for this shape: a new child reuses an existing fiber
 * when the key matches and the component type matches — and since #197 the cell
 * passes no key at all, so an unkeyed child reuses the fiber at its own index.
 * Returns the label of the old button whose fiber survived, or null when nothing
 * was reused. Either way the arm now has to survive on its own merits.
 */
function fiberSurvivesTransition(
  oldChildren: { label: string; identity: string; key: string | null; index: number }[],
  newChildren: { label: string; identity: string; key: string | null; index: number }[],
): string | null {
  for (const child of newChildren) {
    const prior = oldChildren.find((c) =>
      child.key === null ? c.index === child.index : c.key === child.key,
    );
    if (prior) return prior.label;
  }
  return null;
}

/** The cell's ConfirmButtons for one key, exactly as the page renders them:
 *  Revoke only while the key is live, Delete only when `keyDeletable` says so.
 *  (The cell's third child is a plain span — it holds no arm, so it is out of
 *  scope here.) */
function cellButtons(k: ApiKey, guard: string | undefined) {
  const out: { label: string; identity: string; key: string | null; index: number }[] = [];
  // Index positions of the cell's three children, holes included.
  if (!k.revoked_at) out.push({ label: 'Revoke', identity: confirmKey('revoke', guard), key: null, index: 0 });
  if (keyDeletable(k)) out.push({ label: 'Delete', identity: confirmKey('delete', guard), key: null, index: 1 });
  return out;
}

test('a live→revoked transition does not hand the armed Revoke to Delete', () => {
  const guard = undefined; // nothing in flight: the arm is purely local state
  const before = cellButtons(key(1), guard);
  // The very same key comes back revoked and unused (another tab revoked it, or
  // an admin did): Revoke is gone, Delete appeared in its place.
  const after = cellButtons(key(1, { revoked_at: '2026-12-02T10:00:00Z' }), guard);
  assert.deepEqual(
    before.map((c) => c.label),
    ['Revoke'],
    'a live row offers Revoke only',
  );
  assert.deepEqual(
    after.map((c) => c.label),
    ['Delete'],
    'the same row, now revoked, offers Delete only',
  );
  // Arm the Revoke, then let the transition land. React mounts a fresh button
  // here (the hole shift breaks index matching — see confirmFiber197.test.ts),
  // but the guarantee must not depend on that: whatever React does with the
  // fiber, the arm it carries is labelled for Revoke, so Delete renders armed
  // only if the two identities collide. Give confirmKey back its old
  // action-blind body and they do, and this dies with an armed Delete.
  assert.equal(
    fiberSurvivesTransition(before, after),
    null,
    'the hole shift was expected to break index matching here',
  );
  const carried = armFor(before[0].identity);
  assert.equal(
    isArmed(carried, after[0].identity),
    false,
    'Delete inherited the Revoke arm: it would render "Confirm?" one click from a permanent purge',
  );
});

// --- source pins on the page itself -----------------------------------------

test('both key-row ConfirmButtons derive their identity from confirmKey, per action', () => {
  assert.match(
    page,
    /identity=\{confirmKey\('revoke', pending\[`key-\$\{k\.id\}`\]\)\}/,
    'Revoke identifies itself with its own action namespace',
  );
  assert.match(
    page,
    /identity=\{confirmKey\('delete', pending\[`key-\$\{k\.id\}`\]\)\}/,
    'Delete identifies itself with its own action namespace',
  );
  // The bare guard value as an identity is what made the two collide; no
  // ConfirmButton in this page may go back to it, in this cell or the servers'
  // one. (#197: the React `key` is gone from these cells — the identity prop is
  // what keeps the arms apart now, so the check moved with it.)
  assert.doesNotMatch(
    page,
    /identity=\{pending\[/,
    'no ConfirmButton identifies itself with the bare guard value',
  );
});

test('a failed refresh after a key write uses the shared staleRefresh helper', () => {
  // Hand-rolled copies of the stale-refresh sentence drift, and their bare
  // `catch {}` throws the real error away (401 vs timeout vs 500 leaves no
  // trace). Settings/PeeringSection/AdminNotices already obey this; the key
  // page's three handlers now do too.
  assert.match(page, /import \{ useToast, staleRefresh \} from '\.\.\/components\/Toast'/);
  assert.match(page, /staleRefresh\(toast, 'Key revoked', e\)/);
  assert.match(page, /staleRefresh\(toast, 'Key deleted', e\)/);
  assert.match(page, /staleRefresh\(toast, 'Server removed', e\)/);
  assert.doesNotMatch(page, /could not be refreshed/, 'no hand-rolled copy survives');
  assert.doesNotMatch(page, /catch \{\s*\n\s*toast\.push\('error', '[^']+, but/, 'errors are passed on, not dropped');
});
