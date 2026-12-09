// Terminal-inertness pins for the two-phase stream-deadline factory (#276).
// The factory's contract (#246, api.ts startStreamDeadline): arm on creation,
// switch phase on headersArrived(), re-arm per chunk on touch(), fire
// onExpire() ONCE when the active phase's silence exceeds its budget. The
// defect #276 closes: the expiry timer callback never set the stopped flag, so
// after a NATURAL expiry the factory was still alive — a later touch() or
// headersArrived() passed the arm() guard and re-armed a fresh timer whose
// expiry called onExpire() a SECOND time for the same stream. Chat.tsx's
// sequencing (expiry unwinds the reader loop; the finally calls stop()) only
// closes that window by accident of single-threaded scheduling — a chunk read
// that resolved in the same tick could touch() the still-alive factory
// between onExpire() returning and stop() running. Expiry must be TERMINAL:
// the fix sets the stopped flag inside the timer callback BEFORE onExpire(),
// so no consumer sequencing can resurrect the handle.
//
// SHAPE of these pins (#241 lesson — behavior over source text, paired):
// - The behavioral tests below are the RED: injected tiny budgets (the
//   factory's parameterization exists for exactly this — no minute-long real
//   waits, no DOM), real timers with >=3.5x margins per the chatPolicy246
//   precedent so loaded CI cannot flip the semantics.
// - Every behavioral test owns its timers through a finally stop(): on UNFIXED
//   code the post-expiry touch() re-arms, and a leaked armed timer would keep
//   the event loop (and the test runner) alive after the assertion failed.
//   The re-entrant test touches exactly ONCE (from the first expiry) for the
//   same reason: an every-expiry touch on unfixed code chains timers forever.
// - ONE source pin rides at the bottom (disclosed: format-sensitive, rename/
//   reformat kills it by design) pairing the behavioral RED with the literal
//   statement order the fix installs — stopped=true strictly BEFORE
//   onExpire() inside the timer callback, and the arm() guard still present.
// - Blind spot (disclosed): these tests prove the FACTORY's terminality, not
//   Chat.tsx's unwinding order; the component's sequencing pins live in
//   chatPolicy246.test.ts and are untouched here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { startStreamDeadline } from './api.ts';

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

// Budgets: 80 ms fires, observation windows 280-300 ms (>=3.5x). On UNFIXED
// code the post-expiry touch()/headersArrived() re-arm on the same tiny
// budget, so the second onExpire() lands inside the window and the
// fired===1 assertions below are the RED — for the right reason (a re-fired
// expiry), not a fixture artifact.

test('IDLE-phase expiry is terminal: a later touch() cannot re-arm (#276)', async () => {
  // The realistic chat case: mid-stream stall. Connect budget huge, idle tiny;
  // headersArrived() switches to the idle window, which expires at ~80 ms.
  let fired = 0;
  const wd = startStreamDeadline(
    () => {
      fired += 1;
    },
    60_000,
    80,
  );
  try {
    wd.headersArrived();
    await sleep(300);
    assert.equal(fired, 1, 'the idle deadline must fire exactly once on expiry');
    wd.touch(); // the theoretical same-tick chunk-read continuation — must NOT resurrect
    await sleep(280);
    assert.equal(
      fired,
      1,
      'expiry is terminal: touch() after onExpire() must never re-arm a second fire (#276)',
    );
  } finally {
    wd.stop(); // never leak an armed timer past the test, even on a failed assert
  }
});

test('CONNECT-phase expiry is terminal: a later headersArrived()/touch() cannot re-arm (#276)', async () => {
  // Pre-header expiry (the relay never answered). Both entry points are made
  // observable: idle is tiny too, so a resurrected arm fires inside the window.
  let fired = 0;
  const wd = startStreamDeadline(
    () => {
      fired += 1;
    },
    80,
    80,
  );
  try {
    await sleep(300);
    assert.equal(fired, 1, 'the connect deadline must fire exactly once on expiry');
    wd.headersArrived(); // late header arrival after the deadline already expired
    await sleep(280);
    assert.equal(fired, 1, 'headersArrived() after expiry must not re-arm (#276)');
    wd.touch();
    await sleep(280);
    assert.equal(fired, 1, 'touch() after expiry must not re-arm (#276)');
  } finally {
    wd.stop();
  }
});

test('expiry stays terminal under a re-entrant consumer: onExpire() may itself touch() (#276)', async () => {
  // Stronger than Chat.tsx's actual sequencing: a consumer whose onExpire()
  // handler SYNCHRONOUSLY calls touch() (the chunk-read race, modeled
  // directly). This pins the statement ORDER — stopped=true must be set
  // BEFORE onExpire() runs, or the re-entrant touch() slips through the
  // guard and re-arms before the flag exists. The touch happens exactly
  // once: on unfixed code an every-expiry touch would chain timers forever.
  let fired = 0;
  let touchedInside = false;
  let wd: ReturnType<typeof startStreamDeadline> | null = null;
  wd = startStreamDeadline(
    () => {
      fired += 1;
      if (!touchedInside) {
        touchedInside = true;
        wd?.touch();
      }
    },
    80,
    80_000,
  );
  try {
    await sleep(400);
    assert.equal(
      fired,
      1,
      'a touch() from inside onExpire() must be inert — expiry is terminal before the handler runs (#276)',
    );
  } finally {
    wd?.stop();
  }
});

test('stop() after natural expiry is idempotent: no throw, no late fire (#276)', async () => {
  // Contract documentation pin (passes pre-fix by design — the ticket states
  // stop() remains idempotent after expiry): expiry implies stopped, and the
  // consumer's finally still calls stop() unconditionally.
  let fired = 0;
  const wd = startStreamDeadline(
    () => {
      fired += 1;
    },
    80,
    80_000,
  );
  try {
    await sleep(300);
    assert.equal(fired, 1, 'precondition: the deadline expired naturally');
    assert.doesNotThrow(() => wd.stop(), 'stop() after expiry must be a silent no-op, not a throw (#276)');
    wd.touch();
    wd.headersArrived();
    await sleep(280);
    assert.equal(fired, 1, 'stop()-then-touch after expiry must leave the handle inert (#276)');
  } finally {
    wd.stop();
  }
});

test('the factory source installs terminal expiry in that order (#276)', () => {
  // Paired source pin — DISCLOSED format-sensitivity (chatPolicy246 style):
  // literal identifiers, fail-closed on reformat/rename. The behavioral tests
  // above are the RED; this one pins the literal shape they exercise.
  const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
  const a = api.indexOf('export function startStreamDeadline(');
  assert.notEqual(a, -1, 'the deadline factory must remain an exported policy of api.ts (#276)');
  const b = api.indexOf('function isAbortLike', a);
  assert.notEqual(b, -1, 'the factory must be followed by its neighbor — slice anchor moved (#276)');
  const factory = api.slice(a, b);
  // The arm() guard must still exist — without it even the expiry flag is unenforceable.
  assert.match(factory, /if \(stopped\) return;/, 'arm() must keep the stopped guard (#276)');
  // Inside the timer callback: stopped=true strictly BEFORE onExpire().
  const cbStart = factory.indexOf('timer = setTimeout(() => {');
  assert.notEqual(cbStart, -1, 'the expiry timer callback must remain a setTimeout arrow (#276)');
  const cbEnd = factory.indexOf('}, budget);', cbStart);
  assert.notEqual(cbEnd, -1, 'the expiry timer callback must keep the budget-shaped close (#276)');
  const cb = factory.slice(cbStart, cbEnd);
  const stoppedAt = cb.search(/stopped\s*=\s*true\b/);
  const expireAt = cb.indexOf('onExpire()');
  assert.ok(stoppedAt !== -1, 'the expiry callback must set the stopped flag — expiry is terminal (#276)');
  assert.ok(expireAt !== -1, 'the expiry callback must invoke onExpire() (#276)');
  assert.ok(
    stoppedAt < expireAt,
    'stopped=true must precede onExpire() in the callback — a re-entrant touch() must not re-arm (#276)',
  );
});
