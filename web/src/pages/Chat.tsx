import { useEffect, useMemo, useRef, useState } from 'react';
import { api, errMsg, getToken } from '../api';
import type { ApiKey, PublicModel } from '../api';
import { fmtMoney } from '../format';
import { useLoad } from '../useLoad';
import { useChatPage } from '../chatpage';
import {
  createChatStreamParser,
  estimateCostMicro,
  computeSpeeds,
  fmtMs,
  fmtSpeed,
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
}

interface ChatMsg {
  role: 'user' | 'assistant';
  content: string;
  meta?: ReplyMeta;
  /** The stream ended before [DONE] — the reply is partial. */
  truncated?: boolean;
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

  // Keep the newest reply in view while it streams.
  useEffect(() => {
    listRef.current?.scrollTo({ top: listRef.current.scrollHeight });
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

    const t0 = performance.now();
    let ttftMs = 0;
    let usage: ChatUsage | null = null;
    try {
      const resp = await fetch('/api/chat/completions', {
        method: 'POST',
        headers: {
          Authorization: 'Bearer ' + (getToken() ?? ''),
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({
          key_id: keyId,
          model,
          ...(pin ? { backend_id: pin } : {}),
          messages: wire,
        }),
      });
      if (!resp.ok) {
        let msg = `request failed (${resp.status})`;
        try {
          const j = await resp.json();
          if (j?.error?.message) msg = j.error.message;
        } catch {
          /* non-JSON error body: keep the status line */
        }
        setError(msg);
        setMessages((prev) => prev.slice(0, -2)); // roll back the turn
        return;
      }
      const backend = resp.headers.get('X-Relay-Backend') ?? 'unknown box';
      const reader = resp.body?.getReader();
      const dec = new TextDecoder();
      const parse = createChatStreamParser();
      let done = false;
      const appendTo = (patch: Partial<ChatMsg>) =>
        setMessages((prev) => {
          const next = [...prev];
          next[next.length - 1] = { ...next[next.length - 1], ...patch };
          return next;
        });
      while (reader) {
        const { value, done: rdDone } = await reader.read();
        if (rdDone) break;
        const ev = parse(dec.decode(value, { stream: true }));
        if (ev.content) {
          if (!ttftMs) ttftMs = performance.now() - t0;
          setMessages((prev) => {
            const next = [...prev];
            const last = next[next.length - 1];
            next[next.length - 1] = { ...last, content: last.content + ev.content };
            return next;
          });
        }
        if (ev.usage) usage = ev.usage;
        if (ev.done) {
          done = true;
          break;
        }
      }
      const totalMs = performance.now() - t0;
      const plain = selectedModel && selectedModel.kind === 'model';
      const cost =
        usage && plain
          ? estimateCostMicro(selectedModel.price_in, selectedModel.price_out, usage.prompt, usage.completion)
          : null;
      appendTo({
        truncated: !done,
        meta: { backend, ttftMs, totalMs, usage, costMicro: cost },
      });
    } catch (e) {
      setError(errMsg(e));
      setMessages((prev) => prev.slice(0, -2));
    } finally {
      setSending(false);
    }
  };

  const totals = useMemo(() => {
    let prompt = 0;
    let completion = 0;
    let cost = 0;
    let costKnown = true;
    for (const m of messages) {
      if (m.role !== 'assistant' || !m.meta) continue;
      if (m.meta.usage) {
        prompt += m.meta.usage.prompt;
        completion += m.meta.usage.completion;
      }
      if (m.meta.costMicro === null) costKnown = false;
      else cost += m.meta.costMicro;
    }
    return { prompt, completion, cost, costKnown };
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

  const noKeys = !keys.loading && liveKeys.length === 0;
  const noModels = !models.loading && (models.data?.length ?? 0) === 0;

  return (
    <div className="page">
      <div className="page-head">
        <h2>Chat</h2>
        <div className="page-head-actions">
          <button className="btn" onClick={() => setMessages([])} disabled={messages.length === 0}>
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
                  {m.content || (sending && i === messages.length - 1 ? '…' : '')}
                  {m.truncated && <span className="dim"> (stream ended early)</span>}
                </div>
                {m.meta && <ReplyLine meta={m.meta} currency={currency} />}
              </div>
            ))
          )}
        </div>
        <div className="chat-footer">
          <span className="dim">
            session: {totals.prompt} in / {totals.completion} out
            {totals.costKnown && totals.cost > 0 ? ` · ≈ ${fmtMoney(totals.cost, currency)} (catalog prices)` : ''}
          </span>
        </div>
        <div className="form-row">
          <input
            className="input chat-input"
            value={input}
            placeholder={noKeys || noModels ? 'Pick setup above first…' : 'Type a message…'}
            disabled={sending || noKeys || noModels}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                void send();
              }
            }}
          />
          <button className="btn" onClick={() => void send()} disabled={sending || noKeys || noModels || !input.trim()}>
            {sending ? '…' : 'Send'}
          </button>
        </div>
      </section>
    </div>
  );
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
  if (meta.usage) parts.push(`${meta.usage.prompt}→${meta.usage.completion} tok`);
  if (meta.costMicro !== null) parts.push(`≈ ${fmtMoney(meta.costMicro, currency)}`);
  return (
    <div className="chat-meta" title="Speeds are client-side approximations: TTFT includes queue and network.">
      {parts.join(' · ')}
    </div>
  );
}
