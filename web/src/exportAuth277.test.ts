// Fail-first pins for #277 — completing the #246 401-policy extraction on the
// CSV export path. downloadUsageRequestsCsv hand-rolled BOTH halves of the
// policy api.ts's "The ONE 401 policy" docstring claims is universal: the
// token-aware Authorization build (authHeaders()) and the 401 logout pair
// (handleUnauthorized()). The defect is STRUCTURAL — the duplication
// contradicts the universality claim TODAY, and any future change to
// session-wipe or handler semantics must be made twice: the export path can
// silently drift from the policy the docstring says governs everything.
//
// The ticket adjudicated behavioral equivalence leg-by-leg BEFORE choosing the
// fix, and it HOLDS on the real tree: header omission (inline `if (token)` is
// the same statement sequence authHeaders() runs), storage wipe (clearSession()
// both ways), handler-once (onUnauthorized() is read at call time in both the
// inline copy and the helper), thrown error (both throw
// ApiError('Session expired — please log in again.', 401); handleUnauthorized()
// does NOT throw — request() supplies its own ApiError after calling it, and
// the fix keeps the export's identical throw). So:
//   - the SHAPE pins below are the pre-fix RED (the inline spellings die);
//   - the BEHAVIOUR arms pass pre-fix BY DESIGN — they pin the observable
//     contract the extraction must preserve, per the #241 lesson that pure
//     source pins die to reformats (paired, not either/or).
// No DOM harness here (node --test only): both behaviour arms stub fetch and
// settle on the rejection BEFORE any blob/DOM work runs, mirroring the
// api.test.ts / chatPolicy246.test.ts harness.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { ApiError, downloadUsageRequestsCsv, setUnauthorizedHandler } from './api.ts';

const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

// The session helpers read localStorage at call time; node has neither
// localStorage nor a server, so a minimal stub goes in before any call
// (chatPolicy246.test.ts pattern). The key names ARE the storage contract:
// a rename here must fail the suite, not silently drift.
const store = new Map<string, string>();
(globalThis as Record<string, unknown>).localStorage = {
  getItem: (k: string) => store.get(k) ?? null,
  setItem: (k: string, v: string) => void store.set(k, v),
  removeItem: (k: string) => void store.delete(k),
};
const TOKEN_KEY = 'llmrel…oken';
const USER_KEY = 'llmrel…user';

/** The export function's source, sliced to EOF — downloadUsageRequestsCsv is
 *  the LAST declaration in api.ts today; if code ever lands after it, the
 *  negative arms over-slice and can only fail closed (disclosed). */
function exportFn(): string {
  const m = 'export async function downloadUsageRequestsCsv(';
  const a = api.indexOf(m);
  assert.notEqual(a, -1, `start marker missing: ${m}`);
  return api.slice(a);
}

/** Slice between two markers INSIDE the export function (fails loudly). */
function withinFn(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
}

// ---- 1. the auth build is the SHARED one -----------------------------------

test('the CSV export builds its auth headers through the shared authHeaders() (#277)', () => {
  const fn = exportFn();
  // PRE-FIX RED: main spells `const token = getToken(); if (token) headers[...] = 'Bearer ' + token;`
  // — a second copy of the omit-when-no-token build the extraction centralized.
  assert.match(
    fn,
    /headers\s*=\s*authHeaders\(\)/,
    'the export headers must BE authHeaders() — the token-aware build exists once (#246/#277)',
  );
  assert.ok(!fn.includes('getToken'), 'the export must not read the raw token — authHeaders() owns it (#277)');
  assert.ok(!/Bearer/.test(fn), 'the export must not spell a Bearer header itself (#277)');
});

// ---- 2. the 401 branch DELEGATES to handleUnauthorized() -------------------

test('the CSV export delegates its 401 branch to handleUnauthorized() (#277)', () => {
  const branch = withinFn(exportFn(), 'if (res.status === 401)', 'if (!res.ok)');
  // PRE-FIX RED: main inlines `clearSession(); onUnauthorized();` — a second
  // copy of the pair the extraction was made to centralize.
  assert.match(
    branch,
    /handleUnauthorized\(\);/,
    "the export's 401 branch must call handleUnauthorized() — the ONE policy (#246/#277)",
  );
  assert.ok(
    !/clearSession\(\);\s*onUnauthorized\(\);/.test(branch),
    'the 401 branch must not inline the pair anymore — the helper is the single implementation (#277)',
  );
});

// ---- 3. behaviour: omit-without-token, bearer-with-token -------------------

test('the CSV export omits Authorization with no session and sends the bearer with one (#277)', async () => {
  // Equivalence-preservation arm (passes pre-fix BY DESIGN — the inline copy
  // is observably equivalent today; that is the ticket's verified premise,
  // not an accident). Kills the dropped-omission mutant: an unconditional
  // `'Bearer ' + token` sends an EMPTY bearer with no session. A 500 (empty
  // body) settles the call before any blob/DOM work, so the arm needs no DOM.
  store.clear();
  let seen: Record<string, string> | undefined;
  const realFetch = globalThis.fetch;
  globalThis.fetch = (async (_url: unknown, init?: { headers?: Record<string, string> }) => {
    seen = init?.headers;
    return new Response('', { status: 500 });
  }) as unknown as typeof fetch;
  try {
    await assert.rejects(
      downloadUsageRequestsCsv(false, { from: '2026-01-01', to: '2026-01-02' }),
      (e: unknown) => e instanceof ApiError && e.status === 500,
      'a 500 export must surface as an ApiError',
    );
    assert.ok(
      seen !== undefined && !('Authorization' in seen),
      'no token must mean NO Authorization header, never an empty bearer (#277)',
    );
    store.set(TOKEN_KEY, 'tok123');
    await assert.rejects(
      downloadUsageRequestsCsv(false, { from: '2026-01-01', to: '2026-01-02' }),
      (e: unknown) => e instanceof ApiError && e.status === 500,
    );
    assert.equal(seen?.['Authorization'], 'Bearer tok123', 'with a session the export must send the shared bearer (#277)');
  } finally {
    globalThis.fetch = realFetch;
  }
  store.clear();
});

// ---- 4. behaviour: the ONE 401 contract on the export path ------------------

test('the CSV export keeps the ONE 401 contract: wipe, handler once, session-expired error (#277)', async () => {
  // Equivalence-preservation arm (passes pre-fix BY DESIGN). request()'s
  // identical contract is pinned in chatPolicy246; this is the export
  // path's share. Kills swallow mutants (no throw / no wipe / handler
  // skipped or doubled) and message-drift mutants.
  store.set(TOKEN_KEY, 'tok123');
  store.set(USER_KEY, '{"id":1}');
  let calls = 0;
  const prev = setUnauthorizedHandler(() => {
    calls += 1;
  });
  const realFetch = globalThis.fetch;
  globalThis.fetch = (async () => new Response('', { status: 401 })) as unknown as typeof fetch;
  try {
    await assert.rejects(
      downloadUsageRequestsCsv(true, { from: '2026-01-01', to: '2026-01-02' }),
      (e: unknown) =>
        e instanceof ApiError &&
        e.status === 401 &&
        e.message === 'Session expired — please log in again.',
      'the export 401 must throw the SAME ApiError request() throws (#277)',
    );
    assert.equal(calls, 1, 'the installed handler must run exactly once per export 401');
    assert.equal(store.has(TOKEN_KEY), false, 'the export 401 must wipe the stored token');
    assert.equal(store.has(USER_KEY), false, 'the export 401 must wipe the stored user');
  } finally {
    globalThis.fetch = realFetch;
    setUnauthorizedHandler(prev); // restore, never leave a spy wired to the global path (#140)
  }
  store.clear();
});
