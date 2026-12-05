// Fairness red-limit settings card (ticket #26): the admin sets how far a
// user may run "in the red" (net = served − consumed over a reset window)
// before their /v1 consumption is cut off with 429 + Retry-After. Public
// config — GET echoes it, PUT replaces + audits it. Per-user overrides are
// edited on the Users page; admins are always exempt.
import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg } from '../api';
import type { FedRedLimit } from '../api';
import { useLoad } from '../useLoad';
import { useToast } from './Toast';
import { Banner, Field, Loading, parseNumInput } from './ui';

/** Mirrors the server's fedRedLimitMax (internal/store/fedredlimit.go): a
 *  stable constant, so it lives at module scope where a test can read it too
 *  (#50 ocr). */
export const MAX_LIMIT = 1e12;

const WINDOWS: { value: FedRedLimit['window']; label: string }[] = [
  { value: '7d', label: 'rolling 7 days' },
  { value: '30d', label: 'rolling 30 days' },
  { value: 'week', label: 'calendar week (Mon 00:00 UTC)' },
  { value: 'month', label: 'calendar month (1st 00:00 UTC)' },
  { value: 'all', label: 'all time (retained ledger)' },
];

export function RedLimitPanel({ currency }: { currency: string }) {
  const toast = useToast();
  const cfg = useLoad(() => api.fedRedLimit(), []);
  const [limit, setLimit] = useState('');
  const [unit, setUnit] = useState<FedRedLimit['unit']>('eur');
  const [window_, setWindow] = useState<FedRedLimit['window']>('30d');
  const [busy, setBusy] = useState(false);
  // Synchronous mirror of busy for the submit guard (#141): state flips on
  // the next render, the ref flips before the first await.
  const busyRef = useRef(false);
  // Local-edit counter (ticket #41): every keystroke/select on the form
  // bumps it. A PUT response may only overwrite the inputs when nothing was
  // edited after the request left — a slow response must not silently undo
  // a newer edit the admin typed while it was in flight.
  const edits = useRef(0);

  // Adopt the server block whenever it (re)loads; edits stay until saved.
  useEffect(() => {
    if (!cfg.data) return;
    setLimit(String(cfg.data.limit));
    setUnit(cfg.data.unit);
    setWindow(cfg.data.window);
  }, [cfg.data]);

  // The shared strict parser (same rule as every numeric editor here):
  // "1,000" is REJECTED, not silently read as 1 — a €1000 intent must
  // never become a €1 limit through a thousands separator. "-1" is the
  // off sentinel (the parser is unsigned, so it is matched first).
  const raw = limit.trim();
  const parsed = raw === '-1' ? -1 : parseNumInput(raw);
  // The server's own ceiling: anything above it is a mistake (a pasted
  // figure, a unit mix-up), not a value worth offering.
  const valid = parsed !== null && (parsed === -1 || parsed <= MAX_LIMIT);
  const cur = currency || 'EUR';

  const save = async (e: FormEvent) => {
    e.preventDefault();
    // Synchronous re-entry guard (#141, the #14/#15 submit convention): busy
    // is state and flips only on the next render, so two submits dispatched
    // before the re-render (Enter racing a click) would both PUT.
    if (busyRef.current) return;
    // The button stays enabled for invalid input on purpose: this message
    // IS the feedback path (a disabled submit would also swallow Enter).
    if (parsed === null) {
      toast.push('error', 'Limit must be -1 (off) or a number ≥ 0 (no thousands separators).');
      return;
    }
    if (parsed > MAX_LIMIT) {
      // Distinct from the malformed-input case: the number parsed fine, it
      // is just far past any sane limit — saying "must be -1 or ≥0" would
      // send the admin back to a field that already reads correctly (#50).
      toast.push('error', `Limit is too large — the maximum is ${MAX_LIMIT.toLocaleString('en-US')}.`);
      return;
    }
    busyRef.current = true;
    setBusy(true);
    const editMark = edits.current;
    try {
      const res = await api.putFedRedLimit({ limit: parsed, unit, window: window_ });
      // Only adopt the response if no newer local edit happened meanwhile.
      if (edits.current === editMark) {
        setLimit(String(res.limit));
        setUnit(res.unit);
        setWindow(res.window);
        toast.push('success', 'Red limit saved. It takes effect within 30 seconds.');
      } else {
        // The admin typed a newer value while the PUT was in flight: the
        // server saved what was SENT, not what the boxes now show — the
        // toast must not claim the on-screen value was saved (#41 ocr).
        toast.push(
          'success',
          `Saved as ${res.limit} — your newer edit is still unsaved, save again to apply it.`,
        );
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  };

  if (cfg.loading && !cfg.data) return <Loading />;
  if (!cfg.data) return <Banner>{cfg.error ?? 'Could not load the red limit.'}</Banner>;

  const unitName = unit === 'tokens' ? 'tokens' : cur;
  return (
    <form className="panel form-stack settings-form" onSubmit={save}>
      <h3>Fairness red limit</h3>
      <p className="dim">
        Consuming federation resources requires contributing. A user’s <b>net</b> is
        served − consumed over the reset window; when it falls below −limit their /v1
        consumption is cut off (429, retry at the next reset). Serving and metering keep
        running, so hosting models earns the quota back. <b>-1 disables enforcement.</b>{' '}
        Admins are exempt; individual accounts can be overridden on the Users page.
      </p>
      <Field label={`Max red (−1 = off), in ${unitName}`}>
        <input
          className="input"
          value={limit}
          onChange={(e) => {
            edits.current++;
            setLimit(e.target.value);
          }}
          placeholder="-1"
          inputMode="decimal"
        />
      </Field>
      <Field label="Unit">
        <select className="input" value={unit} onChange={(e) => { edits.current++; setUnit(e.target.value as FedRedLimit['unit']); }}>
          <option value="eur">cost ({cur})</option>
          <option value="tokens">total tokens</option>
        </select>
      </Field>
      <Field label="Reset window">
        <select
          className="input"
          value={window_}
          onChange={(e) => {
            edits.current++;
            setWindow(e.target.value as FedRedLimit['window']);
          }}
        >
          {WINDOWS.map((w) => (
            <option key={w.value} value={w.value}>
              {w.label}
            </option>
          ))}
        </select>
      </Field>
      {window_ === 'all' && (
        <p className="dim">
          All-time means the <b>retained</b> ledger: rows purged by usage retention no
          longer count. There is no reset to wait for — a blocked user climbs out by
          serving (Retry-After is a fixed 1 h poll hint).
        </p>
      )}
      {valid && parsed !== null && parsed >= 0 && (
        <p className="dim">
          A user is cut off once their net drops below −{parsed} {unitName} in the window.
        </p>
      )}
      <div>
        <button className="btn primary" type="submit" disabled={busy}>
          {busy ? 'Saving…' : 'Save red limit'}
        </button>
      </div>
    </form>
  );
}
