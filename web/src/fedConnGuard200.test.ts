// Source pins for #200: the hub-connection row's Delete was the one
// ConfirmButton on the Federation page with no in-flight guard to fold. The
// peer rows got theirs in #181 (`withPending` + `peerBusy` + the guard riding
// the identity); this row had `pendingTags.has(`conn-${c.id}`)` wired to its
// enable Toggle only, and the delete never went through `withPending` at all.
// So:
//
//  - arm → confirm → arm → confirm inside the 3 s window fired a second
//    `adminDeleteConn` before `conns.reload()` had removed the row, and the
//    second one toasted an error over a connection that was already gone;
//  - the enable PATCH and the delete could be in flight on one row at once, so
//    the PATCH landed on a deleted connection and toasted after a successful
//    delete — the exact shape `peerBusy` was introduced for (#181);
//  - the identity named only the connection id, a constant for the button's
//    whole life, so there was no transition that could invalidate an arm.
//
// The fix is the peer rows' three-part shape, not a fourth variant: the action
// runs inside the row guard under its own namespaced tag, `disabled` and the
// identity both read that guard, and the refresh is awaited inside the guarded
// action so the guard spans mutation + refresh (fedGuardSpan181.test.ts).
//
// Same seam as fedRowGuard181 / fedArmGuard181: the runner has no DOM, so the
// wiring is pinned at source and the identity is EVALUATED under both guard
// states — a guard-blind identity returns the same string twice, which is the
// bug rather than a limitation of the harness.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, IDLE_ARM, isArmed } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

// The hub-connection row's actions cell, anchored on the delete call itself so
// the Servers cell below it (which also has an actions cell and a Delete)
// cannot answer for it. Lazy: a missing shape must fail ONE test, not the file.
const connActionsCell = (): string => {
  const at = fed.indexOf('removeConn(c)');
  const start = fed.lastIndexOf('<td className="actions">', at);
  const end = fed.indexOf('</td>', at);
  assert.ok(at > 0 && start > 0 && end > at, 'the hub-connection actions cell is still there to inspect');
  return fed.slice(start, end);
};

/** One ConfirmButton's own tag inside that cell, addressed by its label. */
const connButtonTag = (label: string): string => {
  const cell = connActionsCell();
  const at = cell.indexOf(`label="${label}"`);
  assert.ok(at > 0, `the hub-connection row still has a ${label} button`);
  const start = cell.lastIndexOf('<ConfirmButton', at);
  const end = cell.indexOf('/>', at);
  assert.ok(start > 0 && end > at, `the ${label} button tag is self-contained`);
  return cell.slice(start, end);
};

/** The `identity={...}` expression, brace-matched so `${c.id}` cannot end it. */
const identityExpr = (): string => {
  const tag = connButtonTag('Delete');
  const at = tag.indexOf('identity={');
  assert.ok(at >= 0, 'the Delete button still carries an identity expression');
  let depth = 0;
  for (let i = at + 9; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + 10, i);
    }
  }
  return assert.fail("the Delete button's identity expression is balanced") as never;
};

/** Evaluate the identity the way the row renders it: the row guard stubbed to
 *  one state, `c` a stand-in connection. */
const evalIdentity = (busy: boolean): string =>
  new Function('confirmKey', 'connRowBusy', 'c', `return (${identityExpr()});`)(
    confirmKey,
    () => busy,
    { id: 7 },
  ) as string;

/** The row guard's own definition. */
const guardSrc = (): string => {
  const at = fed.indexOf('const connRowBusy = ');
  assert.ok(at > 0, 'the hub-connection row guard is still there to inspect');
  const end = fed.indexOf(';', at);
  assert.ok(end > at, 'the row guard still ends with a semicolon');
  return fed.slice(at, end);
};

/** The delete action's full source, brace-matched from its declaration. */
const removeConnBody = (): string => {
  const at = fed.indexOf('const removeConn = async (c: HubConnection) => {');
  assert.ok(at > 0, 'removeConn is still an async row action');
  let depth = 0;
  for (let i = fed.indexOf('{', at); i < fed.length; i++) {
    if (fed[i] === '{') depth += 1;
    else if (fed[i] === '}') {
      depth -= 1;
      if (depth === 0) return fed.slice(at, i + 1);
    }
  }
  return assert.fail('the removeConn body is balanced') as never;
};

test('#200 the hub-connection delete runs inside the row guard', () => {
  // withPending's check-then-set is synchronous, so routing the action through
  // it is what makes a double confirm impossible rather than unlikely: the
  // second confirm cannot start a second DELETE whatever it did to the arm.
  assert.match(
    connButtonTag('Delete'),
    /onConfirm=\{\(\) => withPending\(`conn-\$\{c\.id\}-delete`, \(\) => removeConn\(c\)\)\}/,
    'delete goes through withPending under its own namespaced tag',
  );
  assert.match(connButtonTag('Delete'), /disabled=\{connRowBusy\(c\.id\)\}/);
});

test('#200 the enable PATCH and the delete cannot be in flight on the same row', () => {
  // The tags stay separate (the toggle keeps its own), so the exclusion is the
  // affordance: the guard reads BOTH tags and every control on the row reads
  // the guard. A PATCH that lands after the delete toasts over a connection
  // that is already gone — the #181 outcome, one row up.
  const guard = guardSrc();
  for (const tag of ['`conn-${id}`', '`conn-${id}-delete`']) {
    assert.ok(guard.includes(`pendingTags.has(${tag})`), `the guard reads the ${tag} tag`);
  }
  // The Toggle lives in its own <td> (the Enabled column), so this reads the
  // whole file: every control on the row consults the guard. Sweep 6 added the
  // Edit button — it was the one that stayed live through its own delete, so the
  // count is three now and the point of counting it is that a fourth control
  // cannot be added without it.
  assert.equal(
    (fed.match(/disabled=\{connRowBusy\(c\.id\)\}/g) ?? []).length,
    3,
    'the enable Toggle, the Edit button and the Delete go inert together',
  );
  const toggle = (() => {
    const at = fed.indexOf('ariaLabel={`Enable hub connection');
    assert.ok(at > 0, 'the row still has its enable toggle');
    const start = fed.lastIndexOf('<Toggle', at);
    const end = fed.indexOf('/>', at);
    assert.ok(start > 0 && end > at, 'the toggle tag is self-contained');
    return fed.slice(start, end);
  })();
  assert.match(toggle, /disabled=\{connRowBusy\(c\.id\)\}/, 'the toggle reads the row guard, not just its own tag');
  assert.match(
    toggle,
    /onChange=\{\(v\) => withPending\(`conn-\$\{c\.id\}`, \(\) => patchConn\(c, v\)\)\}/,
    'the enable toggle keeps its own tag untouched',
  );
  assert.equal(
    (fed.match(/withPending\(`conn-/g) ?? []).length,
    2,
    'exactly the enable toggle + the delete hold conn tags — nothing else may claim one',
  );
});

test('#200 an arm cannot outlive the row guard: the identity changes when it lands', () => {
  const idle = evalIdentity(false);
  const busy = evalIdentity(true);
  assert.notEqual(
    idle,
    busy,
    `identity ${idle} in both guard states — an arm made while idle survives the guard landing`,
  );
  // …and it is the same arm-death rule the peer rows obey, not a local spelling.
  assert.match(identityExpr(), /^confirmKey\('delete',/);
  assert.match(identityExpr(), /connRowBusy\(c\.id\)/, 'the identity reads the row guard');
  assert.equal(isArmed(armFor(idle), busy), false, 'an arm made while idle is inert under the guard');
  assert.equal(isArmed(armFor(busy), idle), false, 'and an arm made under the guard is inert once it lifts');
  // The unarmed identity must not collide with the Servers cell's rotate arm.
  assert.notEqual(idle, confirmKey('rotate', undefined));
  assert.notEqual(busy, confirmKey('rotate', 'busy'));
});

test('#200 an arm made while idle is gone, not merely hidden, when the guard lifts', () => {
  // The round trip the #197 component enforces (a disabled button holds no arm
  // and the record is cleared when the identity changes). Pinned here through
  // the identity strings the row actually produces: idle → busy → idle must end
  // unarmed, or the guard lifting hands back "Confirm?" one click from a DELETE.
  const idle = evalIdentity(false);
  const busy = evalIdentity(true);
  let arm = IDLE_ARM;
  assert.equal(isArmed(arm, idle), false, 'the button starts unarmed');
  arm = armFor(idle);
  assert.equal(isArmed(arm, idle), true, 'the first click arms it');
  assert.equal(isArmed(arm, busy), false, 'the guard lands and the arm is inert');
  // ConfirmButton writes IDLE_ARM back when the identity changes, so what the
  // guard lifting hands the row is the reset record, not the idle arm: an arm
  // that was merely hidden would come back here as "Confirm?", one click from a
  // DELETE with no second confirm spent (#181's outcome).
  arm = IDLE_ARM;
  assert.equal(isArmed(arm, idle), false, 'the reset state arms nothing');
});

test('#200 the delete holds the row guard across the refresh', () => {
  // The other half of #181's contract, which this row never had: `reload()`
  // only bumps a nonce and returns, so the guard would release while the
  // deleted connection was still on screen and re-enabled.
  const body = removeConnBody();
  const awaited = body.indexOf('await conns.reloadAsync()');
  assert.ok(awaited > 0, 'removeConn() must await the connections re-read, not fire reload() and resolve');
  assert.doesNotMatch(body, /conns\.reload\(\)/, 'removeConn() must not fire conns.reload() and forget it');
  assert.ok(
    body.indexOf("toast.push('success'") > awaited,
    'the success toast waits for the refresh, so a stale table never reads as a clean delete',
  );
  assert.match(body, /staleRefresh\(toast, `Hub “\$\{connLabel\(c\)\}” removed`, e\)/, 'a failed re-read is a stale view, not a failed mutation');
  assert.match(body, /settings\.reload\(\)/, 'the settings panel is still refreshed after a delete');
  assert.ok(
    body.indexOf('settings.reload()') < awaited,
    'the other list is fired as soon as the delete lands, so a failed re-read cannot strand it',
  );
});
