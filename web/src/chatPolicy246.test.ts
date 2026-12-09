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
//   execute the JSX. The per-chunk re-arm is pinned TIED TO the read
//   (`await reader.read(); watchdog.touch();`), not merely counted — moving
//   touch() out of the reader loop (which would silently degrade the idle
//   window into a total-duration cap) is visible to the pattern. What the
//   pins still ASSUME: that headersArrived() is the only call that flips the
//   phase, and that nothing else in the component re-arms the deadline —
//   the factory semantics behind both are unit-tested at the bottom of this
//   file with injected budgets.
// - Helper BEHAVIOR (no-token omits the header, 401 runs the logout path
//   exactly once, the two-phase deadline fires/re-arms/goes inert on BOTH
//   boundaries) is unit-tested at the bottom of this file. Those tests
//   cannot run pre-fix — the helpers do not exist yet (the #229
//   forced-inversion shape); the source pins above are the pre-fix RED.
// - Renames fail closed by design: every marker below is a literal identifier,
//   and a moved/renamed helper kills the pin instead of vacuously passing.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  ApiError,
  authHeaders,
  handleUnauthorized,
  request,
  setUnauthorizedHandler,
  startStreamDeadline,
} from './api.ts';

const page = readFileSync(new URL('./pages/Chat.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

// The session helpers read localStorage at call time, so a minimal stub is
// installed before any of them runs (node has neither localStorage nor a real
// server — api.test.ts documents the pattern). The key names are the storage
// contract itself: a rename here must fail the suite, not silently drift.
const store = new Map<string, string>();
(globalThis as Record<string, unknown>).localStorage = {
  getItem: (k: string) => store.get(k) ?? null,
  setItem: (k: string, v: string) => void store.set(k, v),
  removeItem: (k: string) => void store.delete(k),
};
const TOKEN_KEY = 'llmrel…oken';
const USER_KEY = 'llmrel…user';

/** Slice the source between two literal markers (fails loudly if moved). */
function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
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

// ---- 4. the stream carries a TWO-PHASE deadline, re-armed per chunk --------

test('Chat bounds the stream with a two-phase deadline, re-armed per chunk (#246)', () => {
  assert.match(
    page,
    /import \{[^}]*\bstartStreamDeadline\b[^}]*\} from '\.\.\/api';/,
    'Chat.tsx must import the two-phase deadline factory from ../api (#246)',
  );
  assert.match(
    page,
    /import \{[^}]*\bCHAT_STREAM_IDLE_TIMEOUT_MS\b[^}]*\} from '\.\.\/api';/,
    'the stall message must quote the shared idle constant, not a second copy of the number (#246)',
  );
  assert.match(
    page,
    /import \{[^}]*\bCHAT_CONNECT_TIMEOUT_MS\b[^}]*\} from '\.\.\/api';/,
    'the no-answer message must quote the shared connect constant (#246 review round)',
  );
  // The phase switch must ride header arrival: the flag that makes the catch
  // message honest and the factory call that narrows the budget are pinned
  // together, right where the fetch resolved. A switch moved anywhere else
  // times the wrong phase against the wrong budget.
  assert.match(
    page,
    /gotHeaders = true;\s*watchdog\.headersArrived\(\);/,
    'the connect→idle phase switch must be pinned to response-header arrival (#246)',
  );
  // F-2 hardening: the re-arm must be TIED TO THE READ. A count-based pin
  // passed even with both touches moved out of the reader loop (the body
  // silently degrading to a total-duration cap — the honest-arm trap). This
  // pattern only matches touch() directly under await reader.read().
  assert.match(
    page,
    /await reader\.read\(\);\s*watchdog\.touch\(\);/,
    'the per-chunk re-arm must sit directly under await reader.read() — anywhere else the idle deadline degrades to a total-duration cap (#246)',
  );
  assert.ok(
    page.includes('watchdog.stop()'),
    'the deadline must be stopped when the send settles — a stray timer outlives the send (#246)',
  );
  assert.match(
    page,
    /ctrl\.signal\.aborted && !wentSilent/,
    'a deadline expiry must surface as the stall message, not ride the silent intentional-cancel return (#246)',
  );
});

test('the deadlines are sized honestly: idle above the keepalive, connect above the queue cap (#246)', () => {
  const constMs = (name: string): number => {
    const m = new RegExp(`export const ${name} = ([\\d_]+);`).exec(api);
    assert.ok(m, `${name} must be exported as a number literal`);
    return Number(m[1].replace(/_/g, ''));
  };
  // Semantic honesty pin 1: the idle window must sit far ABOVE the proxy's
  // 20 s SSE keepalive (proxy.go keepaliveInterval) — below it, an
  // alive-but-idle stream would be killed and the "hung socket dies" promise
  // becomes a lie in the other direction.
  const idle = constMs('CHAT_STREAM_IDLE_TIMEOUT_MS');
  assert.ok(idle > 20_000, `the idle window (${idle} ms) must exceed the proxy keepalive interval (20 s) or honest streams die (#246)`);
  // Semantic honesty pin 2 (review round): the connect budget must outlast
  // the server's ADMISSION cap — QUEUE_MAX_WAIT_SECONDS defaults to 300 s
  // (internal/config/config.go) and admission.MaxWait bounds the whole
  // candidate walk (proxy.go admissionDeadline) — plus dial/TLS margin.
  // Below that, an honestly queued completion dies pre-header.
  const connect = constMs('CHAT_CONNECT_TIMEOUT_MS');
  assert.ok(
    connect >= 300_000 + 20_000,
    `the connect budget (${connect} ms) must cover the 300 s default admission walk plus dial/TLS margin, or honest queued completions die before headers (#246)`,
  );
  // The factory defaults must BE these constants — falling back to the 30 s
  // JSON default would silently tighten the semantics this file pins
  // (format-sensitive pins, disclosed: a reformat of the signature kills them).
  assert.match(api, /export function startStreamDeadline\(/, 'the deadline factory must be an exported, unit-testable policy of api.ts (#246)');
  assert.match(api, /connectMs: number = CHAT_CONNECT_TIMEOUT_MS/, 'the factory must default to the chat connect budget (#246)');
  assert.match(api, /idleMs: number = CHAT_STREAM_IDLE_TIMEOUT_MS/, 'the factory must default to the chat idle window, not the JSON-request default (#246)');
});

// ---- helper behaviour (rides with the fix: the helpers do not exist pre-fix,
// the #229 forced-inversion shape — the source pins above were the RED) ----

test('authHeaders omits the header with no session — never an empty bearer (#246)', () => {
  store.clear();
  assert.deepEqual(authHeaders(), {}, 'no token must mean NO Authorization header, not "Bearer " + ""');
  store.set(TOKEN_KEY, 'tok123');
  assert.deepEqual(authHeaders(), { Authorization: 'Bearer tok123' });
  store.clear();
});

test('handleUnauthorized wipes the session and runs the handler exactly once (#246)', () => {
  store.set(TOKEN_KEY, 'tok123');
  store.set(USER_KEY, '{"id":1}');
  let calls = 0;
  const prev = setUnauthorizedHandler(() => {
    calls += 1;
  });
  try {
    handleUnauthorized();
    assert.equal(calls, 1, 'the installed handler must run exactly once per 401');
    assert.equal(store.has(TOKEN_KEY), false, 'the stored token must be wiped');
    assert.equal(store.has(USER_KEY), false, 'the stored user record must be wiped');
  } finally {
    setUnauthorizedHandler(prev); // restore, never leave a spy wired to the global path (#140)
  }
  store.clear();
});

test('request() keeps its 401 contract through the extracted helper (#246)', async () => {
  // Behavior-preservation proof for the extraction: the typed client's 401
  // branch must keep its exact contract — same status, same message, handler
  // run once, session wiped — now that the pair lives in handleUnauthorized().
  store.set(TOKEN_KEY, 'tok123');
  let calls = 0;
  const prev = setUnauthorizedHandler(() => {
    calls += 1;
  });
  const realFetch = globalThis.fetch;
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ error: { message: 'nope' } }), { status: 401 })) as unknown as typeof fetch;
  try {
    await assert.rejects(
      request('GET', '/api/anything'),
      (e: unknown) => e instanceof ApiError && e.status === 401 && /Session expired/.test(e.message),
    );
    assert.equal(calls, 1, 'the extraction must not change how often the handler runs');
    assert.equal(store.has(TOKEN_KEY), false, 'request() 401 must still wipe the session');
  } finally {
    globalThis.fetch = realFetch;
    setUnauthorizedHandler(prev);
  }
  store.clear();
});

test('phase 1 bounds pre-header silence, and silence inside its budget survives (#246)', async () => {
  // Real timers with 3-4x margins so loaded CI does not flip the semantics;
  // the injectable budgets keep the whole test well under a second — no
  // minute-long waits to prove a minute-shaped contract.
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

  // Inside budget: an honestly queued or slow-to-answer request keeps its
  // chance — the connect phase must NOT fire early.
  let fired = 0;
  let wd = startStreamDeadline(() => {
    fired += 1;
  }, 400, 50);
  await sleep(100);
  assert.equal(fired, 0, 'silence inside the connect budget must not fire');
  wd.stop();

  // Beyond budget: the pre-header hang dies — the socket that never answers.
  fired = 0;
  wd = startStreamDeadline(() => {
    fired += 1;
  }, 100, 50_000);
  await sleep(300);
  assert.equal(fired, 1, 'pre-header silence past the connect budget must fire exactly once');
  wd.stop();
});

test('the phase switch happens exactly at headersArrived() (#246)', async () => {
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
  // Size-SWAPPED budgets make the boundary observable fast: the connect
  // budget is huge, the idle window tiny. A 150 ms quiet spell cannot fire
  // before the switch (still on the long connect budget) and MUST fire after
  // it (now on the short idle window) — so the fire timing proves the switch
  // happened at headersArrived() and nowhere else.
  let fired = 0;
  const wd = startStreamDeadline(() => {
    fired += 1;
  }, 60_000, 100);
  await sleep(150);
  assert.equal(fired, 0, 'pre-switch silence runs on the CONNECT budget — a 150 ms quiet spell must not fire');
  wd.headersArrived();
  await sleep(250);
  assert.equal(fired, 1, 'post-switch silence runs on the IDLE window — it must fire');
  wd.stop();
});

test('post-header idle semantics: touch re-arms, untouched dies, stop is inert (#246)', async () => {
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

  // The honest-stream arm: chunks (or keepalives) arriving inside the window
  // reset the deadline — a long generation survives past any total-duration
  // cap.
  let fired = 0;
  let wd = startStreamDeadline(() => {
    fired += 1;
  }, 60_000, 100);
  wd.headersArrived();
  for (let i = 0; i < 3; i++) {
    await sleep(40);
    wd.touch();
  }
  assert.equal(fired, 0, 're-arming within the idle window must reset the deadline');
  await sleep(300);
  assert.equal(fired, 1, 'after the last touch the idle deadline must expire');
  wd.stop();

  // stop() makes the handle inert: no late fire, touch/headersArrived no-op.
  fired = 0;
  wd = startStreamDeadline(() => {
    fired += 1;
  }, 100, 100);
  wd.stop();
  wd.touch();
  wd.headersArrived();
  await sleep(300);
  assert.equal(fired, 0, 'a stopped deadline must never fire');
});