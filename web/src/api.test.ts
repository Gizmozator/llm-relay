// Fetch-core pins for api.ts (ticket #41): every request carries an abort
// deadline, a hung server surfaces as a timeout error instead of a promise
// that never settles, and a per-call override shortens it. The session
// helpers read localStorage at call time, so a minimal stub is installed
// before any request runs (node has neither localStorage nor a real server).
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ApiError,
  BENCHMARK_TIMEOUT_MS,
  DEFAULT_REQUEST_TIMEOUT_MS,
  EXPORT_TIMEOUT_MS,
  request,
} from './api.ts';

const store = new Map<string, string>();
(globalThis as Record<string, unknown>).localStorage = {
  getItem: (k: string) => store.get(k) ?? null,
  setItem: (k: string, v: string) => void store.set(k, v),
  removeItem: (k: string) => void store.delete(k),
};

const realFetch = globalThis.fetch;
test.after(() => {
  globalThis.fetch = realFetch;
});

test('a never-settling fetch is aborted at the timeout and surfaces as an ApiError', async () => {
  globalThis.fetch = ((_url: unknown, init?: { signal?: AbortSignal | null }) =>
    new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => {
        const err = new Error('The operation was aborted due to timeout');
        err.name = 'TimeoutError';
        reject(err);
      });
    })) as unknown as typeof fetch;

  await assert.rejects(
    request('GET', '/api/never-answers', { timeoutMs: 25 }),
    (e: unknown) =>
      e instanceof ApiError && e.status === 0 && /timed out/i.test(e.message),
  );
});

test('requests carry an abort signal by default and parse JSON on success', async () => {
  let sawSignal = false;
  globalThis.fetch = (async (_url: unknown, init?: { signal?: AbortSignal | null }) => {
    sawSignal = init?.signal != null;
    return new Response(JSON.stringify({ ok: true }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  }) as unknown as typeof fetch;

  const data = await request<{ ok: boolean }>('GET', '/api/ok');
  assert.deepEqual(data, { ok: true });
  assert.ok(sawSignal, 'the default deadline must ride every request');
});

test('a connection refusal keeps the plain network-error message', async () => {
  globalThis.fetch = (async () => {
    throw new TypeError('fetch failed');
  }) as unknown as typeof fetch;

  await assert.rejects(
    request('GET', '/api/down'),
    (e: unknown) => e instanceof ApiError && e.status === 0 && /not reachable/i.test(e.message),
  );
});

test('deadline expiring during body streaming surfaces as a timeout, not a null success', async () => {
  // The medium the ocr round flagged: headers arrive, the body stalls, the
  // signal fires mid res.json() — the old catch{} swallowed that and
  // resolved `null as T` (pages render "no rows" instead of the banner).
  globalThis.fetch = (async () =>
    ({
      status: 200,
      ok: true,
      json: async () => {
        const err = new Error('body stream aborted');
        err.name = 'TimeoutError';
        throw err;
      },
    })) as unknown as typeof fetch;

  await assert.rejects(
    request('GET', '/api/slow-body'),
    (e: unknown) => e instanceof ApiError && e.status === 0 && /timed out/i.test(e.message),
  );
});

test('a genuine non-JSON body still resolves as the null body (not a timeout)', async () => {
  globalThis.fetch = (async () =>
    ({
      status: 200,
      ok: true,
      json: async () => {
        throw new SyntaxError('Unexpected token <');
      },
    })) as unknown as typeof fetch;

  assert.equal(await request<null>('GET', '/api/html'), null);
});

test('long server budgets outlast their handlers (#41 ocr round, HIGH)', () => {
  // The benchmark handler runs up to 10 min server-side (admin.go); the
  // client must wait longer or slow models die client-side while the
  // server still holds the bench lock.
  assert.ok(BENCHMARK_TIMEOUT_MS >= 10 * 60_000 + 30_000, 'benchmark budget must exceed the server 10 min');
  // The CSV export streams up to 50k rows: bounded, but far above the
  // ordinary default.
  assert.ok(EXPORT_TIMEOUT_MS > DEFAULT_REQUEST_TIMEOUT_MS);
});
