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
  api,
  passwordTooLong,
  passwordTooShort,
  request,
} from './api.ts';
import { buildSettingsPut } from './settingsPut.ts';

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

test('a transport error mid-body is an error, not a null success (#50)', async () => {
  // The remaining hole after #41: the body dies with a non-SyntaxError
  // (connection reset while the chunked stream is still arriving). Only a
  // parse miss means "no body"; this one must reach the page as an error.
  globalThis.fetch = (async () =>
    ({
      status: 200,
      ok: true,
      json: async () => {
        throw new TypeError('network error while reading the body');
      },
    })) as unknown as typeof fetch;

  await assert.rejects(
    request('GET', '/api/truncated-body'),
    (e: unknown) => e instanceof ApiError && e.status === 0 && /interrupted/i.test(e.message),
  );
});

test('a failed status whose body dies keeps its HTTP code (#50 ocr)', async () => {
  // A 409 whose body is truncated after the headers: the status is the
  // informative part and callers branch on it, so the transport-error branch
  // must not replace it with a status-0 "interrupted".
  globalThis.fetch = (async () =>
    ({
      status: 409,
      ok: false,
      json: async () => {
        throw new TypeError('network error while reading the body');
      },
    })) as unknown as typeof fetch;

  await assert.rejects(
    request('GET', '/api/conflict-truncated'),
    (e: unknown) => e instanceof ApiError && e.status === 409,
  );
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

test('putSettings ships the built body verbatim — every changed field reaches the wire (scan2 ocr HIGH)', async () => {
  // buildSettingsPut returns the snake_case WIRE body; putSettings used to
  // declare camelCase options and re-map them itself, so feeding it the
  // pre-built body silently shipped {"currency":...} alone while the page
  // toasted "Settings saved.". This test is the shape agreement pin: if
  // either side drifts back, the captured body loses keys and this dies.
  let sent: Record<string, unknown> | null = null;
  globalThis.fetch = (async (_url: unknown, init?: { body?: string }) => {
    sent = JSON.parse(String(init?.body)) as Record<string, unknown>;
    return new Response(JSON.stringify({}), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  }) as unknown as typeof fetch;

  const body = buildSettingsPut(
    {
      currency: 'EUR',
      retention_days: 0,
      version_warn: true,
      user_backends: false,
      user_backends_allow_private: false,
    },
    {
      currency: 'USD',
      retentionDays: 90,
      versionWarn: false,
      userBackends: true,
      userBackendsAllowPrivate: true,
    },
  );
  await api.putSettings(body);
  assert.ok(sent, 'the PUT must reach fetch');
  // Snake_case on the wire, all five fields present (every edit moved).
  assert.deepEqual(sent, {
    currency: 'USD',
    retention_days: 90,
    version_warn: false,
    user_backends: true,
    user_backends_allow_private: true,
  });
});

test('putSettings drops untouched fields — the tri-state reaches the wire', async () => {
  // Rule 1 end-to-end: an untouched optional field must be ABSENT from the
  // emitted JSON (undefined is dropped by JSON.stringify), so the server
  // leaves it alone instead of taking a stale value.
  let sent: Record<string, unknown> | null = null;
  globalThis.fetch = (async (_url: unknown, init?: { body?: string }) => {
    sent = JSON.parse(String(init?.body)) as Record<string, unknown>;
    return new Response(JSON.stringify({}), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  }) as unknown as typeof fetch;

  await api.putSettings(
    buildSettingsPut(
      {
        currency: 'EUR',
        retention_days: 90,
        version_warn: true,
        user_backends: true,
        user_backends_allow_private: false,
      },
      { currency: 'EUR', retentionDays: 90, versionWarn: false },
    ),
  );
  assert.ok(sent, 'the PUT must reach fetch');
  assert.deepEqual(sent, { currency: 'EUR', version_warn: false });
});

// ---- password policy mirrors the server's byte rule (#140) ----------------

test('passwordTooShort counts UTF-8 bytes, not UTF-16 code units (#140)', () => {
  assert.equal(passwordTooShort('abc'), true); // 3 bytes < 8
  assert.equal(passwordTooShort('1234567'), true); // 7 bytes < 8
  assert.equal(passwordTooShort('12345678'), false); // exactly 8
  // 5 CJK characters are 15 bytes: valid server-side (Go len() counts
  // bytes), yet the old .length check rejected them client-side.
  assert.equal(passwordTooShort('パスワード'), false);
});

test('passwordTooLong mirrors the server 72-byte bcrypt cap (#140)', () => {
  assert.equal(passwordTooLong('a'.repeat(72)), false);
  assert.equal(passwordTooLong('a'.repeat(73)), true);
  // 24 CJK characters are 72 bytes and fit; 25 are 75 bytes and would only
  // fail after a round-trip without this client-side mirror.
  assert.equal(passwordTooLong('あ'.repeat(24)), false);
  assert.equal(passwordTooLong('あ'.repeat(25)), true);
});
