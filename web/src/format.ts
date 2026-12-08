// Display formatting helpers. Money is integer micro-units; display = micro / 1e6.

/** The one display locale (en-US for numbers, en-GB for dates) — every
 *  formatter here reads it, so a future locale switch is one line (#50). */
export const NUM_LOCALE = 'en-US';
export const DATE_LOCALE = 'en-GB';

export function fmtInt(n: number): string {
  // Contract guard: every counter the server marshals is a Go int, but a
  // nullable field or an API drift must not throw inside a table cell and
  // blank the whole page — an em-dash says "no number" honestly (#50).
  if (!Number.isFinite(n)) return '—';
  return n.toLocaleString(NUM_LOCALE);
}

/**
 * "New" input tokens: the full-price input, i.e. total prompt minus the
 * cached and cache-write buckets. In + cached + cache-write = total input,
 * so the columns are disjoint and additive. Clamped at 0 for rows where an
 * upstream reported inconsistent counts.
 */
export function inNewTokens(t: {
  prompt_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
}): number {
  return Math.max(0, t.prompt_tokens - t.cached_tokens - t.cache_write_tokens);
}

/** Money from micro-units: 2 decimals at >=1, 4 below. */
export function fmtMoney(micro: number, currency: string): string {
  // Same em-dash contract as fmtInt: a missing cost field renders as a dash,
  // not "NaN EUR" beside a dashed token count (#50 ocr).
  if (!Number.isFinite(micro)) return '—';
  const v = micro / 1e6;
  const digits = Math.abs(v) >= 1 ? 2 : 4;
  const s = v.toLocaleString(NUM_LOCALE, {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  });
  return currency ? `${s} ${currency}` : s;
}

/**
 * Which Net delta gains a `+` — the whole law, in one place (#182, hoisted out
 * of the two Net formatters that each carried a copy of it).
 *
 * A **strictly positive, finite** delta gains the sign; everything else
 * contributes nothing, so zero stays unsigned, a negative keeps the minus the
 * plain formatter already printed, and a non-finite value keeps the bare
 * em-dash. The finiteness check is load-bearing, not decoration: `Infinity > 0`,
 * and the plain formatters render a non-finite value as the dash, so without it
 * a missing figure would print "+—".
 *
 * One home because the law is a contract, not a detail: a third Net formatter
 * (a percentage, a latency delta) or a change to the law — say also signing a
 * value that rounds to zero — must be one edit, not a hunt through every
 * formatter that claims to follow it.
 */
function netSign(x: number): string {
  return Number.isFinite(x) && x > 0 ? '+' : '';
}

/**
 * Money for a fairness **Net** delta: `fmtMoney` plus an explicit `+` on a
 * strictly positive value (#182).
 *
 * The Net figure is a signed score (served − consumed). Negatives already
 * carried a minus and positives carried nothing, so the sign lived entirely in
 * the green/red class — invisible to colour-blind operators, on a greyscale
 * screen, and in any screenshot pasted into a ticket. Printing the sign makes
 * the colour reinforcement instead of the signal.
 *
 * Deliberately NOT a `fmtMoney` option: fmtMoney prices every ordinary money
 * value in the dashboard, and a `+` on a price or a total would be wrong. Only
 * the Net call sites call this one. Which values gain the sign is netSign's
 * decision; this function only says where the prefix goes.
 */
export function fmtNetMoney(micro: number, currency: string): string {
  return `${netSign(micro)}${fmtMoney(micro, currency)}`;
}

/**
 * An integer for a fairness **Net** delta: `fmtInt` plus an explicit `+` on a
 * strictly positive value (#182).
 *
 * The drawer's Net section colours all four of its figures by sign, so all
 * four must print it: `diffValues` subtracts every component, so Req / In new /
 * Out really do go negative, and a section that signed only its money read
 * "Req 12 · In new 3,400 · Out 900 · Cost +1.50 EUR" — the same defect #182
 * removes, one label away from the value it fixed.
 *
 * Same law as fmtNetMoney because it is literally the same helper (netSign),
 * and for the same reasons. fmtInt itself is untouched — it prints every
 * ordinary count in the dashboard.
 */
export function fmtNetInt(n: number): string {
  return `${netSign(n)}${fmtInt(n)}`;
}

/** Micro-units per 1M tokens → plain number string for price inputs.
 * Fixed notation only: String() switches to exponential below 1e-6
 * (0.5 micro → "5e-7"), which the price inputs would choke on. */
export function microToPerM(micro: number): string {
  return (micro / 1e6).toFixed(10).replace(/\.?0+$/, '');
}

export function fmtDateTime(iso: string | null | undefined): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  // hourCycle h23, not hour12:false: the latter can print "24:00" for
  // midnight on some engines (the same trap fmtHourMinuteLocal documents) —
  // h23 pins midnight to 00:00 everywhere (#50).
  return `${d.toLocaleDateString(DATE_LOCALE)} ${d.toLocaleTimeString(DATE_LOCALE, { hourCycle: 'h23' })}`;
}

/**
 * "HH:MM" for a live-bucket minute label, shown in browser-local time.
 * The backend's LiveBuckets emits "YYYY-MM-DDTHH:MM" as UTC wall-clock
 * WITHOUT an offset (substr of the UTC-stamped rows), so a raw slice would
 * render UTC hours on a local-time clock. Appending "Z" makes it a real UTC
 * instant; hourCycle h23 keeps midnight at 00:00 (en-GB + hour12:false can
 * print "24:00" on some engines). Locale matches fmtDateTime.
 * Offset-aware (ticket #41): if an input ever carries its own offset
 * ("…Z" or "±HH:MM"), appending "Z" would corrupt it into an unparseable
 * string and the fallback would print the raw digits — offset-local digits
 * on a browser-local clock. Only append "Z" when no offset is present.
 * Named …Local, not …UTC (#141): the digits printed are browser-local — the
 * "Z" only makes the instant parse correctly, toLocaleTimeString re-localises
 * it — so a …UTC name invited a wrong "fix" of the double conversion.
 */
export function fmtHourMinuteLocal(minute: string | null | undefined): string {
  if (!minute) return '—';
  const hasOffset = /(?:Z|[+-]\d{2}:?\d{2})$/.test(minute);
  const d = new Date(hasOffset ? minute : `${minute}Z`);
  if (isNaN(d.getTime())) return minute.slice(11, 16);
  return d.toLocaleTimeString(DATE_LOCALE, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
}

/** Compact elapsed time from seconds: "45s", "1m 23s", "2h 05m", "3d 4h". */
export function fmtDurationSec(s: number): string {
  s = Math.max(0, Math.floor(s));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}m`;
  return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`;
}

/** fmtBytes renders a byte count (1024 steps, one decimal above B). */
export function fmtBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '—';
  const units = ['B', 'kB', 'MB', 'GB', 'TB'];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return i === 0 ? `${Math.round(v)} ${units[i]}` : `${v.toFixed(1)} ${units[i]}`;
}

/**
 * fmtLatencyMs renders a latency in ms compactly (chart-axis safe): plain ms
 * under a second, one-decimal seconds under a minute, then the shared
 * fmtDurationSec ladder ("1m 23s", "2h 05m", "3d 4h") — long streamed
 * requests run to hours, so the tail must not print "1800 min 0 s" (ocr #45).
 */
export function fmtLatencyMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  return fmtDurationSec(Math.round(ms / 1000));
}

/** Coarse "time ago" from an ISO timestamp: "just now", "45s ago", "3 min ago", "2 h ago", "5 d ago". */
export function fmtAgo(iso: string | null | undefined): string {
  if (!iso) return '—';
  const t = new Date(iso).getTime();
  if (isNaN(t)) return iso;
  const s = Math.max(0, Math.floor((Date.now() - t) / 1000));
  if (s < 10) return 'just now';
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

/** Local YYYY-MM-DD for date inputs. */
export function isoDate(d: Date): string {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

export function daysAgoISO(n: number): string {
  const d = new Date();
  d.setDate(d.getDate() - n);
  return isoDate(d);
}

/** UTF-8 byte length of a string — what the server counts for its 64-byte
 *  display-name cap (scan2 #9); `.length` counts UTF-16 units, so a CJK or
 *  emoji name can pass a character check and still be rejected server-side. */
export function utf8ByteLen(s: string): number {
  return new TextEncoder().encode(s).length;
}

/** The server's display-name cap in UTF-8 BYTES (api.go: len(name) > 64) —
 *  the same 64-byte cap also gates invite labels (invites.go). Paired with
 *  utf8ByteLen so the number tracks the server in exactly one place; note
 *  an input's maxLength counts UTF-16 characters, a different unit. */
export const DISPLAY_NAME_MAX_BYTES = 64;

/**
 * Server cap on a username in UTF-8 bytes (maxUsernameBytes in api.go, #83).
 * The rename fields mirror it client-side (#134) so an over-long name is
 * caught before the round-trip; same single-source rule as
 * DISPLAY_NAME_MAX_BYTES.
 */
export const USERNAME_MAX_BYTES = 64;

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // Fallback for non-secure contexts.
    try {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      let ok = false;
      try {
        // execCommand is deprecated and can throw (detached document); the
        // textarea must not leak into the DOM when it does (#141).
        ta.select();
        ok = document.execCommand('copy');
      } finally {
        document.body.removeChild(ta);
      }
      return ok;
    } catch {
      return false;
    }
  }
}
