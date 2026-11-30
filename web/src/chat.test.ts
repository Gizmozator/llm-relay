// Chat page pins (#87): the pure stream/speed/cost math, and source-level
// pins for the page wiring (nav entry gated on the flag, pickers present,
// attribution wording, and — load-bearing — NO conversation persistence:
// the ephemeral promise is the feature's privacy stance).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  createChatStreamParser,
  computeSpeeds,
  estimateCostMicro,
  fmtSpeed,
  fmtMs,
} from './chat.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---- SSE parser ----------------------------------------------------------

test('parser extracts content deltas across split chunks', () => {
  const p = createChatStreamParser();
  let out = p('data: {"choices":[{"delta":{"content":"Hel');
  assert.equal(out.content, ''); // line not terminated yet
  out = p('lo"}}]}\n\ndata: {"choices":[{"delta":{"content":" world"}}]}\n\n');
  assert.equal(out.content, 'Hello world');
});

test('parser reads the final usage chunk and [DONE]', () => {
  const p = createChatStreamParser();
  const out = p(
    'data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}\n\n' +
      'data: [DONE]\n\n',
  );
  assert.deepEqual(out.usage, { prompt: 7, completion: 3 });
  assert.equal(out.done, true);
});

test('parser ignores keepalive comments and unparseable payloads', () => {
  const p = createChatStreamParser();
  const out = p(': keepalive\n\ndata: {broken json\n\ndata: {"choices":[{"delta":{"content":"x"}}]}\n\n');
  assert.equal(out.content, 'x');
  assert.equal(out.done, false);
  assert.equal(out.usage, undefined);
});

test('parser handles CRLF lines', () => {
  const p = createChatStreamParser();
  const out = p('data: {"choices":[{"delta":{"content":"crlf"}}]}\r\n\r\n');
  assert.equal(out.content, 'crlf');
});

// ---- speed math ----------------------------------------------------------

test('computeSpeeds matches the benchmark formulas', () => {
  // 100 completion tokens in 2000ms of generation → 50 t/s;
  // 1600 prompt tokens in 1000ms TTFT → 1600 t/s.
  const s = computeSpeeds({ ttftMs: 1000, totalMs: 3000, prompt: 1600, completion: 100 });
  assert.equal(s.tg, 50);
  assert.equal(s.pp, 1600);
});

test('computeSpeeds guards every divide by zero', () => {
  assert.deepEqual(computeSpeeds({ ttftMs: 0, totalMs: 0, prompt: 0, completion: 0 }), {
    tg: null,
    pp: null,
  });
  // total == ttft (no measured generation window) must not divide by 0.
  const s = computeSpeeds({ ttftMs: 500, totalMs: 500, prompt: 10, completion: 10 });
  assert.equal(s.tg, null);
  assert.equal(s.pp, 20);
  // Missing usage must not invent speeds.
  const u = computeSpeeds({ ttftMs: 100, totalMs: 1000, prompt: 0, completion: 0 });
  assert.equal(u.tg, null);
  assert.equal(u.pp, null);
});

test('computeSpeeds never returns NaN or Infinity', () => {
  for (const t of [
    { ttftMs: 0, totalMs: 10, prompt: 5, completion: 5 },
    { ttftMs: 10, totalMs: 0, prompt: 5, completion: 5 },
    { ttftMs: -1, totalMs: -2, prompt: 3, completion: 3 },
  ]) {
    const s = computeSpeeds(t);
    for (const v of [s.tg, s.pp]) {
      assert.ok(v === null || (isFinite(v) && !Number.isNaN(v)));
    }
  }
});

// ---- cost estimate -------------------------------------------------------

test('estimateCostMicro mirrors the relay per-1M billing', () => {
  // 1M prompt tokens at 100 micro/1M → 100 micro; 2M out at 200 → 400.
  assert.equal(estimateCostMicro(100, 200, 1_000_000, 2_000_000), 500);
  // Half-up rounding per component (matches pricing.mulDiv).
  assert.equal(estimateCostMicro(1, 0, 500_000, 0), 1); // 0.5 → 1
  assert.equal(estimateCostMicro(0, 0, 123, 456), 0);
});

test('speed and ms formatters stay compact', () => {
  assert.equal(fmtSpeed(1612), '1.6k');
  assert.equal(fmtSpeed(43), '43');
  assert.equal(fmtSpeed(null), '–');
  assert.equal(fmtMs(1234), '1.2s');
  assert.equal(fmtMs(87), '87ms');
});

// ---- page wiring (source-level pins, no DOM harness) ----------------------

const page = src('./pages/Chat.tsx');
const layout = src('./Layout.tsx');
const app = src('./App.tsx');
const routes = src('./routes.ts');
const api = src('./api.ts');

test('route + nav entry exist and the nav gates on the CHAT_PAGE flag', () => {
  assert.ok(routes.includes("chat: '/chat'"), 'ROUTES.chat missing');
  assert.ok(app.includes('childPath(ROUTES.chat)'), 'App does not wire the chat route');
  assert.ok(layout.includes('useChatPage'), 'Layout does not read the chat flag');
  assert.ok(/chatOn && \(\s*<NavLink to=\{ROUTES.chat\}/.test(layout), 'nav entry not gated on the flag');
});

test('page carries the pickers and the debug framing', () => {
  assert.ok(page.includes('Usage counted to:'), 'key picker must be labelled as attribution');
  assert.ok(page.includes('api.keys'), 'key picker source missing');
  assert.ok(page.includes('api.getModels'), 'model picker source missing');
  assert.ok(page.includes('api.chatBackends'), 'backend pin picker source missing');
  assert.ok(page.includes('(fed)'), 'fed models must be marked in the picker');
  assert.ok(page.includes('Pin backend'), 'pin dropdown label missing');
  assert.ok(page.includes('Clear'), 'clear button missing');
  assert.ok(page.includes('not saved'), 'ephemeral promise must be visible');
});

test('no conversation persistence: the page never touches web storage', () => {
  // The privacy stance: conversations are browser-MEMORY only. The JWT
  // lives in api.ts (session auth) — the chat page itself must never read
  // or write localStorage/sessionStorage, so a reload cannot restore text.
  assert.ok(!/localStorage|sessionStorage/.test(page), 'Chat.tsx touches web storage');
  assert.ok(!/localStorage|sessionStorage/.test(src('./chat.ts')), 'chat.ts touches web storage');
});

test('streaming goes through fetch + ReadableStream, not EventSource', () => {
  assert.ok(page.includes("fetch('/api/chat/completions'"), 'chat must POST through fetch');
  assert.ok(page.includes('getReader()'), 'stream must be consumed via ReadableStream');
  assert.ok(!page.includes('EventSource'), 'EventSource cannot carry a POST body');
});

test('api surface: flag, fed marker, pin list endpoint', () => {
  assert.ok(api.includes('chat_page?: boolean'), 'Info.chat_page flag missing');
  assert.ok(api.includes('fed?: boolean'), 'PublicModel.fed marker missing');
  assert.ok(api.includes("'/api/chat/backends'"), 'pin list endpoint missing');
});
