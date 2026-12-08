// Ticket #197 — the pin: ConfirmButton cannot hand its arm to a sibling.
//
// confirmFiber197.test.ts shows the hazard is real: React reuses a fiber when
// a key matches (the #148 shape) or when an unkeyed child lands at the same
// index as another ConfirmButton (a same-slot conditional), and today the arm
// is an unlabelled boolean in that fiber, so it survives the handoff.
//
// The fix is that the arm is *labelled*: ConfirmButton stores the identity it
// was armed for and derives `armed` by comparing that label to the `identity`
// prop at render time, so a reused fiber can only ever be armed for the action
// it was armed for. This file checks that structurally rather than by trust:
//
//   * the flip tests run the component's OWN `armed` initializer — read out of
//     ui.tsx and evaluated, the same seam fedArmGuard181.test.ts uses for key
//     expressions — against a fiber carried over from the sibling action;
//   * the wiring tests evaluate the auto-disarm effect against a fake `window`,
//     so the 3 s window is checked as behaviour, not as a string;
//   * the call-site scan fails for a `<ConfirmButton>` that does not name its
//     identity, for one outside every cell shape, and for two buttons in one
//     cell whose identities EVALUATE to the same string in any guard state.
//
// No DOM harness here, and not for want of looking: `make test-js` is
// `node --test` over `*.test.ts`, and Node's type stripping does not load `.tsx`
// (ERR_UNKNOWN_FILE_EXTENSION), so the component cannot even be imported, let
// alone rendered — a real-render test would need a JSX-capable runner AND a DOM
// implementation (jsdom/happy-dom), neither of which this repo depends on. The
// seam below is the strongest thing that runner can do: it evaluates the
// component's own source rather than a restatement of it. Where a single render
// is not enough — the guard round trip idle → busy → idle — fedArmGuard181.test.ts
// runs the arm state machine itself against a fake `useState`.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { armFor, confirmKey, IDLE_ARM, isArmed, isIdle, ARM_WINDOW_MS } from './components/confirm.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const ui = src('./components/ui.tsx');

/** Index of the `}` matching the `{` at `open`. */
const matching = (text: string, open: number): number => {
  let depth = 0;
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth += 1;
    else if (text[i] === '}') {
      depth -= 1;
      if (depth === 0) return i;
    }
  }
  return assert.fail('braces are balanced') as never;
};

/**
 * ConfirmButton's own source, signature through closing brace. The signature
 * holds two object literals (the destructured props and their type), so the
 * body is found by walking out of the parameter list rather than by looking for
 * the first column-0 brace — that one is the props type's own `}`.
 */
const confirmButton = (): string => {
  const head = 'export function ConfirmButton(';
  const at = ui.indexOf(head);
  assert.ok(at > 0, 'ConfirmButton is still exported from ui.tsx');
  let depth = 0;
  for (let i = at + head.length - 1; i < ui.length; i++) {
    if (ui[i] === '(') depth += 1;
    else if (ui[i] === ')') {
      depth -= 1;
      if (depth === 0) {
        const body = ui.indexOf('{', i);
        return ui.slice(at, matching(ui, body) + 1);
      }
    }
  }
  return assert.fail('ConfirmButton has a balanced parameter list') as never;
};

/**
 * The component's real `armed` derivation, as a function of the arm record it
 * found in its fiber and the identity it is being rendered with. Extracted and
 * evaluated rather than restated: a component that goes back to a bare boolean
 * has no such line, and a line that ignores `identity` is caught by the guard
 * below and by the flip tests.
 */
const deriveArmed = (): ((arm: unknown, identity: string) => boolean) => {
  const fn = confirmButton();
  const at = fn.search(/\n\s*const armed = /);
  assert.ok(
    at > 0,
    'ConfirmButton derives `armed` from its arm record and its identity prop — a bare useState boolean hands an arm to whatever fiber it lands in (#197)',
  );
  const expr = fn.slice(fn.indexOf('=', at) + 1, fn.indexOf(';', at)).trim();
  assert.match(expr, /\bidentity\b/, `\`armed = ${expr}\` must read the identity prop (#197)`);
  const evaluate = new Function('arm', 'identity', 'isArmed', `return (${expr});`) as (
    arm: unknown,
    identity: string,
    isArmed: unknown,
  ) => boolean;
  return (arm, identity) => evaluate(arm, identity, isArmed);
};

// --- the flip: arm one action, force the sibling conditional, the other is not armed

/** One rendered ConfirmButton: what it is called, the identity its call site
 *  gave it, React's key (null when the call site passes none) and its position
 *  in the children array — a `{cond && <X/>}` hole still takes a slot. */
interface Rendered {
  label: string;
  identity: string;
  key: string | null;
  index: number;
}

const cell = (children: ({ label: string; identity: string; key: string | null } | null)[]): Rendered[] =>
  children
    .map((c, i) => (c ? { ...c, index: i } : null))
    .filter((c): c is Rendered => c !== null);

/**
 * React's reuse rule (modelled in full, with source citations, in
 * confirmFiber197.test.ts): a new child reuses the old fiber with the same key,
 * or — when it has no key — the old fiber sitting at the same index.
 */
const fibreCarriedInto = (before: Rendered[], after: Rendered[], label: string): Rendered | null => {
  const target = after.find((c) => c.label === label);
  assert.ok(target, `the cell does not render ${label} after the transition`);
  return (
    before.find((c) => (target.key === null ? c.index === target.index : c.key === target.key)) ??
    null
  );
};

/**
 * Arm `armedLabel` in the before-state cell, apply the transition, and report
 * what `shownLabel` renders afterwards: its own label, or 'Confirm?' when it
 * inherited an arm that was never meant for it.
 */
const renderAfter = (
  before: Rendered[],
  after: Rendered[],
  armedLabel: string,
  shownLabel: string,
): string => {
  const armed = before.find((c) => c.label === armedLabel);
  assert.ok(armed, `${armedLabel} is not in the cell to arm`);
  const shown = after.find((c) => c.label === shownLabel);
  assert.ok(shown, `${shownLabel} is not in the cell after the transition`);
  // The click stores the arm in the fiber, labelled with what it was armed for.
  const record = armFor(armed.identity);
  const carried = fibreCarriedInto(before, after, shownLabel);
  // A fiber React did not reuse starts at IDLE_ARM, like any fresh mount.
  const arm = carried === null ? IDLE_ARM : record;
  return deriveArmed()(arm, shown.identity) ? 'Confirm?' : shown.label;
};

test('#197 pin: a cell that shrinks hands the armed button’s fiber to the one that moved up', () => {
  // The reuse shape that needs no key and no conditional sibling at all: the
  // children come from a filtered array (`{rows.filter(…).map(…)}`), Revoke
  // drops out of the front and Delete slides from index 1 to index 0, where
  // React's in-order walk matches it to the fiber that was Revoke's — see
  // confirmFiber197.test.ts (`updateSlot`, and the `oldFiber.index > newIdx`
  // guard that makes the walk positional in the SURVIVING fiber list). An armed
  // Revoke would surface as an armed Delete: the #148 outcome, reached without
  // anyone forgetting a key.
  //
  // This replaces the hole-shift cell the ticket described, which the model says
  // does NOT reuse (a `{cond && <X/>}` hole creates no fiber) and which therefore
  // passed whether or not the component was fixed. That shape is pinned as a
  // statement about the model in confirmFiber197.test.ts instead.
  const before = cell([
    { label: 'Revoke', identity: confirmKey('revoke', undefined), key: null },
    { label: 'Delete', identity: confirmKey('delete', undefined), key: null },
  ]);
  const after = cell([
    { label: 'Delete', identity: confirmKey('delete', undefined), key: null },
  ]);
  assert.equal(renderAfter(before, after, 'Revoke', 'Delete'), 'Delete');
});

test('#197 pin: the same-slot conditional cannot hand its arm over either', () => {
  // One slot, two actions, no key at all: React matches it to itself by index,
  // so this is the shape where the fiber is *guaranteed* to survive and only
  // the labelled arm keeps the second action behind a second click.
  const before = cell([{ label: 'Revoke', identity: confirmKey('revoke', undefined), key: null }]);
  const after = cell([{ label: 'Delete', identity: confirmKey('delete', undefined), key: null }]);
  assert.equal(renderAfter(before, after, 'Revoke', 'Delete'), 'Delete');
});

test('#197 pin: a shared key cannot hand its arm over either (the #148 bug shape)', () => {
  // The caller did the wrong thing on purpose: both buttons carry the same key,
  // which is what #148 fixed by namespacing. The component now survives that —
  // the arm is labelled, so a wrong key no longer decides what is armed.
  const before = cell([
    { label: 'Revoke', identity: confirmKey('revoke', undefined), key: 'shared' },
    null,
    null,
  ]);
  const after = cell([
    null,
    { label: 'Delete', identity: confirmKey('delete', undefined), key: 'shared' },
    null,
  ]);
  assert.equal(renderAfter(before, after, 'Revoke', 'Delete'), 'Delete');
});

test('#197 pin: an arm does not survive the guard landing it was made before', () => {
  // The #181 shape: the cell does not change at all, so both fibers survive and
  // the only thing that can drop the arm is the guard being folded into the
  // identity. Arm Rotate while idle, the row guard lands, the arm is inert.
  const idle = cell([
    { label: 'Rotate token', identity: confirmKey('rotate', undefined), key: null },
    { label: 'Delete', identity: confirmKey('delete', undefined), key: null },
  ]);
  const busy = cell([
    { label: 'Rotate token', identity: confirmKey('rotate', 'busy'), key: null },
    { label: 'Delete', identity: confirmKey('delete', 'busy'), key: null },
  ]);
  assert.equal(renderAfter(idle, busy, 'Rotate token', 'Rotate token'), 'Rotate token');
  assert.equal(renderAfter(idle, busy, 'Delete', 'Delete'), 'Delete');
  // …and it is still inert for the sibling the arm could have jumped to.
  assert.equal(renderAfter(idle, busy, 'Rotate token', 'Delete'), 'Delete');
});

test('#197 pin: an identity change disarms even when the fiber and the timer survive', () => {
  // The property in one line, independent of any cell shape: the arm record made
  // for one identity is never armed for another, however fresh it is.
  const armed = armFor(confirmKey('revoke', undefined));
  assert.equal(isArmed(armed, confirmKey('revoke', undefined)), true, 'it arms its own action');
  assert.equal(isArmed(armed, confirmKey('delete', undefined)), false);
  assert.equal(isArmed(armed, confirmKey('revoke', 'busy')), false, 'a guard change kills it too');
  assert.equal(isArmed(IDLE_ARM, confirmKey('revoke', undefined)), false);
});

// --- the component's own wiring ------------------------------------------------

test('#197 ConfirmButton takes a required identity prop', () => {
  // Required, not optional-with-a-default: a call site that forgets it must
  // fail `tsc`, which is the only place "impossible to forget" can mean
  // anything. A default (React's useId, say) would be worse than nothing —
  // useId identifies the FIBER, and a fiber-scoped identity is the bug.
  const fn = confirmButton();
  assert.match(fn, /\n\s*identity: string;/, 'identity is a declared prop');
  assert.doesNotMatch(fn, /identity\?:/, 'identity is required (#197)');
  assert.doesNotMatch(fn, /identity\s*=\s*[A-Za-z'"]/, 'identity has no default to fall back on');
});

test('#197 the arm is stored as a labelled record, not a bare boolean', () => {
  const fn = confirmButton();
  assert.match(
    fn,
    /useState<ArmRecord>\(IDLE_ARM\)/,
    'the arm state carries the identity it was armed for',
  );
  assert.doesNotMatch(fn, /useState\(false\)/, 'an unlabelled boolean arm is the #197 hazard');
  assert.match(fn, /setArm\(armFor\(identity\)\)/, 'arming records the identity it arms for');
});

test('#197 the 3 s auto-disarm still runs, and resets the labelled record', () => {
  // The effect is evaluated against a fake window, so this is the timer's
  // behaviour, not its spelling: an arm expires after ARM_WINDOW_MS, the expiry
  // resets the record to idle, the cleanup cancels the pending timer, and
  // nothing is scheduled while the button is unarmed.
  const fn = confirmButton();
  const at = fn.indexOf('useEffect(() => {', fn.search(/\n\s*const armed = /));
  assert.ok(at > 0, 'ConfirmButton still schedules its auto-disarm in an effect');
  const arrow = fn.indexOf('() => {', at);
  const close = matching(fn, fn.indexOf('{', arrow));
  const deps = fn.slice(close, fn.indexOf(';', close));
  assert.match(deps, /\[\s*arm\s*\]/, 'the timer is re-armed whenever the arm record changes');

  const run = new Function(
    'arm',
    'setArm',
    'window',
    'IDLE_ARM',
    'ARM_WINDOW_MS',
    'isIdle',
    `return (${fn.slice(arrow, close + 1)})();`,
  ) as (
    arm: unknown,
    setArm: (r: unknown) => void,
    win: unknown,
    idle: unknown,
    windowMs: number,
    idleP: (arm: unknown) => boolean,
  ) => () => void;

  const scheduled: { cb: () => void; ms: number }[] = [];
  const cleared: number[] = [];
  const set: unknown[] = [];
  const fakeWindow = {
    setTimeout: (cb: () => void, ms: number) => {
      scheduled.push({ cb, ms });
      return 1;
    },
    clearTimeout: (id: number) => cleared.push(id),
  };
  const cleanup = run(
    armFor('revoke-idle'),
    (r) => set.push(r),
    fakeWindow,
    IDLE_ARM,
    ARM_WINDOW_MS,
    isIdle,
  );
  assert.equal(scheduled.length, 1, 'an armed button schedules exactly one expiry');
  assert.equal(scheduled[0].ms, ARM_WINDOW_MS, 'the expiry is the auto-disarm window');
  scheduled[0].cb();
  assert.deepEqual(set, [IDLE_ARM], 'the expiry disarms the button');
  cleanup();
  assert.deepEqual(cleared, [1], 'unmounting cancels the pending expiry');

  // And an unarmed button schedules nothing — the effect must not arm a timer
  // for a button nobody clicked, which is what kept the old one honest.
  scheduled.length = 0;
  assert.equal(
    run(IDLE_ARM, (r) => set.push(r), fakeWindow, IDLE_ARM, ARM_WINDOW_MS, isIdle),
    undefined,
  );
  assert.deepEqual(scheduled, [], 'an unarmed button schedules nothing');
});

test('#197 the auto-disarm window is still three seconds', () => {
  // Long enough to be a deliberate second click, short enough that a walked-
  // away confirm cannot be picked up minutes later. Pinned as a value because
  // the component now reads it from the shared module instead of a literal.
  assert.equal(ARM_WINDOW_MS, 3000);
});

test('#197 IDLE_ARM is frozen — the one shared idle record cannot be corrupted', () => {
  // This object is the `useState` initial value of every ConfirmButton in the
  // app, the value every reset writes, and the reference React compares against
  // when it bails out of `setArm(IDLE_ARM)` without re-rendering. `readonly` on
  // `ArmRecord.for` is compile-time only: without a freeze, one write through a
  // cast (or one future non-`readonly` field) would corrupt the idle state of
  // every button at once and break the bail-out silently. ESM is strict mode,
  // so the write throws at the line that attempted it (#197 sweep).
  assert.ok(Object.isFrozen(IDLE_ARM), 'IDLE_ARM is frozen at runtime (#197 sweep)');
  const was = IDLE_ARM.for;
  assert.throws(
    () => {
      (IDLE_ARM as { for: string | null }).for = 'poison';
    },
    TypeError,
    'writing through a cast must throw, not quietly arm every button in the app',
  );
  assert.equal(IDLE_ARM.for, was, 'the shared idle record is unchanged');
  // The bail-out works on identity, and identity survives the freeze: every
  // reset hands React the same reference.
  assert.equal(isIdle(IDLE_ARM), true);
});

test('#197 the idle predicate lives in confirm.ts and the component asks it', () => {
  // `ArmRecord`'s shape has one home. A component that reads `arm.for` itself
  // has to be found and updated in lockstep whenever the record grows a field
  // (`armedAt`, for a sliding window), and a missed one silently schedules the
  // auto-disarm timer for a button nobody clicked. The complement of `isArmed`
  // is exported so the question is asked the same way in both files (#197 sweep).
  assert.equal(isIdle(IDLE_ARM), true, 'the idle record is idle');
  assert.equal(isIdle(armFor(confirmKey('revoke', undefined))), false, 'an arm is not');
  const fn = confirmButton();
  assert.match(
    fn,
    /if \(isIdle\(arm\)\) return;/,
    'the auto-disarm effect asks confirm.ts whether the record is idle',
  );
  // Comments may name the field (the #181 write-up does); the code may not.
  const code = fn.replace(/^\s*\/\/.*$/gm, '');
  assert.doesNotMatch(
    code,
    /arm\.for/,
    'ConfirmButton must not reach into ArmRecord’s shape — isIdle and isArmed own it',
  );
});

test('#197 ConfirmButton still gates both the arm and the confirm on disabled', () => {
  // Unchanged-behaviour check (#181 leans on it): the prop reaches the DOM
  // button, and the arm/confirm labels are the two the component has always
  // shown.
  const fn = confirmButton();
  const button = fn.slice(fn.indexOf('<button'), fn.indexOf('onClick'));
  assert.match(button, /disabled=\{disabled\}/);
  assert.match(fn, /\{armed \? 'Confirm\?' : label\}/);
});

// --- every call site names its identity ---------------------------------------

/** Every .tsx under web/src, as paths relative to src. */
const tsxFiles = (dir = '', out: string[] = []): string[] => {
  for (const entry of readdirSync(new URL(dir || '.', import.meta.url), { withFileTypes: true })) {
    if (entry.isDirectory()) tsxFiles(`${dir}${entry.name}/`, out);
    else if (entry.name.endsWith('.tsx')) out.push(`${dir}${entry.name}`);
  }
  return out;
};

/** Every `<ConfirmButton …>` tag in a file, with its offset. */
const tags = (file: string): { at: number; tag: string }[] => {
  const text = src(`./${file}`);
  const out: { at: number; tag: string }[] = [];
  for (let i = text.indexOf('<ConfirmButton'); i >= 0; i = text.indexOf('<ConfirmButton', i + 1)) {
    const selfClose = text.indexOf('/>', i);
    assert.ok(selfClose > i, `the ConfirmButton at ${file}:${i} is self-closing`);
    out.push({ at: i, tag: text.slice(i, selfClose + 2) });
  }
  return out;
};

/**
 * The `identity=` attribute of a tag: a JSX expression container or a string
 * literal, with the braces/quotes stripped. The expression is BRACE-MATCHED,
 * not lazily matched: `identity={confirmKey('delete', pending[`key-${k.id}`])}`
 * contains a `}` inside a template literal, and a lazy `\{…\}` capture hands
 * back an unterminated prefix that no longer says what the identity is — the
 * same trap `identityExpr` in fedArmGuard181.test.ts braces around.
 */
const identityOf = (tag: string): string => {
  const at = tag.search(/\sidentity=\{/);
  if (at >= 0) {
    const open = tag.indexOf('{', at);
    return tag.slice(open + 1, matching(tag, open));
  }
  const lit = /\sidentity="([^"]*)"/.exec(tag);
  return lit ? lit[1] : '';
};

test('#197 every ConfirmButton call site passes an identity', () => {
  // The compile-time rule (a required prop) is the real gate; this is the
  // regression net for the shape a compiler cannot see — `identity={undefined}`
  // or an empty string, which type-check and hand the hazard straight back.
  let seen = 0;
  for (const file of tsxFiles().filter((f) => !f.endsWith('ui.tsx'))) {
    for (const { at, tag } of tags(file)) {
      const identity = identityOf(tag);
      assert.ok(
        identity.length > 0,
        `<ConfirmButton> at ${file}:${at} must pass identity= — the arm lives in this fiber and only the identity says what it is armed for (#197)`,
      );
      assert.doesNotMatch(
        identity,
        /^\{\s*(undefined|''|""|null)\s*\}$/,
        `identity at ${file}:${at} is a constant nothing can distinguish`,
      );
      seen += 1;
    }
  }
  assert.ok(seen >= 15, `found ${seen} call sites — the scan is not silently matching nothing`);
});

// --- which cells exist, and what their identities evaluate to -----------------

/**
 * The container shapes the scan treats as one cell. A cell is where identities
 * have to be disjoint, so the list has to cover every container that can hold
 * more than one armable button: the table action cell, the settings copy-row and
 * the drawer's danger-zone. The coverage pin below fails if a `<ConfirmButton>`
 * turns up outside all of them, so a new container class cannot slip past the
 * scan unnoticed — it says which shapes are covered by naming them here.
 */
const CELL_SHAPES: { opener: string; tag: string }[] = [
  { opener: '<td className="actions">', tag: 'td' },
  { opener: '<div className="copy-row">', tag: 'div' },
  { opener: '<div className="danger-zone">', tag: 'div' },
];

/** Index of the close of the container whose opener ends at `from`. */
const closeOf = (text: string, from: number, tag: string): number => {
  const scan = new RegExp(`<${tag}[\\s>]|</${tag}>`, 'g');
  scan.lastIndex = from;
  for (let depth = 1; ; ) {
    const m = scan.exec(text);
    assert.ok(m, `the ${tag} cell opened at ${from} is never closed`);
    if (m![0].startsWith('</')) {
      depth -= 1;
      if (depth === 0) return m!.index;
    } else depth += 1;
  }
};

/** Every recognised cell in a file, as [start, end) offsets into its source. */
const cellsOf = (file: string): { start: number; end: number }[] => {
  const text = src(`./${file}`);
  const out: { start: number; end: number }[] = [];
  for (const { opener, tag } of CELL_SHAPES) {
    for (let i = text.indexOf(opener); i >= 0; i = text.indexOf(opener, i + 1)) {
      const end = closeOf(text, i + opener.length, tag);
      out.push({ start: i, end });
    }
  }
  return out.sort((a, b) => a.start - b.start);
};

/**
 * A stand-in for a value the call site reads from its row: `1` when the row's
 * guards are hot and `0` when they are idle, and callable so `peerBusy(p.id)`
 * works. Two of them, because a Proxy is always truthy and `busy ? 'busy' :
 * undefined` has to take the other branch when the guard is down — so a name the
 * expression tests or indexes directly is bound to plain `0` when cold, and only
 * a called or property-read name gets the cold proxy.
 */
const trap = (v: number) =>
  new Proxy(function () {}, { get: () => v, apply: () => v }) as unknown;
const HOT = trap(1);
const COLD = trap(0);

/** Free identifiers an identity expression reads (string bodies dropped). */
const freeNames = (expr: string): string[] => {
  const stripped = expr
    // keep what a template literal interpolates, drop the text around it
    .replace(/`([^`]*)`/g, (_, body: string) => (body.match(/\$\{[^}]*\}/g) ?? []).join(' '))
    .replace(/'[^']*'/g, '""')
    .replace(/"[^"]*"/g, '""');
  const names = new Set<string>();
  const re = /(^|[^.\w$])([A-Za-z_$][\w$]*)/g;
  for (let m = re.exec(stripped); m !== null; m = re.exec(stripped)) names.add(m[2]);
  for (const keep of ['confirmKey', 'true', 'false', 'null', 'undefined']) names.delete(keep);
  return [...names];
};

const valueFor = (expr: string, name: string, hot: boolean): unknown => {
  // Called or property-read: the expression tests the RESULT, so a proxy whose
  // traps flip is enough. Indexed or bare: the value ITSELF is tested, so cold
  // has to be a falsy primitive (`busy ? … : …`, `pending[tag] ? … : …`).
  const callable = new RegExp(`\\b${name}\\s*\\(`).test(expr);
  const entity = new RegExp(`\\b${name}\\s*\\.`).test(expr);
  if (callable || entity) return hot ? HOT : COLD;
  return hot ? HOT : 0;
};

/**
 * Evaluate one call site's identity expression under one guard state, the way
 * the render would: `confirmKey` is the real helper and every other name is a
 * stub. This is what makes the collision pin VALUE-level: `identity={'rotate-idle'}`
 * and `identity={confirmKey('rotate', busy ? 'busy' : undefined)}` are different
 * source text and the same identity, and only evaluating them says so.
 */
const evalIdentity = (expr: string, hot: boolean): string => {
  const names = freeNames(expr);
  assert.ok(
    expr.length > 0,
    'an identity expression to evaluate is missing — identityOf no longer reads the call site',
  );
  return new Function(...names, 'confirmKey', `return (${expr});`)(
    ...names.map((n) => valueFor(expr, n, hot)),
    confirmKey,
  ) as string;
};

/** The two guard states, as the cross-product the #181 pin uses. */
const GUARD_STATES = [false, true];

test('#197 two ConfirmButtons in one cell never claim the same identity', () => {
  // Disjointness is what #148 was about, and the identity prop is now the only
  // thing enforcing it: the React key is gone, so a copy-pasted identity would
  // put two actions back on one arm. Compared as EVALUATED values under both
  // guard states, not as source text: two expressions that read differently can
  // still produce one string, and that is the collision that shares an arm.
  for (const file of tsxFiles()) {
    for (const cell of cellsOf(file)) {
      const exprs = tags(file)
        .filter((t) => t.at >= cell.start && t.at < cell.end)
        .map((t) => identityOf(t.tag));
      if (exprs.length < 2) continue;
      const values = exprs.map((e) => GUARD_STATES.map((hot) => evalIdentity(e, hot)));
      for (let i = 0; i < values.length; i++) {
        for (let j = i + 1; j < values.length; j++) {
          for (const a of values[i]) {
            for (const b of values[j]) {
              assert.notEqual(
                a,
                b,
                `${file} has two ConfirmButtons in one cell that both evaluate to "${a}" — they share one arm (#148/#197)`,
              );
            }
          }
        }
      }
    }
  }
});

test('#197 every ConfirmButton sits in a cell the collision scan recognises', () => {
  // The pin above only sees the shapes in CELL_SHAPES. A third container holding
  // two armable buttons would go unscanned in silence, so every call site has to
  // be inside one of the listed cells — when this fails, either the button moved
  // into a new container (add the shape) or it escaped its cell (fix the markup).
  for (const file of tsxFiles()) {
    const cells = cellsOf(file);
    for (const { at, tag } of tags(file)) {
      assert.ok(
        identityOf(tag).length > 0 && cells.some((c) => at >= c.start && at < c.end),
        `<ConfirmButton> at ${file}:${at} is outside every cell shape the scan knows (#197)`,
      );
    }
  }
});

