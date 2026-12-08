// Source pins for the #181 follow-up (sweep 3), re-pointed at #197's mechanism.
// Sweep 5 added the peering page's Kick button at the bottom: the same property,
// with a guard the identity had never been told about.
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
// now ConfirmButton labels the arm with the identity it was armed for, renders
// armed only while that label matches the `identity` prop, and CLEARS the record
// when the identity changes — so the guard rides the identity and the arm is
// destroyed the moment it changes, not merely hidden until it comes back. No
// remount is required, and no call site has to remember to key anything. These
// pins moved from `key={…}` to `identity={…}` with it, and each still evaluates
// the real expression under both guard states: a guard-blind identity fails
// exactly as a guard-blind key did.
//
// Same seam as fedRowGuard181.test.ts (the runner has no DOM), plus one step up:
// the round-trip pin below runs ConfirmButton's OWN arm state machine — the
// statements between its `useState` and its `armed` derivation, read out of
// ui.tsx and evaluated against a fake `useState` — because "inert while the
// guard is down" and "gone once the guard lifts" are the same thing to a test
// that only ever renders one guard state.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { armFor, confirmKey, IDLE_ARM, isArmed, isIdle, type ArmRecord } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');
const ui = src('./components/ui.tsx');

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
  // The weaker half of the property, stated as what it actually proves: arm
  // under the idle identity, the guard lands, the same button renders with the
  // busy identity and is not armed — even though React reused its fiber (the
  // cell does not change shape, so it does). This is only INERTNESS WHILE THE
  // GUARD IS DOWN: it says nothing about what the button shows once the guard
  // lifts, and an arm that is merely hidden passes it. The round-trip pin below
  // is the one that stands in for the old "the guard transition remounts both
  // buttons" guarantee.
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

// --- the component's own arm state machine -----------------------------------

/**
 * ConfirmButton's arm logic between its `useState` and its `armed` derivation,
 * read out of ui.tsx and evaluated rather than restated: the arm record, the
 * render-phase reset, and the derivation, run against a fake `useState` so a
 * test can render the same fiber several times with different identities. A
 * component that drops the reset, or moves it into an effect (which lands after
 * paint and so leaves the window open), dies here instead of in a hand-written
 * model of what the component is assumed to do.
 *
 * `disabled` is a parameter of the fake render for the same reason `identity`
 * is: the render-phase disarm (#197 sweep) reads it, and a harness that could
 * only ever render an enabled button cannot see the rule at all.
 *
 * The auto-disarm effect is deliberately NOT run: no timer expires inside a
 * simulated render, which is exactly the #181 case — the PATCH lands well under
 * ARM_WINDOW_MS. The timer's own behaviour is pinned in confirmIdentity197.test.ts.
 */
const armMachine = (): (() => Fibre) => {
  const start = ui.indexOf('const [arm, setArm] = useState<ArmRecord>(IDLE_ARM);');
  assert.ok(
    start > 0,
    'ConfirmButton still keeps its arm in an ArmRecord useState — the extraction that runs the real arm logic (#197)',
  );
  const derived = ui.indexOf('const armed = ', start);
  assert.ok(derived > start, 'ConfirmButton still derives `armed` in its body (#197)');
  const end = ui.indexOf(';', derived);
  // The only TypeScript left in the slice is the useState type argument.
  const body = ui.slice(start, end + 1).replace('useState<ArmRecord>', 'useState');
  assert.ok(
    /setArm\(armFor\(identity\)\);/.test(ui),
    'arming still labels the record with the identity being rendered (#197)',
  );
  let run: (
    useState: (init: unknown) => [unknown, (next: unknown) => void],
    identity: string,
    disabled: boolean,
    idle: ArmRecord,
    derive: (arm: ArmRecord, identity: string) => boolean,
    idleP: (arm: ArmRecord) => boolean,
    toast: () => unknown,
  ) => boolean;
  try {
    run = new Function(
      'useState',
      'identity',
      'disabled',
      'IDLE_ARM',
      'isArmed',
      'isIdle',
      'useToast',
      `${body}\nreturn armed;`,
    ) as typeof run;
  } catch (e) {
    return assert.fail(`ConfirmButton's arm state is no longer plain JS between its useState and its derivation: ${String(e)}`) as never;
  }
  const armOnClick = new Function('setArm', 'identity', 'armFor', 'setArm(armFor(identity));') as (
    setArm: (next: unknown) => void,
    identity: string,
    armFor: (identity: string) => ArmRecord,
  ) => void;

  return () => {
    const slots: unknown[] = [];
    let cursor = 0;
    let renderPhase = false;
    let setArm = (_next: unknown): void => assert.fail('no render has run yet');
    const useState = (init: unknown): [unknown, (next: unknown) => void] => {
      if (cursor >= slots.length) slots.push(init);
      const slot = cursor;
      cursor += 1;
      const set = (next: unknown): void => {
        slots[slot] = next;
        renderPhase = true;
      };
      if (slot === 0) setArm = set;
      return [slots[slot], set];
    };
    const fibre: Fibre = {
      render(identity: string, disabled = false): boolean {
        for (let pass = 0; pass < 8; pass++) {
          renderPhase = false;
          cursor = 0;
          const armed = run(
            useState,
            identity,
            disabled,
            IDLE_ARM,
            isArmed,
            isIdle,
            () => ({ push: () => {} }),
          );
          if (!renderPhase) return armed;
        }
        throw new Error('ConfirmButton never settles: its render-phase update re-renders forever');
      },
      click(identity: string): void {
        // The arming branch of the real onClick (the button is unarmed here, so
        // the confirming branch — setArm(IDLE_ARM) — is not the one under test).
        armOnClick(setArm, identity, armFor);
      },
    };
    return fibre;
  };
};

interface Fibre {
  /**
   * One render with `identity` and (default false) `disabled`; returns what the
   * component computed for `armed`.
   */
  render(identity: string, disabled?: boolean): boolean;
  /** The first click, which arms the button for `identity`. */
  click(identity: string): void;
}

test('#181 an arm made while idle is GONE when the guard lifts, not merely hidden', () => {
  // The full #181 sequence, rendered: arm Rotate while the row is idle → the
  // enable Toggle lands the guard (the button renders unarmed and disabled) →
  // the PATCH finishes inside the 3 s window → the guard lifts and the identity
  // is the same string it was before. If the arm was only made inert by the
  // derivation, the record is still in the fiber and comes back with the
  // identity — "Confirm?" with no second click spent, one click from minting a
  // token. The old remount-on-guard-transition closed this by destroying the
  // fiber; the component now has to destroy the arm, so this renders the round
  // trip idle → busy → idle and requires the button to be unarmed at the end.
  const armFibre = armMachine();
  for (const label of LABELS) {
    const expr = identityExpr(label);
    const idle = evalIdentity(expr, false);
    const busy = evalIdentity(expr, true);
    const fibre = armFibre();
    assert.equal(fibre.render(idle), false, `${label} starts unarmed`);
    fibre.click(idle);
    assert.equal(fibre.render(idle), true, `${label} arms on the first click`);
    assert.equal(fibre.render(busy), false, `${label} is inert while the guard is down`);
    assert.equal(
      fibre.render(idle),
      false,
      `RESURRECTION: ${label} is armed again after idle → busy → idle — the arm made before the guard landed is still in the fiber, so one click now fires it (#181)`,
    );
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

// --- the peering page's Kick button: a guard the identity did not know about ---
//
// #197 sweep. Everything above folds ONE row guard into both the affordance and
// the identity, so nothing here had ever shown what happens when `disabled` is
// stricter than `identity` — and the peering page's Kick button was exactly
// that call site: `disabled={busy[l.id] || !l.connected}` against
// `confirmKey('kick', busy[l.id] ? 'busy' : undefined)`. The reachable sequence
// needs no row action at all: arm Kick on a connected link → any action on
// another row calls links.reloadAsync() → the re-read reports this link
// disconnected → the button sits disabled-but-armed with its 3 s timer running
// → a later re-read reports it connected again → the first click drops the live
// channel with no second confirm. The #181 outcome, arriving from a different
// direction.
//
// Two fixes, so two pins. The call site folds the disconnect into the identity
// (the pattern the Servers row above and MyServers' blocked Delete already
// keep), and the component disarms whenever `disabled` is true, so a call site
// that forgets is no longer a live hazard — the fold becomes belt-and-braces.

const peer = src('./components/PeeringSection.tsx');

/** The peering row's Kick `<ConfirmButton>` tag, addressed by its label. */
const kickTag = (): string => {
  const at = peer.indexOf('label="Kick"');
  assert.ok(at > 0, 'the peering row still has a Kick button');
  const start = peer.lastIndexOf('<ConfirmButton', at);
  const end = peer.indexOf('/>', at);
  assert.ok(start > 0 && end > at, 'the Kick button tag is self-contained');
  return peer.slice(start, end);
};

/** One `{...}` attribute of the Kick tag, brace-matched for the same reason
 *  identityExpr is: the expression nests parens and ternaries. */
const kickAttr = (name: string): string => {
  const tag = kickTag();
  const at = tag.indexOf(`${name}={`);
  assert.ok(at >= 0, `the Kick button still passes ${name}={…}`);
  let depth = 0;
  for (let i = at + name.length + 1; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + name.length + 2, i);
    }
  }
  return assert.fail(`the Kick button's ${name} expression is balanced`) as never;
};

/** Evaluate the Kick identity the way the row renders it: `busy` is the
 *  in-flight map, `l` the link row. */
const evalKick = (state: { busy: boolean; connected: boolean }): string =>
  new Function('confirmKey', 'busy', 'l', `return (${kickAttr('identity')});`)(
    confirmKey,
    { 7: state.busy },
    { id: 7, connected: state.connected },
  ) as string;

test('#197 the peering Kick identity folds every condition its disabled folds', () => {
  // The call-site half, pinned the way the pins above read the Servers row: the
  // identity has to depend on the SAME signals the affordance does. Folding
  // only `busy[l.id]` was the bug — the disconnect was left as a rule the call
  // site had to remember, which is the rule #197 set out to retire.
  const expr = kickAttr('identity');
  assert.match(expr, /busy\[l\.id\]/, 'the in-flight guard is still in the identity');
  assert.match(expr, /l\.connected/, 'the disconnect is in the identity, not only in disabled');
  assert.notEqual(
    evalKick({ busy: false, connected: true }),
    evalKick({ busy: false, connected: false }),
    'an arm made while the channel was live survives the re-read that says it is not',
  );
  assert.notEqual(
    evalKick({ busy: true, connected: true }),
    evalKick({ busy: false, connected: true }),
    'an arm made while idle survives the row guard landing',
  );
  assert.notEqual(
    evalKick({ busy: false, connected: false }),
    confirmKey('rotate', undefined),
    'kick and rotate must not share one identity in one cell (#148)',
  );
});

test('#197 an arm made on a live link is gone when it drops and comes back', () => {
  // The reachable sequence, rendered through the component's own statements:
  // the identity changes when the link drops, so the arm is destroyed, and the
  // round trip back to "connected" does not bring it back.
  const live = evalKick({ busy: false, connected: true });
  const offline = evalKick({ busy: false, connected: false });
  const fibre = armMachine()();
  assert.equal(fibre.render(live), false, 'Kick starts unarmed');
  fibre.click(live);
  assert.equal(fibre.render(live), true, 'the first click arms it');
  assert.equal(
    fibre.render(offline, true),
    false,
    'the re-read that reports the link disconnected leaves the button unarmed',
  );
  assert.equal(
    fibre.render(live),
    false,
    'RESURRECTION: the link is back and so is the arm made while it was live — one click drops the channel with no second confirm (#197)',
  );
});

test('#197 a disabled button holds no arm, whatever its identity says', () => {
  // The component half, and the pin that makes the fold above belt-and-braces.
  // The identity here is deliberately GUARD-BLIND — the same string enabled and
  // disabled, i.e. the call-site mistake the fold rule exists to prevent — and
  // the component still refuses to hold an arm it cannot click. Before the
  // disarm-on-disabled the last line read "Confirm?": the #181 outcome with no
  // row action anywhere in the app.
  const id = confirmKey('kick', undefined);
  const fibre = armMachine()();
  assert.equal(fibre.render(id), false, 'starts unarmed');
  fibre.click(id);
  assert.equal(fibre.render(id), true, 'the first click arms it');
  assert.equal(fibre.render(id, true), false, 'a disabled button does not show "Confirm?"');
  assert.equal(
    fibre.render(id, false),
    false,
    'RESURRECTION: the arm made before the guard landed is still in the fiber, so one click now fires it (#197)',
  );
});

test('#197 the disarm is a level, not an edge: nothing sits armed while disabled', () => {
  // "disabled NOW", not "disabled just turned true": an arm in the record while
  // the button cannot be clicked is dropped, whoever put it there. The live DOM
  // cannot reach this today — a disabled <button> swallows the click — so this
  // pins the rule as written rather than a second live path: an edge-triggered
  // rewrite ("disarm when disabled becomes true") passes the round trip above
  // and dies here, which is the difference the component chose to make.
  const id = confirmKey('kick', undefined);
  const fibre = armMachine()();
  assert.equal(fibre.render(id, true), false, 'a button mounted disabled is unarmed');
  fibre.click(id);
  assert.equal(
    fibre.render(id, true),
    false,
    'an arm made while the button is disabled survives the next render',
  );
  assert.equal(fibre.render(id, false), false, 'and nothing is left for the guard to hand back');
});
