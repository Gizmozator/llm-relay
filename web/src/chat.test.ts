// Chat page pins (#87, #89): the pure stream/speed/cost math, and source-level
// pins for the page wiring (nav entry gated on the flag, pickers present,
// attribution wording, and — load-bearing — NO conversation persistence:
// the ephemeral promise is the feature's privacy stance).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  createChatStreamParser,
  MAX_LINE_CHARS,
  computeSpeeds,
  estimateCostMicro,
  costLabel,
  firstTokenMs,
  fmtSpeed,
  fmtMs,
  isFreeModel,
  markThinking,
  patchLastAssistant,
  rollbackTurn,
} from './chat.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---- SSE parser ----------------------------------------------------------

test('parser extracts content deltas across split chunks', () => {
  const p = createChatStreamParser();
  let out = p.push('data: {"choices":[{"delta":{"content":"Hel');
  assert.equal(out.content, ''); // line not terminated yet
  out = p.push('lo"}}]}\n\ndata: {"choices":[{"delta":{"content":" world"}}]}\n\n');
  assert.equal(out.content, 'Hello world');
});

test('parser reads the final usage chunk and [DONE]', () => {
  const p = createChatStreamParser();
  const out = p.push(
    'data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}\n\n' +
      'data: [DONE]\n\n',
  );
  assert.deepEqual(out.usage, { prompt: 7, completion: 3 });
  assert.equal(out.done, true);
});

test('parser ignores keepalive comments and unparseable payloads', () => {
  const p = createChatStreamParser();
  const out = p.push(': keepalive\n\ndata: {broken json\n\ndata: {"choices":[{"delta":{"content":"x"}}]}\n\n');
  assert.equal(out.content, 'x');
  assert.equal(out.done, false);
  assert.equal(out.usage, undefined);
});

test('parser handles CRLF lines', () => {
  const p = createChatStreamParser();
  const out = p.push('data: {"choices":[{"delta":{"content":"crlf"}}]}\r\n\r\n');
  assert.equal(out.content, 'crlf');
});

test('flush parses a final line the upstream never terminated', () => {
  // An engine that closes the socket right after the usage line (no trailing
  // \n) must not silently lose it: without the flush the reply would read as
  // truncated AND the token counts would vanish from the diagnostics line.
  const p = createChatStreamParser();
  const mid = p.push('data: {"choices":[{"delta":{"content":"hi"}}]}\n\n');
  assert.equal(mid.content, 'hi');
  const tail = p.push('data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4}}');
  assert.equal(tail.usage, undefined); // still buffered, no newline yet
  const flushed = p.flush();
  assert.deepEqual(flushed.usage, { prompt: 9, completion: 4 });
});

test('#140 an un-terminated buffer over the cap is dropped, not buffered forever', () => {
  // A garbage body with no newline (gzipped/HTML error page through the
  // reader) must not grow the buffer and re-scan it on every push.
  const p = createChatStreamParser();
  const out = p.push('x'.repeat(MAX_LINE_CHARS + 1));
  assert.equal(out.dropped, true);
  assert.equal(out.content, '');
  // The tail was dropped, not wedged: real lines after it still parse.
  const next = p.push('data: {"choices":[{"delta":{"content":"back"}}]}\n\n');
  assert.equal(next.content, 'back');
  assert.equal(next.dropped, undefined);
});

test('#140 a large but line-terminated stream is never dropped', () => {
  // The cap guards the un-terminated tail only: complete lines are drained
  // before it is checked, so a legitimately huge payload passes through.
  const p = createChatStreamParser();
  const big = 'data: {"choices":[{"delta":{"content":"' + 'a'.repeat(MAX_LINE_CHARS) + '"}}]}\n\n';
  const out = p.push(big);
  assert.equal(out.dropped, undefined);
  assert.equal(out.content.length, MAX_LINE_CHARS);
});

test('flush also recovers an unterminated [DONE] and is idempotent', () => {
  const p = createChatStreamParser();
  p.push('data: {"choices":[{"delta":{"content":"x"}}]}\n\ndata: [DONE]');
  const flushed = p.flush();
  assert.equal(flushed.done, true);
  // Nothing left in the buffer: a second flush is a clean no-op.
  const again = p.flush();
  assert.deepEqual(
    { ...again, usage: again.usage ?? null },
    { content: '', reasoning: false, usage: null, done: false },
  );
});

// ---- reasoning_content deltas (#89) ---------------------------------------

test('parser flags reasoning_content deltas without leaking them into content', () => {
  // Reasoning engines stream thinking tokens as delta.reasoning_content
  // BEFORE any visible content. The flag must light up (so TTFT can stop
  // there) while the thinking text never enters the reply text.
  const p = createChatStreamParser();
  const out = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":"think "}}]}\n\n' +
      'data: {"choices":[{"delta":{"reasoning_content":"hard"}}]}\n\n',
  );
  assert.equal(out.reasoning, true);
  assert.equal(out.content, '');
});

test('parser separates the reasoning phase from the answer in a mixed stream', () => {
  const p = createChatStreamParser();
  const think = p.push('data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}\n\n');
  assert.equal(think.reasoning, true);
  assert.equal(think.content, '');
  const answer = p.push('data: {"choices":[{"delta":{"content":"42"}}]}\n\n');
  assert.equal(answer.reasoning, false); // per-push flag, not sticky
  assert.equal(answer.content, '42');
  // A single push carrying both kinds: content lands, flag still reports
  // the reasoning tokens that arrived in that same push.
  const both = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":"z"}}]}\n\n' +
      'data: {"choices":[{"delta":{"content":"!"}}]}\n\n',
  );
  assert.equal(both.reasoning, true);
  assert.equal(both.content, '!');
});

test('parser does not flag reasoning on content-only or empty reasoning deltas', () => {
  const p = createChatStreamParser();
  const plain = p.push('data: {"choices":[{"delta":{"content":"x"}}]}\n\n');
  assert.equal(plain.reasoning, false);
  assert.equal(plain.content, 'x');
  // Engines echo reasoning_content as "" or null on final chunks: neither
  // is a token, so neither may start the clock.
  const echo = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":"","content":"y"}}]}\n\n' +
      'data: {"choices":[{"delta":{"reasoning_content":null}}]}\n\n',
  );
  assert.equal(echo.reasoning, false);
  assert.equal(echo.content, 'y');
});

test('parser flags array-shaped reasoning_content parts (#89 fix round)', () => {
  // Compat upstreams may stream reasoning as a content-part ARRAY (the
  // shape internal/proxy's flattenContent handles server-side): text
  // parts carry `text`, Anthropic thinking blocks carry `thinking`.
  const p = createChatStreamParser();
  const textPart = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":[{"type":"text","text":"hmm"}]}}]}\n\n',
  );
  assert.equal(textPart.reasoning, true);
  assert.equal(textPart.content, ''); // array text must never leak either
  const thinkPart = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":[{"type":"thinking","thinking":"deep"}]}}]}\n\n',
  );
  assert.equal(thinkPart.reasoning, true);
  // Junk parts — empty text, null entries, non-text types — are not tokens.
  const junk = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":[{"type":"text","text":""},null,{"type":"image"}]}}]}\n\n',
  );
  assert.equal(junk.reasoning, false);
  // An empty array (final-chunk echo) is not a token either.
  const echo = p.push(
    'data: {"choices":[{"delta":{"reasoning_content":[]}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}\n\n',
  );
  assert.equal(echo.reasoning, false);
  assert.deepEqual(echo.usage, { prompt: 1, completion: 2 });
});

test('flush reports reasoning tokens from an unterminated reasoning line', () => {
  const p = createChatStreamParser();
  p.push('data: {"choices":[{"delta":{"reasoning_content":"tail-thought"}}]}');
  const flushed = p.flush();
  assert.equal(flushed.reasoning, true);
  assert.equal(flushed.content, '');
});

// ---- TTFT on the first token of any kind (#89) -----------------------------

test('firstTokenMs stamps TTFT on the first token of any kind', () => {
  // The #89 fix: a reasoning-only chunk starts the clock. The old
  // content-only gate made the whole thinking phase count as prefill
  // (PP collapse) and shrank the TG window (inflated TG).
  assert.equal(firstTokenMs({ content: '', reasoning: true }, 0, 21600), 21600);
  assert.equal(firstTokenMs({ content: 'hi', reasoning: false }, 0, 50), 50);
  assert.equal(firstTokenMs({ content: 'hi', reasoning: true }, 0, 60), 60);
});

test('firstTokenMs never re-stamps and ignores tokenless chunks', () => {
  // First arrival wins: later chunks must not move TTFT.
  assert.equal(firstTokenMs({ content: 'more', reasoning: true }, 123, 999), null);
  // Keepalive / usage-only chunks carry no token: nothing to stamp.
  assert.equal(firstTokenMs({ content: '', reasoning: false }, 0, 77), null);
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

test('computeSpeeds refuses TG when no first token was ever measured', () => {
  // ttftMs == 0 means the parser never saw a content token (engine errored
  // mid-stream, usage arrived alone). genMs would silently equal totalMs —
  // a TG that includes prefill, contradicting the documented formula.
  const s = computeSpeeds({ ttftMs: 0, totalMs: 5000, prompt: 100, completion: 50 });
  assert.equal(s.tg, null);
  assert.equal(s.pp, null);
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

test('estimateCostMicro clamps inputs AND the sum to the safe integer range (#141)', () => {
  // Input clamp: non-finite or negative operands render as 0, never NaN.
  assert.equal(estimateCostMicro(NaN, 200, 1000, 1000), 0);
  assert.equal(estimateCostMicro(100, -5, 1000, 1000), 0);
  // Result clamp: each component is finite and passes the input guard, but
  // the SUM exceeds Number.MAX_SAFE_INTEGER — it must clamp, not overflow.
  const huge = Number.MAX_SAFE_INTEGER; // per-1M price: component ≈ 9e15
  assert.ok(estimateCostMicro(huge, huge, 1e6, 1e6) === Number.MAX_SAFE_INTEGER);
  assert.ok(Number.isSafeInteger(estimateCostMicro(1e12, 1e12, 1e6, 1e6)));
});

test('costLabel says free from the PRICE, never the rounded estimate (#89)', () => {
  // A free model (catalog price 0/0) must not read "≈ 0.0000 EUR".
  assert.ok(isFreeModel(0, 0));
  assert.equal(costLabel(0, 'EUR', true), 'free');
  // The trap the estimate-based inference fell into: a PAID model with a
  // short reply also rounds to 0 micro — it is cheap, not free.
  assert.equal(estimateCostMicro(100, 200, 10, 10), 0);
  assert.ok(!isFreeModel(100, 200));
  assert.ok(!isFreeModel(0, 200)); // half-free is not free
  assert.ok(!isFreeModel(100, 0));
  assert.equal(costLabel(0, 'EUR', false), '≈ 0.0000 EUR');
  // Non-zero keeps the dashboard money format.
  assert.equal(costLabel(400, 'EUR', false), '≈ 0.0004 EUR');
});

test('speed and ms formatters stay compact', () => {
  assert.equal(fmtSpeed(1612), '1.6k');
  assert.equal(fmtSpeed(43), '43');
  assert.equal(fmtSpeed(null), '–');
  assert.equal(fmtMs(1234), '1.2s');
  assert.equal(fmtMs(87), '87ms');
});

// ---- list lifecycle helpers (stream outliving its conversation) -----------

test('patchLastAssistant no-ops on an empty or non-assistant-terminated list', () => {
  const empty: { role: string; content: string }[] = [];
  // The exact crash the guards exist for: a stream still delivering after
  // Clear emptied the transcript. Old code wrote index -1 silently.
  assert.equal(patchLastAssistant(empty, (m) => ({ ...m, content: m.content + 'x' })), empty);
  const userLast = [
    { role: 'user', content: 'hi' },
    { role: 'user', content: 'again' },
  ];
  const out = patchLastAssistant(userLast, (m) => ({ ...m, content: m.content + 'x' }));
  assert.equal(out, userLast); // same reference: untouched
  const assistantLast = [
    { role: 'user', content: 'hi' },
    { role: 'assistant', content: 'hel' },
  ];
  const patched = patchLastAssistant(assistantLast, (m) => ({ ...m, content: m.content + 'lo' }));
  assert.equal(patched[1].content, 'hello');
  assert.equal(assistantLast[1].content, 'hel'); // input not mutated
});

test('markThinking patches once, then no-ops while the flag is already up (#89 fix round)', () => {
  // The re-render guard: a reasoning engine streams thinking deltas by the
  // thousand; every one of them re-creating the array (new identity, full
  // re-render, scroll effect) for a state that cannot change is the waste
  // this guard kills. Same reference = React bails out.
  const base = [
    { role: 'user', content: 'q' },
    { role: 'assistant', content: '' },
  ];
  const first = markThinking(base);
  assert.notEqual(first, base); // first reasoning delta: the flag goes up
  assert.equal(first[1].thinking, true);
  assert.equal(first[0], base[0]); // earlier turns untouched
  // Every later thinking-only delta returns the SAME array.
  assert.equal(markThinking(first), first);
  // An explicitly cleared flag (content arrived, next turn) re-arms.
  const cleared = [{ role: 'assistant', content: 'a', thinking: false }];
  assert.equal(markThinking(cleared)[0].thinking, true);
  // Degenerate shapes never patch.
  const empty: { role: string }[] = [];
  assert.equal(markThinking(empty), empty);
  const userLast = [{ role: 'user', content: 'u' }];
  assert.equal(markThinking(userLast), userLast);
});

test('rollbackTurn drops an empty turn but keeps a streamed partial', () => {
  // Nothing streamed: the whole (user + empty assistant) turn disappears.
  const clean = [
    { role: 'user', content: 'a' },
    { role: 'assistant', content: 'A' },
    { role: 'user', content: 'b' },
    { role: 'assistant', content: '' },
  ];
  assert.deepEqual(rollbackTurn(clean), [
    { role: 'user', content: 'a' },
    { role: 'assistant', content: 'A' },
  ]);
  // Content streamed before the failure: the partial answer was really
  // generated AND metered — it stays, marked truncated, not silently lost.
  const partial = [
    { role: 'user', content: 'b' },
    { role: 'assistant', content: 'half an ans' },
  ];
  const kept = rollbackTurn(partial);
  assert.equal(kept.length, 2);
  assert.equal(kept[1].content, 'half an ans');
  assert.equal(kept[1].truncated, true);
  // Degenerate shapes must not slice into nothing.
  assert.deepEqual(rollbackTurn([{ role: 'user', content: 'solo' }]), [{ role: 'user', content: 'solo' }]);
  assert.deepEqual(rollbackTurn([]), []);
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

test('stream lifecycle: abort on Clear and on unmount, guarded list writes', () => {
  assert.ok(page.includes('AbortController'), 'no AbortController');
  assert.ok(page.includes('signal: ctrl.signal'), 'fetch must carry the abort signal');
  assert.ok(/return \(\) => abortRef\.current\?\.abort\(\)/.test(page), 'unmount must abort the stream');
  assert.ok(/const clearChat = \(\) => \{\s*abortRef\.current\?\.abort\(\)/.test(page), 'Clear must abort first');
  assert.ok(page.includes('onClick={clearChat}'), 'Clear button must route through clearChat');
  assert.ok(page.includes('ctrl.signal.aborted'), 'intentional aborts must not surface as errors');
  // The list writes go through the guarded helpers (no raw slice(0,-2) or
  // index -1 patching left in the page).
  assert.ok(page.includes('patchLastAssistant'), 'streaming must patch via patchLastAssistant');
  assert.ok(page.includes('setMessages(rollbackTurn)'), 'failure rollback must use rollbackTurn');
  assert.ok(!page.includes('slice(0, -2)'), 'raw turn rollback must be gone');
  assert.ok(page.includes('parse.flush()'), 'reader end must flush the parser buffer');
});

test('load failures surface as errors with retry, not as empty lists', () => {
  // A down API must not tell the user to go create keys.
  assert.ok(page.includes('!keys.error'), 'empty-keys state must be gated on load success');
  assert.ok(page.includes('!models.error'), 'empty-models state must be gated on load success');
  assert.ok(page.includes('keys.reload()'), 'error banner must offer a keys retry');
  assert.ok(page.includes('models.reload()'), 'error banner must offer a models retry');
  assert.ok(page.includes('Retry'), 'retry affordance label missing');
});

test('page: TTFT counts any token, thinking state wired, free cost label (#89)', () => {
  // TTFT goes through the any-kind helper; the old content-only gate must
  // be gone (this pin fails the moment someone reverts to `if (!ttftMs)`).
  assert.ok(page.includes('firstTokenMs'), 'TTFT must be stamped via firstTokenMs');
  assert.ok(!page.includes('if (!ttftMs) ttftMs'), 'content-only TTFT gate must be gone');
  // The thinking… state: driven by the per-message flag, rendered muted,
  // and patched through the no-op-guarded helper (no re-render per delta).
  assert.ok(page.includes('ev.reasoning'), 'the page must read the reasoning flag');
  assert.ok(page.includes('m.thinking'), 'the thinking state must drive the indicator');
  assert.ok(page.includes('thinking…'), 'the thinking… indicator label is missing');
  assert.ok(page.includes('setMessages(markThinking)'), 'the thinking patch must go through markThinking');
  // The reply cost goes through the free-aware label, free derived from price.
  assert.ok(page.includes('costLabel('), 'the reply cost must use costLabel');
  assert.ok(page.includes('isFreeModel('), 'free must be derived from the catalog price');
  // The streaming placeholder is an extracted helper — no nested ternary
  // in the JSX (repo style).
  assert.ok(page.includes('function chatBody('), 'the body render must be an extracted helper');
  assert.ok(page.includes('chatBody(m,'), 'the message body must call chatBody');
  // The content-append invariant (append + clear thinking) lives exactly
  // once — a duplicated block is how the two paths drift apart.
  assert.equal((page.match(/content: last\.content \+/g) ?? []).length, 1, 'content-append must live in exactly one place');
});

test('api surface: flag, fed marker, pin list endpoint', () => {
  assert.ok(api.includes('chat_page?: boolean'), 'Info.chat_page flag missing');
  assert.ok(api.includes('fed?: boolean'), 'PublicModel.fed marker missing');
  assert.ok(api.includes("'/api/chat/backends'"), 'pin list endpoint missing');
});
