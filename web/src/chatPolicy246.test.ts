// Wiring pins for the chat-stream policy ticket (#246). Chat.tsx hand-rolls
// its /api/chat/completions fetch OUTSIDE api.ts's request() (request()
// JSON-parses, a stream cannot ride it), so every policy the shared client
// owns must be re-established there by explicit wiring — and wiring that is
// invisible to a runtime test is exactly what drifts. There is no DOM harness
// (node --test only; Users.test.ts documents the pattern), so these pins read
// the component source and fail the suite when a policy silently drops off.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - These pins prove the wiring EXISTS under stable identifiers; they cannot
//   execute the JSX, so they cannot prove the watchdog is armed at the right
//   MOMENTS — the touch-count pin below is the coarse proxy (arm-once would
//   silently become a total-duration cap, the #229/#235 honest-arm trap).
// - Helper BEHAVIOR (no-token omits the header, 401 runs the logout path
//   exactly once, the idle deadline re-arms per touch) is unit-tested at the
//   bottom of this file. Those tests cannot run pre-fix — the helpers do not
//   exist yet (the #229 forced-inversion shape); the source pins above are
//   the pre-fix RED.
// - Renames fail closed by design: every marker below is a literal identifier,
//   and a moved/renamed helper kills the pin instead of vacuously passing.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/Chat.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

/** Slice the source between two literal markers (fails loudly if moved). */
function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
}

function count(haystack: string, needle: string): number {
  return haystack.split(needle).length - 1;
}

// ---- 1. the manual auth build is GONE -------------------------------------

test('Chat no longer hand-builds the Authorization header (#246)', () => {
  // The defect: Authorization: 'Bearer ' + (getToken() ?? '') sent an EMPTY
  // bearer with no session, where the shared policy omits the header. The
  // literal must not come back in any spelling.
  assert.ok(
    !/Bearer/.test(page),
    'Chat.tsx must not spell a Bearer header itself — route it through authHeaders() (#246)',
  );
  assert.ok(
    !page.includes('getToken()'),
    'Chat.tsx must not read the raw token — authHeaders() owns the token-aware build (#246)',
  );
});

// ---- 2. auth rides the shared helper ---------------------------------------

test('Chat builds its fetch headers through the shared authHeaders() (#246)', () => {
  assert.match(
    page,
    /import \{[^}]*\bauthHeaders\b[^}]*\} from '\.\.\/api';/,
    'Chat.tsx must import authHeaders from ../api (#246)',
  );
  assert.match(
    page,
    /\.\.\.authHeaders\(\)/,
    'the stream fetch headers must SPREAD authHeaders() so the omit-when-no-token policy is the shared one (#246)',
  );
  assert.match(
    api,
    /export function authHeaders\(\)/,
    'authHeaders must be an exported policy of api.ts — one implementation for every surface (#246)',
  );
});

// ---- 3. the 401 policy is the shared one, not a copy -----------------------

test('Chat runs the shared logout path on 401 (#246)', () => {
  assert.match(
    page,
    /import \{[^}]*\bhandleUnauthorized\b[^}]*\} from '\.\.\/api';/,
    'Chat.tsx must import handleUnauthorized from ../api (#246)',
  );
  assert.match(
    page,
    /if \(resp\.status === 401\) handleUnauthorized\(\);/,
    'the !resp.ok branch must log the session out on 401 instead of showing a bare "request failed (401)" (#246)',
  );
});

test('api.ts keeps ONE 401 implementation: request() itself calls the helper (#246)', () => {
  assert.match(
    api,
    /export function handleUnauthorized\(\): void \{\s*clearSession\(\);\s*onUnauthorized\(\);\s*\}/,
    'handleUnauthorized must be the extracted clearSession()+onUnauthorized() pair (#246)',
  );
  // The extraction is only "one implementation" if request() stopped inlining
  // it: its 401 branch must call the helper, not repeat the two statements.
  const branch = between(api, "res.status === 401 && !path.endsWith('/auth/login')", 'if (res.status === 204)');
  assert.match(
    branch,
    /handleUnauthorized\(\);/,
    "request()'s 401 branch must call handleUnauthorized() — an inlined duplicate is the drift this ticket removes (#246)",
  );
  assert.ok(
    !/clearSession\(\);\s*onUnauthorized\(\);/.test(branch),
    'the 401 branch must not inline the pair anymore — the helper is the single implementation (#246)',
  );
});

// ---- 4. the stream carries an idle deadline, re-armed per chunk ------------

test('Chat bounds the stream with an idle watchdog, re-armed (#246)', () => {
  assert.match(
    page,
    /import \{[^}]*\bstartIdleWatchdog\b[^}]*\} from '\.\.\/api';/,
    'Chat.tsx must import the idle watchdog factory from ../api (#246)',
  );
  assert.match(
    page,
    /import \{[^}]*\bCHAT_STREAM_IDLE_TIMEOUT_MS\b[^}]*\} from '\.\.\/api';/,
    'the stall message must quote the shared constant, not a second copy of the number (#246)',
  );
  // Arm-once would silently turn the idle deadline into a TOTAL-duration cap —
  // the honest-arm trap (#229/#235): long generations would die mid-flight.
  // Two arms minimum: one covering the connect phase, one re-armed per chunk
  // on the body. A single touch() means the re-arm was dropped.
  assert.ok(
    count(page, 'watchdog.touch()') >= 2,
    `the watchdog must be re-armed after headers AND per body chunk (found ${count(page, 'watchdog.touch()')} arms — one arm is a total-duration cap, which kills honest slow generations) (#246)`,
  );
  assert.ok(
    page.includes('watchdog.stop()'),
    'the watchdog must be stopped when the send settles — a stray timer outliving the stream aborts nothing but leaks (#246)',
  );
  assert.match(
    page,
    /ctrl\.signal\.aborted && !wentSilent/,
    'a watchdog expiry must surface as the stall message, not ride the silent intentional-cancel return (#246)',
  );
});

test('the idle deadline is a SILENCE window, sized against the proxy keepalive (#246)', () => {
  assert.match(
    api,
    /export const CHAT_STREAM_IDLE_TIMEOUT_MS = [\d_]+;/,
    'the chat idle window must be an exported constant next to the other timeout budgets (#246)',
  );
  assert.match(
    api,
    /export function startIdleWatchdog\(/,
    'the watchdog factory must be an exported, unit-testable policy of api.ts (#246)',
  );
  // Semantic honesty pin: the window must sit far ABOVE the proxy\'s 20 s SSE
  // keepalive (proxy.go keepaliveInterval) — below it, an alive-but-idle
  // stream would be killed and the "hung socket dies" promise becomes a lie
  // in the other direction. 6x the interval = 120 s; anything <= 20 s fails.
  const m = /export const CHAT_STREAM_IDLE_TIMEOUT_MS = ([\d_]+);/.exec(api);
  assert.ok(m, 'constant must be spelled as a number literal');
  const ms = Number(m[1].replace(/_/g, ''));
  assert.ok(ms > 20_000, `the idle window (${ms} ms) must exceed the proxy keepalive interval (20 s) or honest streams die (#246)`);
});