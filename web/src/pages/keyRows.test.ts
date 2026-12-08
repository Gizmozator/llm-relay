// Node's built-in test runner over the My keys list policy (#148): revoked keys
// sink below the live ones, hidden-by-default never reads as lost, and the
// delete affordance follows the server's has_usage verdict. Pure logic first,
// then source-level pins on Keys.tsx (no DOM harness here — the same seam as
// MyServers.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { confirmKey } from '../components/confirm.ts';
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

// --- the ConfirmButton key namespace (#148 review) ---------------------------
// Revoke and Delete live in the same cell and exactly one of them renders, so a
// live→revoked transition hands React `[Revoke, -, -]` and asks for `[-, Delete, -]`.
// React matches children of the same array by key, and a key match with the same
// component type makes it REUSE the old fiber rather than mount a new one — so a
// shared key namespace carries the Revoke's `armed` state onto the Delete button.
// That is one click from a permanent purge, and it is reachable without the user
// touching Delete: arm Revoke, then let a concurrent reload (another tab, or the
// fire-and-forget keys.reload() after a create) bring the row back revoked.
//
// The tests below pin the invariant the fix rests on. There is no DOM harness in
// this suite (node --test only, same seam as MyServers.test.ts), so the
// reconciliation itself is modelled by the small matcher under
// `fiberSurvivesTransition` — it encodes the rule above, and the mutation proof
// in the ticket report shows the assertion is load-bearing: give confirmKey back
// its old action-blind body and the model reports the fiber as reused.

/** Every guard value the row's pending map can hold for a key row. */
const GUARDS = [undefined, 'create', 'revoke', 'rotate', 'delete'];

/** Every action that arms a ConfirmButton through confirmKey. The servers cell
 *  gained 'rotate' in #180, so the disjointness rule has to cover it too. */
const ACTIONS = ['revoke', 'delete', 'rotate'] as const;

test('Revoke and Delete can never be handed the same React key', () => {
  // The whole fix in one line: for every guard state, the two actions in the
  // cell must produce different keys — otherwise React may match them.
  for (const guard of GUARDS) {
    assert.notEqual(
      confirmKey('revoke', guard),
      confirmKey('delete', guard),
      `revoke and delete collide on guard ${String(guard)}`,
    );
  }
});

test('the key namespace is injective over (action, guard)', () => {
  // Stronger than pairwise: no two distinct (action, guard) pairs share a key,
  // so a fiber can never be handed to a different action OR survive a change of
  // guard — which is the remount the key was added for in the first place.
  const seen = new Map<string, string>();
  for (const action of ACTIONS) {
    for (const guard of GUARDS) {
      const key = confirmKey(action, guard);
      const owner = `${action}/${String(guard)}`;
      const prior = seen.get(key);
      assert.equal(prior, undefined, `${key} claimed by ${prior} and ${owner}`);
      seen.set(key, owner);
    }
  }
  assert.equal(seen.size, ACTIONS.length * GUARDS.length, 'every pair produced its own key');
});

test('a guard that lands mid-arm still remounts the button', () => {
  // The original purpose of the key, kept intact by the prefix: an arm made
  // before the row guard arrived must not survive it.
  for (const action of ACTIONS) {
    assert.notEqual(confirmKey(action, undefined), confirmKey(action, 'revoke'));
    assert.notEqual(confirmKey(action, undefined), confirmKey(action, 'delete'));
  }
});

/**
 * React's keyed-array rule for this shape: a new child reuses an existing fiber
 * only when the key matches and the component type matches. Returns the label of
 * the old button whose fiber survived the transition, or null when nothing was
 * reused (a fresh mount, so `armed` starts false).
 */
function fiberSurvivesTransition(
  oldChildren: { label: string; key: string }[],
  newChildren: { label: string; key: string }[],
): string | null {
  const byKey = new Map(oldChildren.map((c) => [c.key, c]));
  for (const child of newChildren) {
    const prior = byKey.get(child.key);
    // Same type here means the same component: every cell child is a
    // ConfirmButton, so a key match is a reuse.
    if (prior) return prior.label;
  }
  return null;
}

/** The cell's ConfirmButtons for one key, exactly as the page renders them:
 *  Revoke only while the key is live, Delete only when `keyDeletable` says so.
 *  (The cell's third child is a plain span — it holds no arm, so it is out of
 *  scope here.) */
function cellButtons(k: ApiKey, guard: string | undefined): { label: string; key: string }[] {
  const out: { label: string; key: string }[] = [];
  if (!k.revoked_at) out.push({ label: 'Revoke', key: confirmKey('revoke', guard) });
  if (keyDeletable(k)) out.push({ label: 'Delete', key: confirmKey('delete', guard) });
  return out;
}

test('a live→revoked transition does not hand the armed Revoke fiber to Delete', () => {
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
  assert.equal(
    fiberSurvivesTransition(before, after),
    null,
    'React reused the Revoke fiber: Delete would render already armed',
  );
});

// --- source pins on the page itself -----------------------------------------

test('both key-row ConfirmButtons derive their key from confirmKey, per action', () => {
  assert.match(
    page,
    /key=\{confirmKey\('revoke', pending\[`key-\$\{k\.id\}`\]\)\}/,
    'Revoke keys off its own action namespace',
  );
  assert.match(
    page,
    /key=\{confirmKey\('delete', pending\[`key-\$\{k\.id\}`\]\)\}/,
    'Delete keys off its own action namespace',
  );
  // The bare guard value as a key is what made the two collide; no ConfirmButton
  // in this page may go back to it, in this cell or the servers' one.
  assert.doesNotMatch(
    page,
    /key=\{pending\[/,
    'no ConfirmButton keys off the bare guard value',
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
