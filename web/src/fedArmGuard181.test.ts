// Source pins for the #181 follow-up (sweep 3), re-pointed at #197's mechanism.
// #181's second pass made the Servers row's Rotate token and Delete buttons
// `disabled={peerBusy(p.id)}`, which reads as "the row guard owns the buttons"
// but only gates the CLICK: ConfirmButton wires `disabled` to the <button
// disabled> attribute and nothing else, and its 3 s auto-disarm timer keeps
// running while the button is disabled. With a static key the fiber survives the
// guard landing, so the arm survives with it:
//
//   arm Rotate → click the row's enable Toggle (nothing pending yet, so it
//   passes) → peerBusy flips true, Rotate renders disabled but STILL ARMED →
//   the PATCH lands well under 3 s → the guard lifts and the button is live
//   again showing "Confirm?" → ONE click mints a token, skipping the two-step
//   gate #181 exists for. Delete was one click from permanently removing the
//   peer the same way.
//
// The property is unchanged: an arm must not outlive the guard that was supposed
// to stop it. What changed in #197 is who enforces it. The guard used to be
// folded into the React `key` so the button remounted when the guard landed;
// now ConfirmButton labels the arm with the identity it was armed for and
// renders armed only while that label matches the `identity` prop, so the guard
// rides the identity and the arm goes inert the moment it changes — no remount
// required, and no dependence on a call site remembering to key anything. These
// pins moved from `key={…}` to `identity={…}` with it, and each still evaluates
// the real expression under both guard states: a guard-blind identity fails
// exactly as a guard-blind key did.
//
// Same seam as fedRowGuard181.test.ts (the runner has no DOM).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, isArmed } from './components/confirm.ts';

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

/** The `identity={...}` expression of one button, brace-matched so a template
 *  literal inside the expression (`${p.id}`) does not end the capture early. */
const identityExpr = (label: string): string => {
  const tag = buttonTag(label);
  const at = tag.indexOf('identity={');
  assert.ok(
    at >= 0,
    `the ${label} button still carries an identity expression (#197: the identity is what an arm is labelled with)`,
  );
  let depth = 0;
  for (let i = at + 9; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + 10, i);
    }
  }
  return assert.fail(`the ${label} button's identity expression is balanced`) as never;
};

/**
 * Evaluate one button's identity expression the way the render would:
 * `confirmKey` is the real helper, `peerBusy` is the row guard stubbed to one
 * state, `p` is a stand-in peer. An identity that does not depend on the guard
 * returns the same string for both states — which is the bug, not a limitation
 * of the harness.
 */
const evalIdentity = (expr: string, busy: boolean): string =>
  new Function('confirmKey', 'peerBusy', 'p', `return (${expr});`)(
    confirmKey,
    () => busy,
    { id: 7 },
  ) as string;

const LABELS = ['Rotate token', 'Delete'];

test('#181 an arm cannot outlive the row guard: both identities change when the guard lands', () => {
  // The arm is labelled with the identity of the render that armed it, so an
  // identity that is the same string before and after the guard lands keeps the
  // arm; one that changes makes the arm inert. That is the whole property, and
  // it is what a static identity would not have.
  for (const label of LABELS) {
    const expr = identityExpr(label);
    const idle = evalIdentity(expr, false);
    const busy = evalIdentity(expr, true);
    assert.notEqual(idle, busy, `${label}: identity ${idle} in both guard states — an arm made while idle survives the guard landing`);
  }
});

test('#181 an arm made while idle is inert once the guard lands', () => {
  // The property as the component sees it: arm under the idle identity, the
  // guard lands, the same button renders with the busy identity and is not
  // armed — even though React reused its fiber (the cell does not change
  // shape, so it does). This is the assertion the old "the guard transition
  // remounts both buttons" pin stood in for; the remount is gone, the guarantee
  // is not.
  for (const label of LABELS) {
    const expr = identityExpr(label);
    const armed = armFor(evalIdentity(expr, false));
    assert.equal(
      isArmed(armed, evalIdentity(expr, true)),
      false,
      `${label} was still armed after the guard landed — one click from firing it with no second confirm`,
    );
    // …and arming under the guard does not fit the button once the guard lifts.
    assert.equal(isArmed(armFor(evalIdentity(expr, true)), evalIdentity(expr, false)), false);
  }
});

test('#181 the two arms stay disjoint in every guard state', () => {
  // The action prefix's job, unchanged by the guard fold: Rotate's arm must
  // never surface as an armed Delete (the #148 shape on the Keys page, where the
  // live→revoked swap handed an armed Revoke to Delete). Checked across the
  // cross-product so a guard-blind identity cannot slip through either.
  for (const before of [false, true]) {
    for (const after of [false, true]) {
      const rotate = evalIdentity(identityExpr('Rotate token'), before);
      const del = evalIdentity(identityExpr('Delete'), after);
      assert.notEqual(rotate, del, `rotate(${before}) and delete(${after}) collide on ${rotate}`);
    }
  }
});

test('#181 the identity reads the SAME guard the affordance reads', () => {
  // An identity that changed on some other signal would disarm at the wrong
  // moment and the hole would reopen quietly: the guard is `peerBusy(p.id)`, and
  // the same expression gates the click. If `disabled` is dropped, the
  // affordance disappears and this pin goes with it.
  for (const label of LABELS) {
    const tag = buttonTag(label);
    assert.match(tag, /disabled=\{peerBusy\(p\.id\)\}/, `${label} is still gated by the row guard`);
    assert.match(
      identityExpr(label),
      /peerBusy\(p\.id\)/,
      `${label}'s identity is derived from the row guard, not from a constant`,
    );
  }
});

test('#181 the guard fold goes through the shared confirmKey helper', () => {
  // One home for the rule (components/confirm.ts, beside ConfirmButton since
  // #197): this row and the Keys page must not grow two spellings of "arm dies
  // with the guard", or only one of them gets fixed.
  for (const [label, action] of [
    ['Rotate token', 'rotate'],
    ['Delete', 'delete'],
  ] as const) {
    assert.match(
      identityExpr(label),
      new RegExp(`^confirmKey\\('${action}',`),
      `${label} identifies itself through confirmKey('${action}, <guard>)`,
    );
  }
  assert.equal(
    (actionsCell().match(/confirmKey\(/g) ?? []).length,
    2,
    'exactly the two armable buttons in this cell derive their identity from confirmKey — nothing else in the cell may hand-roll one',
  );
  // The hub-connection row's Delete joined the helper in #197 (it names its
  // connection in its identity), so the file's total is three: two here, one
  // there. A fourth confirmKey( means a new armable button — fine; a hand-rolled
  // identity string next to these is what this pin is guarding against.
  assert.equal(
    (fed.match(/confirmKey\(/g) ?? []).length,
    3,
    'the Servers cell pair plus the hub-connection Delete are the only confirmKey users on this page',
  );
});
