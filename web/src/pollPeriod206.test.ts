// #206: the 10 s health-poll period is one named constant, not four copies.
//
// #188 moved the scheduling into `usePoll` and left the PERIOD in each page, so
// retuning the health poll meant hunting every call site — and a page that kept
// its own `10_000` would silently miss the retune the other four got. These
// pins keep `HEALTH_POLL_MS` the single knob.
//
// The teeth matter more than usual here. A pin that only looks for the text
// `HEALTH_POLL_MS` somewhere in the file would still pass a page that wrote
// `const mine = 10_000` locally and passed that — same number, same bug. So
// the pin parses the real `usePoll(...)` call and asserts what sits in the
// PERIOD SLOT: a page that stops using the constant dies even when the digits
// do not change.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { HEALTH_POLL_MS } from './usePoll.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

/** The four pages whose poll IS the health poll, and the period each one
 *  must pass. `MyServers` is the one with a cadence of its own layered on
 *  top: slow while the feature is off, the shared period otherwise (#140). */
const HEALTH_PAGES: Array<{ page: string; period: string }> = [
  { page: './pages/Models.tsx', period: 'HEALTH_POLL_MS' },
  { page: './pages/AdminModels.tsx', period: 'HEALTH_POLL_MS' },
  { page: './pages/Backends.tsx', period: 'HEALTH_POLL_MS' },
  { page: './pages/MyServers.tsx', period: 'disabled ? 60_000 : HEALTH_POLL_MS' },
];

/** Every period expression any of those pages may pass, and nothing else. */
const LEGAL_PERIODS = new Set(['HEALTH_POLL_MS', 'disabled ? 60_000 : HEALTH_POLL_MS']);

/** The argument list of every `usePoll(` call in a page, paren-balanced. */
function pollArgs(body: string): string[] {
  const out: string[] = [];
  const needle = 'usePoll(';
  for (let at = body.indexOf(needle); at >= 0; at = body.indexOf(needle, at + needle.length)) {
    const open = at + needle.length;
    let depth = 1;
    let i = open;
    for (; i < body.length && depth > 0; i++) {
      if (body[i] === '(') depth += 1;
      else if (body[i] === ')') depth -= 1;
    }
    out.push(body.slice(open, i - 1));
  }
  return out;
}

/** Split one argument list on its top-level commas (a nested call's commas
 *  belong to the call, not to `usePoll`). */
function topArgs(args: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < args.length; i++) {
    const c = args[i];
    if (c === '(' || c === '[' || c === '{') depth += 1;
    else if (c === ')' || c === ']' || c === '}') depth -= 1;
    else if (c === ',' && depth === 0) {
      out.push(args.slice(start, i).trim());
      start = i + 1;
    }
  }
  out.push(args.slice(start).trim());
  return out;
}

test('#206 the shared period is the shipped 10 s', () => {
  // The value the four pages were built around: naming it must not retune it.
  assert.equal(HEALTH_POLL_MS, 10_000);
});

test('#206 every health-poll page passes the constant in its period slot', () => {
  for (const { page, period } of HEALTH_PAGES) {
    const body = src(page);
    assert.match(
      body,
      /import\s*\{[^}]*\bHEALTH_POLL_MS\b[^}]*\}\s*from '\.\.\/usePoll'/,
      `${page} must import the shared period from the hook module`,
    );
    const periods = pollArgs(body)
      .map((a) => topArgs(a)[1] ?? '')
      .filter((p) => p.length > 0);
    assert.ok(periods.length > 0, `${page} has no usePoll(...) call to read a period from`);
    for (const p of periods) {
      assert.ok(
        LEGAL_PERIODS.has(p),
        `${page} polls at ${JSON.stringify(p)} — a period that is not the shared constant, ` +
          `even if it is the same number (#206)`,
      );
    }
    assert.ok(
      periods.includes(period),
      `${page} no longer polls at ${period}; found ${JSON.stringify(periods)}`,
    );
  }
});

test('#206 Dashboard keeps its own live-view cadence out of the health group', () => {
  // Deliberate (the ticket asks for the decision): the dashboard's 5 s is a
  // different read — /api/live over a 60 min window, with the period printed
  // on screen next to that window — so sweeping it into HEALTH_POLL_MS would
  // make one knob silently change two unrelated cadences. It stays a local
  // constant in the page that renders it, and it is still 5 s.
  const dash = src('./pages/Dashboard.tsx');
  assert.match(dash, /const POLL_MS = 5000;/, "Dashboard's live tick is no longer 5 s");
  assert.match(dash, /usePoll\(load, POLL_MS, \{ immediate: true \}\)/);
  assert.ok(
    !dash.includes('HEALTH_POLL_MS'),
    'Dashboard was swept into the health-poll group: the live view is a different read (#206)',
  );
});
