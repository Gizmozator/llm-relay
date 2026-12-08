// Source pins for the #181 follow-up (sweep 3). #181's second pass made the
// Servers row's Rotate token and Delete buttons `disabled={peerBusy(p.id)}`,
// which reads as "the row guard owns the buttons" but only gates the CLICK:
// ConfirmButton wires `disabled` to the <button disabled> attribute and nothing
// else, and its 3 s auto-disarm timer keeps running while the button is
// disabled. With a static key the fiber survives the guard landing, so the arm
// survives with it:
//
//   arm Rotate → click the row's enable Toggle (nothing pending yet, so it
//   passes) → peerBusy flips true, Rotate renders disabled but STILL ARMED →
//   the PATCH lands well under 3 s → the guard lifts and the button is live
//   again showing "Confirm?" → ONE click mints a token, skipping the two-step
//   gate #181 exists for. Delete was one click from permanently removing the
//   peer the same way.
//
// The fix folds the guard state into the key (confirmKey, the shared helper
// for exactly this — "disabled clears the button, not the arm"), so the button
// remounts unarmed when the guard lands. Pinned as a property, not a string: the
// key expressions are read out of the source and EVALUATED under both guard
// states, so a key that merely mentions the guard but ignores it fails too.
// Same seam as fedRowGuard181.test.ts (the runner has no DOM).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { confirmKey } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

// The Servers row's actions cell, anchored on the rotate call itself so the
// hub-connection cell above it (which also has an actions cell) cannot answer
// for it. Lazy: a missing shape must fail ONE test, not the whole file.
const actionsCell = (): string => {
  const at = fed.indexOf('rotate(p)');
  const start = fed.lastIndexOf('<td className="actions">', at);
  const end = fed.indexOf('</td>', at);
  assert.ok(at > 0 && start > 0 && end > at, 'the Servers row actions cell is still there to inspect');
  return fed.slice(start, end);
};

/** One ConfirmButton's own tag, addressed by its label. */
const buttonTag = (label: string): string => {
  const cell = actionsCell();
  const at = cell.indexOf(`label="${label}"`);
  assert.ok(at > 0, `the row still has a ${label} button`);
  const start = cell.lastIndexOf('<ConfirmButton', at);
  const end = cell.indexOf('/>', at);
  assert.ok(start > 0 && end > at, `the ${label} button tag is self-contained`);
  return cell.slice(start, end);
};

/** The `key={...}` expression of one button, brace-matched so a template
 *  literal inside the expression (`${p.id}`) does not end the capture early. */
const keyExpr = (label: string): string => {
  const tag = buttonTag(label);
  const at = tag.indexOf('key={');
  assert.ok(at >= 0, `the ${label} button still carries a key expression`);
  let depth = 0;
  for (let i = at + 4; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + 5, i);
    }
  }
  return assert.fail(`the ${label} button's key expression is balanced`) as never;
};

/**
 * Evaluate one button's key expression the way the render would: `confirmKey`
 * is the real helper, `peerBusy` is the row guard stubbed to one state, `p` is a
 * stand-in peer. A key that does not depend on the guard returns the same string
 * for both states — which is the bug, not a limitation of the harness.
 */
const evalKey = (expr: string, busy: boolean): string =>
  new Function('confirmKey', 'peerBusy', 'p', `return (${expr});`)(
    confirmKey,
    () => busy,
    { id: 7 },
  ) as string;

const LABELS = ['Rotate token', 'Delete'];

test('#181 an arm cannot outlive the row guard: both keys change when the guard lands', () => {
  // React reuses a fiber when the key and the component type match, and the arm
  // lives in that fiber. A key that is the same string before and after the
  // guard lands keeps the arm; a key that changes remounts the button and the
  // arm starts false. That is the whole property, and it is what the static
  // `peer-<id>-rotate` / `peer-<id>-delete` keys did not have.
  for (const label of LABELS) {
    const expr = keyExpr(label);
    const idle = evalKey(expr, false);
    const busy = evalKey(expr, true);
    assert.notEqual(idle, busy, `${label}: key ${idle} in both guard states — an arm made while idle survives the guard landing`);
  }
});

test('#181 the guard transition remounts both buttons (no fiber survives)', () => {
  // React's keyed-child rule, modelled: a new child reuses an old fiber only
  // when the key matches (every child here is a ConfirmButton, so the type
  // always matches). Both buttons render unconditionally, so the transition the
  // guard causes is idle→busy over the same two children.
  const oldChildren = LABELS.map((label) => ({ label, key: evalKey(keyExpr(label), false) }));
  const newChildren = LABELS.map((label) => ({ label, key: evalKey(keyExpr(label), true) }));
  const prior = new Map(oldChildren.map((c) => [c.key, c.label]));
  for (const child of newChildren) {
    assert.equal(
      prior.get(child.key),
      undefined,
      `${child.label} reused the fiber of ${String(prior.get(child.key))} when the guard landed — its arm survived`,
    );
  }
});

test('#181 the two arms stay disjoint in every guard state', () => {
  // The action prefix's job, unchanged by the guard fold: Rotate's arm must
  // never surface as an armed Delete (the #148 shape on the Keys page, where the
  // live→revoked swap handed an armed Revoke to Delete). Checked across the
  // cross-product so a guard-blind key cannot slip through either.
  for (const before of [false, true]) {
    for (const after of [false, true]) {
      const rotate = evalKey(keyExpr('Rotate token'), before);
      const del = evalKey(keyExpr('Delete'), after);
      assert.notEqual(rotate, del, `rotate(${before}) and delete(${after}) collide on ${rotate}`);
    }
  }
});

test('#181 the key reads the SAME guard the affordance reads', () => {
  // A key that changes on some other signal would remount at the wrong moment
  // and the hole would reopen quietly: the guard is `peerBusy(p.id)`, and the
  // same expression gates the click. If `disabled` is dropped, the affordance
  // disappears and this pin goes with it.
  for (const label of LABELS) {
    const tag = buttonTag(label);
    assert.match(tag, /disabled=\{peerBusy\(p\.id\)\}/, `${label} is still gated by the row guard`);
    assert.match(
      keyExpr(label),
      /peerBusy\(p\.id\)/,
      `${label}'s key is derived from the row guard, not from a constant`,
    );
  }
});

test('#181 the guard fold goes through the shared confirmKey helper', () => {
  // One home for the rule (keyRows.ts): the Keys page and this row must not grow
  // two spellings of "arm dies with the guard", or only one of them gets fixed.
  for (const [label, action] of [
    ['Rotate token', 'rotate'],
    ['Delete', 'delete'],
  ] as const) {
    assert.match(
      keyExpr(label),
      new RegExp(`^confirmKey\\('${action}',`),
      `${label} keys itself through confirmKey('${action}, <guard>)`,
    );
  }
  assert.equal(
    (fed.match(/confirmKey\(/g) ?? []).length,
    2,
    'exactly the two armable buttons in this cell derive their key from confirmKey',
  );
});
