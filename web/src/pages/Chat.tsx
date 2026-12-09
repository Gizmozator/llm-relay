import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import {
  api,
  authHeaders,
  CHAT_CONNECT_TIMEOUT_MS,
  CHAT_STREAM_IDLE_TIMEOUT_MS,
  errMsg,
  handleUnauthorized,
  startStreamDeadline,
} from '../api';
import type { ApiKey, PublicModel } from '../api';
import { fmtMoney } from '../format';
import { useLoad } from '../useLoad';
import { useChatPage } from '../chatpage';
import {
  createChatStreamParser,
  computeSpeeds,
  costLabel,
  firstTokenMs,
  fmtMs,
  fmtSpeed,
  isFreeModel,
  markThinking,
  patchLastAssistant,
  replyCostMicro,
  rollbackTurn,
  usageLabel,
} from '../chat';
import type { ChatUsage } from '../chat';
import { Banner, Empty } from '../components/ui';

/**
 * Chat — the dashboard's ephemeral backend-testing playground (#87).
 *
 * Framing (owner): a DEBUG TOOL first — "does this backend actually work,
 * how fast is it, is this federated model answering" — casual chat second.
 * Conversations live in this tab only: reload clears them, nothing is ever
 * stored server-side (the relay keeps its "meters, never records content"
 * stance). Usage is metered to the selected key like normal traffic — the
 * key picker is an ATTRIBUTION tag (which of your keys the usage lands on),
 * never an access control: every model the user can see works with any of
 * their keys.
 */

interface ReplyMeta {
  backend: string;
  ttftMs: number;
  totalMs: number;
  usage: ChatUsage | null;
  /** Catalog-price estimate; null for group models (billing follows the
   *  member that served, which the browser cannot see). */
  costMicro: number | null;
  /** The model's catalog price is 0/0 (#89 fix round): the cost shows
   *  "free" — derived from the PRICE, because a paid model's short reply
   *  also rounds to 0 micro and must not falsely read free. */
  free: boolean;
}

interface ChatMsg {
  role: 'user' | 'assistant';
  content: string;
  meta?: ReplyMeta;
  /** The stream ended before [DONE] — the reply is partial. */
  truncated?: boolean;
  /** Only reasoning ("thinking") tokens have arrived so far (#89): the
   *  reply shows a muted "thinking…" instead of a frozen empty bubble. */
  thinking?: boolean;
}

export default function ChatPage() {
  const chatOn = useChatPage();
  const keys = useLoad(() => api.keys().then((r) => r.keys), []);
  const models = useLoad(() => api.getModels().then((r) => r.models), []);
  const info = useLoad(() => api.info(), []);
  const currency = info.data?.currency ?? '';

  const [keyId, setKeyId] = useState<number>(0);
  const [model, setModel] = useState<string>('');
  const [pin, setPin] = useState<number>(0);
  const [pins, setPins] = useState<{ id: number; name: string }[]>([]);
  const [messages, setMessages] = useState<ChatMsg[]>([]);
  const [input, setInput] = useState('');
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');
  const listRef = useRef<HTMLDivElement>(null);
  // The in-flight stream's canceller (#87 fix round): Clear and unmount must
  // actually stop the fetch — a stream that outlives its conversation would
  // patch messages that no longer exist (and keep the engine generating).
  const abortRef = useRef<AbortController | null>(null);
  useEffect(() => {
    return () => abortRef.current?.abort(); // navigation away kills the stream
  }, []);

  // Keys are attribution labels: only live (non-revoked) ones can carry
  // usage, so revoked keys are not offered.
  const liveKeys = useMemo(() => (keys.data ?? []).filter((k) => !k.revoked_at), [keys.data]);

  // Defaults land with the loads: first live key, first visible model.
  useEffect(() => {
    if (!keyId && liveKeys.length > 0) setKeyId(liveKeys[0].id);
  }, [liveKeys, keyId]);
  useEffect(() => {
    if (!model && models.data && models.data.length > 0) setModel(models.data[0].name);
  }, [models.data, model]);

  // Pin options follow the selected model (the server answers exactly the
  // backends that serve it AND are visible to this user). A pin from the
  // previous model never survives the switch.
  useEffect(() => {
    if (!model) {
      setPins([]);
      return;
    }
    let live = true;
    const load = api.chatBackends(model);
    load
      .then((r) => live && setPins(r.backends))
      .catch(() => live && setPins([]));
    setPin(0);
    return () => {
      live = false;
    };
  }, [model]);

  // Keep the newest reply in view while it streams — but only while the view
  // was already at the bottom: force-scrolling on every streamed token made
  // it impossible to scroll up and read earlier messages mid-reply (#141).
  // The stick flag rides the list's own scroll events, so it describes where
  // the USER left the view, not where the last chunk pushed the layout.
  const stickBottom = useRef(true);
  useEffect(() => {
    const list = listRef.current;
    if (!list) return;
    const onScroll = () => {
      stickBottom.current = list.scrollHeight - list.scrollTop - list.clientHeight < 80;
    };
    list.addEventListener('scroll', onScroll);
    return () => list.removeEventListener('scroll', onScroll);
  }, []);
  useEffect(() => {
    if (stickBottom.current) listRef.current?.scrollTo({ top: listRef.current.scrollHeight });
  }, [messages]);

  const selectedModel: PublicModel | undefined = (models.data ?? []).find((m) => m.name === model);

  const send = async () => {
    const text = input.trim();
    if (!text || sending || !keyId || !model) return;
    setError('');
    setSending(true);
    const wire = [...messages.map((m) => ({ role: m.role, content: m.content })), { role: 'user', content: text }];
    setMessages((prev) => [...prev, { role: 'user', content: text }, { role: 'assistant', content: '' }]);
    setInput('');

    const ctrl = new AbortController();
    abortRef.current = ctrl;
    // Two-phase deadline (#246 review round): a hung socket must not hang
    // the send forever, and neither an honestly QUEUED request (the admission
    // walk can legitimately wait minutes, server-capped at 300 s) nor a long
    // generation may be cut off. Phase 1 bounds total silence before the
    // first response header; phase 2 re-arms per chunk — the proxy
    // keepalives a streaming reply every ≤20 s, so anything alive keeps
    // resetting it. Expiry aborts the controller; the catch below tells the
    // stall apart from a deliberate cancel.
    let wentSilent = false;
    let gotHeaders = false;
    const watchdog = startStreamDeadline(() => {
      wentSilent = true;
      ctrl.abort();
    });
    const t0 = performance.now();
    let ttftMs = 0;
    let usage: ChatUsage | null = null;
    // The ONE place that appends streamed content (#89 fix round): the text
    // lands and the thinking… flag drops — the stream loop and the flush
    // tail share this so the invariant cannot drift between them.
    const appendContent = (text: string) =>
      setMessages((prev) =>
        patchLastAssistant(prev, (last) => ({ ...last, content: last.content + text, thinking: false })),
      );
    try {
      const resp = await fetch('/api/chat/completions', {
        method: 'POST',
        headers: {
          ...authHeaders(), // token-aware, omitted when signed out — the shared policy (#246)
          'Content-Type': 'application/json',
        },
        signal: ctrl.signal,
        body: JSON.stringify({
          key_id: keyId,
          model,
          ...(pin ? { backend_id: pin } : {}),
          messages: wire,
        }),
      });
      // Phase switch (#246 review): the response headers just reached the
      // browser — from here the relay is streaming and keepalives the stream
      // every ≤20 s, so the deadline narrows from the connect budget to the
      // per-chunk idle window.
      gotHeaders = true;
      watchdog.headersArrived();
      if (!resp.ok) {
        let msg = `request failed (${resp.status})`;
        try {
          const j = await resp.json();
          if (j?.error?.message) msg = j.error.message;
        } catch {
          /* non-JSON error body: keep the status line */
        }
        // An expired session mid-chat is the same story as everywhere else:
        // wipe it and fall through to login — a bare "request failed (401)"
        // that leaves the dead session in storage is the drift #246 removes.
        if (resp.status === 401) handleUnauthorized();
        setError(msg);
        setMessages(rollbackTurn); // roll back the turn (empty placeholder only)
        // The prompt died with the turn — put it back so a retry is a click,
        // not a retype (#140). The functional form keeps a newer draft: if
        // the user already typed the next message, that one stays.
        setInput((cur) => (cur === '' ? text : cur));
        return;
      }
      const backend = resp.headers.get('X-Relay-Backend') ?? 'unknown box';
      const reader = resp.body?.getReader();
      const dec = new TextDecoder();
      const parse = createChatStreamParser();
      let done = false;
      while (reader) {
        const { value, done: rdDone } = await reader.read();
        watchdog.touch(); // bytes arrived (or clean EOF): re-arm the idle deadline (#246)
        if (rdDone) break;
        const ev = parse.push(dec.decode(value, { stream: true }));
        // TTFT stops at the first token of ANY kind (#89): reasoning
        // engines stream thinking deltas before visible content, and
        // counting only content made PP collapse and TG inflate.
        const stamp = firstTokenMs(ev, ttftMs, performance.now() - t0);
        if (stamp !== null) ttftMs = stamp;
        // markThinking returns the same array while the flag is already up,
        // so a thousand thinking deltas re-render once, not a thousand
        // times (#89 fix round).
        if (ev.reasoning && !ev.content) setMessages(markThinking);
        if (ev.content) appendContent(ev.content);
        if (ev.usage) usage = ev.usage;
        if (ev.dropped) {
          // The parser dropped an oversized un-terminated tail (#140): the
          // "body" was not line-terminated SSE, so say the reply is
          // incomplete instead of hiding the loss behind a silent gap.
          setError('Stream carried more than 1M characters without a line break — not an SSE stream; the oversized data was dropped.');
        }
        if (ev.done) {
          done = true;
          break;
        }
      }
      if (!done) {
        // Stream closed without [DONE]: the last line may still sit in the
        // parser buffer (an upstream that ends without a trailing newline) —
        // flush it before deciding the reply is partial.
        const tail = parse.flush();
        const tailStamp = firstTokenMs(tail, ttftMs, performance.now() - t0);
        if (tailStamp !== null) ttftMs = tailStamp;
        if (tail.content) appendContent(tail.content);
        if (tail.usage) usage = tail.usage;
        done = tail.done;
        if (tail.dropped) {
          // The stream ended on a fragment that never parsed (#251): the
          // tail is gone and the result says so. meta.truncated would be a
          // vacuous channel here — flush only runs when !done, so the reply
          // already reads truncated — hence the same error-banner channel
          // the mid-stream overflow drop uses.
          setError('The stream ended on a fragment that never parsed as a chat event — that trailing data was dropped.');
        }
      }
      const totalMs = performance.now() - t0;
      const plain = selectedModel && selectedModel.kind === 'model';
      // The estimate withholds on unknown counts (#251): a corrupt usage
      // chunk must not print a fabricated "≈ 0.0000 EUR" — null flows into
      // the footer's costKnown pattern (money omitted, session marked).
      const cost = plain ? replyCostMicro(usage, selectedModel.price_in, selectedModel.price_out) : null;
      // "free" is a PRICE statement (#89 fix round): a paid model whose
      // short reply rounds to 0 micro is cheap, not free.
      const free = !!selectedModel && isFreeModel(selectedModel.price_in, selectedModel.price_out);
      setMessages((prev) =>
        patchLastAssistant(prev, (last) => ({
          ...last,
          truncated: !done,
          thinking: false, // the stream is over: never leave "thinking…" up
          meta: { backend, ttftMs, totalMs, usage, costMicro: cost, free },
        })),
      );
    } catch (e) {
      if (ctrl.signal.aborted && !wentSilent) return; // intentional cancel (Clear / unmount): no error, no rollback noise
      // A deadline expiry surfaces as OUR story, not the browser's generic
      // abort text (#246): which phase expired decides which message is
      // honest — pre-header means the relay never answered (queued or wedged),
      // post-header means the stream died mid-reply. The rollback below still
      // applies: a streamed partial was metered, an empty turn is dropped.
      setError(
        wentSilent
          ? gotHeaders
            ? `Stream stalled — nothing for over ${Math.round(CHAT_STREAM_IDLE_TIMEOUT_MS / 1000)} s; the connection timed out.`
            : `The relay did not answer within ${Math.round(CHAT_CONNECT_TIMEOUT_MS / 1000)} s — the request may be queued behind a busy model, or the connection is wedged.`
          : errMsg(e),
      );
      setMessages(rollbackTurn); // keep a streamed partial (it was metered), drop an empty turn
      // Same restore as the !ok path: the failed send's prompt returns to
      // the box unless a newer draft already occupies it (#140).
      setInput((cur) => (cur === '' ? text : cur));
    } finally {
      watchdog.stop(); // never leave a stray timer behind the settled send (#246)
      if (abortRef.current === ctrl) abortRef.current = null;
      setSending(false);
    }
  };

  // Clear is a debug-tool stop: it kills the in-flight stream first (killing
  // a stuck generation is the point), then empties the transcript.
  const clearChat = () => {
    abortRef.current?.abort();
    setMessages([]);
  };

  const totals = useMemo(() => {
    let prompt = 0;
    let completion = 0;
    let cost = 0;
    let costKnown = true;
    let tokensKnown = true; // every reported count was readable (#251)
    for (const m of messages) {
      if (m.role !== 'assistant' || !m.meta) continue;
      if (m.meta.usage) {
        // An unknown count contributes 0 to the sum but marks the total a
        // LOWER BOUND (the footer prints ≥) — silently treating unreadable
        // as zero would recreate #251's defect at the aggregate level.
        prompt += m.meta.usage.prompt ?? 0;
        completion += m.meta.usage.completion ?? 0;
        if (m.meta.usage.prompt === undefined || m.meta.usage.completion === undefined) tokensKnown = false;
      }
      if (m.meta.costMicro === null) costKnown = false;
      else cost += m.meta.costMicro;
    }
    return { prompt, completion, cost, costKnown, tokensKnown };
  }, [messages]);

  if (!chatOn) {
    return (
      <div className="page">
        <div className="page-head">
          <h2>Chat</h2>
        </div>
        <Banner kind="info">
          The chat page is switched off on this relay (CHAT_PAGE=0). Ask the operator to enable it.
        </Banner>
      </div>
    );
  }

  // A failed load is NOT an empty list: "no keys" when the API is down
  // misdirects the user to the keys page instead of a retry. Empty-state
  // banners only render when the load actually succeeded and came back
  // empty; failures get their own banner with a retry.
  const noKeys = !keys.loading && !keys.error && liveKeys.length === 0;
  const noModels = !models.loading && !models.error && (models.data?.length ?? 0) === 0;
  // info feeds the currency every cost label prints — its failure used to be
  // invisible (labels silently lost the unit); it rides the same banner and
  // the same Retry now (#141).
  const loadError = keys.error || models.error || info.error || '';

  return (
    <div className="page">
      <div className="page-head">
        <h2>Chat</h2>
        <div className="page-head-actions">
          <button className="btn" onClick={clearChat} disabled={messages.length === 0 && !sending}>
            Clear
          </button>
        </div>
      </div>
      <p className="muted-hint">
        Backend-testing playground: test a box, verify a federated model responds, or just chat.
        Conversations are <strong>not saved</strong> — they live in this tab only and a reload
        clears them. Usage is metered to the key you pick below.
      </p>

      <section className="panel">
        <div className="form-row">
          <label className="field">
            <span className="field-label">Usage counted to:</span>
            <select className="input" value={keyId} onChange={(e) => setKeyId(Number(e.target.value))}>
              {liveKeys.map((k: ApiKey) => (
                <option key={k.id} value={k.id}>
                  {k.name}
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            <span className="field-label">Model</span>
            <select className="input" value={model} onChange={(e) => setModel(e.target.value)}>
              {(models.data ?? []).map((m: PublicModel) => (
                <option key={m.name} value={m.name}>
                  {m.name}
                  {m.fed ? ' (fed)' : ''}
                  {m.kind === 'group' ? ' (pool)' : ''}
                </option>
              ))}
            </select>
          </label>
          {pins.length > 0 && (
            <label className="field">
              <span className="field-label">Pin backend</span>
              <select className="input" value={pin} onChange={(e) => setPin(Number(e.target.value))}>
                <option value={0}>auto (relay picks)</option>
                {pins.map((b) => (
                  <option key={b.id} value={b.id}>
                    {b.name}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
        {loadError && (
          <Banner>
            {loadError}{' '}
            <button
              className="link-btn"
              onClick={() => {
                keys.reload();
                models.reload();
                info.reload();
              }}
            >
              Retry
            </button>
          </Banner>
        )}
        {noKeys && <Banner>No active API keys — create one on the My keys page first.</Banner>}
        {noModels && <Banner>No models are available on this relay yet.</Banner>}
      </section>

      {error && <Banner>{error}</Banner>}

      <section className="panel">
        <div className="chat-list" ref={listRef}>
          {messages.length === 0 && !sending ? (
            <Empty label="Nothing said yet. Pick a key and a model, and ask something." />
          ) : (
            messages.map((m, i) => (
              <div key={i} className={`chat-msg chat-${m.role}`}>
                <div className="chat-role">{m.role === 'user' ? 'you' : 'assistant'}</div>
                <div className="chat-body">
                  {chatBody(m, sending && i === messages.length - 1)}
                  {m.truncated && <span className="dim"> (stream ended early)</span>}
                </div>
                {m.meta && <ReplyLine meta={m.meta} currency={currency} />}
              </div>
            ))
          )}
        </div>
        <div className="chat-footer">
          <span className="dim">
            {/* ≥ when any reported token count was unreadable (#251): the sum
                is a lower bound, not the session's number. */}
            session: {totals.tokensKnown ? '' : '≥'}
            {totals.prompt} in / {totals.tokensKnown ? '' : '≥'}
            {totals.completion} out
            {totals.costKnown && totals.cost > 0 ? ` · ≈ ${fmtMoney(totals.cost, currency)} (catalog prices)` : ''}
          </span>
        </div>
        <div className="form-row">
          <input
            className="input chat-input"
            value={input}
            placeholder={inputPlaceholder(!!loadError, noKeys, noModels)}
            disabled={sending || !!loadError || noKeys || noModels}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                void send();
              }
            }}
          />
          <button className="btn" onClick={() => void send()} disabled={sending || !!loadError || noKeys || noModels || !input.trim()}>
            {sending ? '…' : 'Send'}
          </button>
        </div>
      </section>
    </div>
  );
}

/** The input placeholder (#141): extracted so the JSX holds no nested
 *  ternary — the same convention as chatBody. */
function inputPlaceholder(loadFailed: boolean, noKeys: boolean, noModels: boolean): string {
  if (loadFailed) return 'Load failed — retry above…';
  if (noKeys || noModels) return 'Pick setup above first…';
  return 'Type a message…';
}

/** The message body (#89 fix round): while the newest reply waits for its
 *  first visible token it shows a muted "thinking…" if reasoning tokens
 *  have arrived (the wait is explained, not a frozen bubble) or a bare
 *  ellipsis while nothing has. Extracted so the JSX holds no nested
 *  ternary. */
function chatBody(m: ChatMsg, streamingLast: boolean): ReactNode {
  if (m.content) return m.content;
  if (!streamingLast) return '';
  return m.thinking ? <span className="dim">thinking…</span> : '…';
}

/** The per-reply diagnostics line — the debug value of the whole page:
 *  which box answered, how fast, and (approximate) PP/TG speeds derived
 *  client-side from the timings and the usage chunk. */
function ReplyLine({ meta, currency }: { meta: ReplyMeta; currency: string }) {
  const { tg, pp } = computeSpeeds({
    ttftMs: meta.ttftMs,
    totalMs: meta.totalMs,
    prompt: meta.usage?.prompt ?? 0,
    completion: meta.usage?.completion ?? 0,
  });
  const parts = [meta.backend, `${fmtMs(meta.ttftMs)} to first token`];
  if (pp !== null) parts.push(`PP ${fmtSpeed(pp)} t/s`);
  if (tg !== null) parts.push(`TG ${fmtSpeed(tg)} t/s`);
  if (meta.usage) parts.push(usageLabel(meta.usage)); // unknown counts read "–", never 0 (#251)
  if (meta.costMicro !== null) parts.push(costLabel(meta.costMicro, currency, meta.free));
  return (
    <div className="chat-meta" title="Speeds are client-side approximations: TTFT includes queue and network.">
      {parts.join(' · ')}
    </div>
  );
}
