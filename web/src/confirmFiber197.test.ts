// Ticket #197 — the hazard, reproduced before it is fixed.
//
// `ConfirmButton` keeps its arm in its own fiber, so "which action is armed"
// is only ever as good as "which fiber is this", and a fiber is whatever React
// decided to reuse. This file models that decision and shows it handing one
// action's arm to another. It is the fail-first half of #197: the pin in
// confirmIdentity197.test.ts asserts the component can no longer do what the
// last three tests here show it can.
//
// The model is React's rule, read off react-dom 19.3.1
// (react-dom/cjs/react-dom-client.development.js):
//
//   - `createChild` returns null for a `false`/`null` child, so a hole left by
//     `{cond && <X/>}` creates NO fiber — but every element keeps the index it
//     had in the children array (`placeChild` assigns `fiber.index = newIdx`).
//   - `reconcileChildrenArray` first walks old and new children in step
//     (`updateSlot`): a new element matches the old fiber when
//     `newChild.key === oldFiber.key` — and both being null is a match, which
//     is what "unkeyed children match by index" means.
//   - When that walk stops, the rest is looked up in `mapRemainingChildren`,
//     keyed by `child.key` when it has one and by `child.index` when it does
//     not, and `updateElement` reuses the fiber it finds if
//     `current.elementType === element.type` — same component, same fiber,
//     same `useState` cells. Otherwise it mounts a fresh one.
//
// So the rule this file encodes is: a new child reuses an old fiber when it is
// keyed and a key matches, or when it is unkeyed and an old fiber sits at the
// same index — and only when the component type is the same. Every child of a
// ConfirmButton cell IS a ConfirmButton, so the type always matches here.
import test from 'node:test';
import assert from 'node:assert/strict';

/** One child of a cell: a ConfirmButton (named by its label) or a hole. */
type CellChild = { label: string; key: string | null } | null;

/** A fiber React kept across the transition: the label of the button whose
 *  arm it carries, and the label of the button it now renders. `now !== was`
 *  is the handoff; `now === was` is the same button keeping its own arm. */
type Reuse = { now: string; was: string };

/**
 * Reconcile one cell: `oldChildren` is what rendered before the transition,
 * `newChildren` after. Returns every button whose fiber survived from another
 * button — `now !== was` is a stranger's arm, `now === was` the same button
 * keeping its own across a transition that did not change the cell's shape.
 */
function reconcile(oldChildren: CellChild[], newChildren: CellChild[]): Reuse[] {
  // Holes create no fiber; elements keep their array index (createChild +
  // placeChild in the source above).
  const fibres = oldChildren.flatMap((c, i) => (c ? [{ ...c, index: i }] : []));
  const byIndex = new Map<number, { label: string; index: number }>();
  const byKey = new Map<string, { label: string; index: number }>();
  for (const f of fibres) {
    if (f.key === null) byIndex.set(f.index, f);
    else byKey.set(f.key, f);
  }
  const reuses: Reuse[] = [];
  newChildren.forEach((child, i) => {
    if (!child) return;
    // updateSlot / updateFromMap: keyed children are looked up by key,
    // unkeyed ones by index. A hit is a fiber reuse (same component type).
    const prior = child.key === null ? byIndex.get(i) : byKey.get(child.key);
    if (prior) reuses.push({ now: child.label, was: prior.label });
  });
  return reuses;
}

/** The reuses that matter for #148: a fiber that changed hands. */
const handoffs = (oldChildren: CellChild[], newChildren: CellChild[]): Reuse[] =>
  reconcile(oldChildren, newChildren).filter((r) => r.now !== r.was);

/**
 * What ConfirmButton does with a reused fiber today (`ui.tsx`: `const [armed,
 * setArmed] = useState(false)`): the arm is an unlabelled boolean, so a fiber
 * that survives keeps it and the button that inherits the fiber renders it.
 * Returns the label of the button that shows "Confirm?" without being clicked.
 */
function armedAfterTransition(
  oldChildren: CellChild[],
  newChildren: CellChild[],
  armedBefore: string,
): string | null {
  const before = oldChildren.find((c) => c?.label === armedBefore);
  assert.ok(before, `${armedBefore} was not in the cell to arm`);
  for (const handoff of reconcile(oldChildren, newChildren)) {
    if (handoff.was === armedBefore) return handoff.now;
  }
  return null;
}

// The Keys page's cell (#148): Revoke renders while the key is live, Delete
// once it is revoked and unused, and a third span when it is kept for usage
// history — so exactly one of the two buttons is ever in the cell, and a
// live→revoked reload is the transition `[Revoke, -, -]` → `[-, Delete, -]`.
const LIVE: CellChild[] = [{ label: 'Revoke', key: 'idle' }, null, null];
const REVOKED: CellChild[] = [null, { label: 'Delete', key: 'idle' }, null];

test('#148 shape: a shared key hands the armed Revoke fiber to Delete', () => {
  // This is the bug #148 fixed by namespacing the key per action, kept here as
  // the model's positive control: if this ever reports no handoff, the model
  // has stopped seeing handoffs at all and every other test in this file is
  // vacuous.
  assert.deepEqual(handoffs(LIVE, REVOKED), [{ now: 'Delete', was: 'Revoke' }]);
  assert.equal(
    armedAfterTransition(LIVE, REVOKED, 'Revoke'),
    'Delete',
    'an armed Revoke surfaced as an armed Delete',
  );
});

test('#197 an unkeyed same-slot conditional hands its arm over too', () => {
  // The shape a cell gets when someone writes the pair as one slot instead of
  // two holes — `{live ? <Revoke/> : <Delete/>}` — which is what "unkeyed"
  // really costs: one slot, two actions, and React matches them by index with
  // no key to tell them apart. No key was forgotten here; there was no key to
  // write.
  const live: CellChild[] = [{ label: 'Revoke', key: null }];
  const revoked: CellChild[] = [{ label: 'Delete', key: null }];
  assert.deepEqual(handoffs(live, revoked), [{ now: 'Delete', was: 'Revoke' }]);
  assert.equal(
    armedAfterTransition(live, revoked, 'Revoke'),
    'Delete',
    'the reused fiber carried the Revoke arm onto the Delete button',
  );
});

test('#197 a guard landing reuses both buttons, so an arm made before it survives', () => {
  // The #181 hole, and the reason folding the guard into the key was needed:
  // the cell does not change shape at all, so both fibers survive and the arm
  // made while idle is still armed when the guard lifts.
  const idle: CellChild[] = [
    { label: 'Rotate token', key: null },
    { label: 'Delete', key: null },
  ];
  assert.deepEqual(reconcile(idle, idle), [
    { now: 'Rotate token', was: 'Rotate token' },
    { now: 'Delete', was: 'Delete' },
  ]);
  assert.deepEqual(handoffs(idle, idle), [], 'nothing changed hands — same buttons, same fibers');
  assert.equal(
    armedAfterTransition(idle, idle, 'Rotate token'),
    'Rotate token',
    'the same button kept its arm across the guard landing',
  );
});

test('#197 the nuance: a hole shifting an unkeyed cell does NOT hand off', () => {
  // Worth pinning because the ticket's wording says unkeyed siblings always
  // match by index, and they do not: `{cond && <X/>}` renders `false`, which
  // creates no fiber, and the fallback pass looks an unkeyed child up by its
  // index in the NEW array — so the shifted Delete finds nothing at index 1
  // and mounts fresh. Two conditional buttons in one cell are only dangerous
  // when they share a key or share a slot.
  const live: CellChild[] = [{ label: 'Revoke', key: null }, null, null];
  const revoked: CellChild[] = [null, { label: 'Delete', key: null }, null];
  assert.deepEqual(reconcile(live, revoked), []);
  assert.equal(armedAfterTransition(live, revoked, 'Revoke'), null);
});
