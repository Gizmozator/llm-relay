// Shared model-editing cells (#36 review): the price/context/output-limit/
// fast-pass/share cells render identically on the admin Models page and on the
// user My-servers model table, so the field lists, the display labels and the
// cell markup live in ONE module — a fifth price column or a new fed_visibility
// value can no longer be added on one side only. Behaviour that genuinely
// differs stays in the pages: name editing, bench speeds, group badges and
// synthetic-row locking are admin-only; the user table has none of them.
// The health badge pair (#112) is shared read-only display: the dashboard and
// the user Models page render the same online/offline (+draining) verdict.
import { useEffect, useRef, useState } from 'react';
import { FASTPASS_MODES, FED_VISIBILITIES } from '../api';
import type { Backend, CatalogModel, FedVisibility, ModelPatch } from '../api';
import { microToPerM } from '../format';
import { EditableNumber, EditableText } from './ui';

/** Keys the catalog row AND the PATCH body both carry. Constraining the
 *  table-driven field lists to this is what makes them safe: a key the PATCH
 *  layer cannot carry is a compile error at the table, not a field silently
 *  dropped on the wire (#50). Exported for the pending-PATCH reconcile
 *  (pendingPatches.ts), which keys its held edits through the same union. */
export type PatchableKey = Extract<keyof CatalogModel, keyof ModelPatch>;

/** Single-field PATCH built through a checked key instead of an object
 *  literal cast to ModelPatch (the old `as` let any key through). The VALUE is
 *  typed too: `numPatch('price_in', 'oops')` is a compile error, not a payload
 *  that goes on the wire and is silently dropped (#50 ocr). The cast stays only
 *  because TS cannot narrow a computed key back to the union. */
function numPatch<K extends PatchableKey>(key: K, value: ModelPatch[K]): ModelPatch {
  return { [key]: value } as ModelPatch;
}

/** Fire-and-forget PATCH with a backstop (#50 ocr): the patch contract says the
 *  caller surfaces its own failures, but nothing enforces it, and a rejecting
 *  PATCH from a select or toggle would otherwise be an unhandled rejection with
 *  the control still showing the value the server refused. OwnedModelTable and
 *  the selects below share this one implementation. */
export function safePatch(
  patch: (id: number, p: ModelPatch) => unknown,
  id: number,
  p: ModelPatch,
  onError?: (e: unknown) => void,
): Promise<boolean> {
  // Resolves false when the patch failed (rejected promise or a caller that
  // catches and answers false) — controls like EnumSelect revert on that.
  return Promise.resolve(patch(id, p)).then(
    (ok) => ok !== false,
    (e: unknown) => {
      console.error('model patch failed:', e);
      onError?.(e);
      return false;
    },
  );
}

export const PRICE_FIELDS = [
  { key: 'price_in', label: 'Input' },
  { key: 'price_out', label: 'Output' },
  { key: 'price_cache_read', label: 'Cache read' },
  { key: 'price_cache_write', label: 'Cache write' },
] as const satisfies readonly { key: PatchableKey; label: string }[];

// Display labels for the Share dropdown. The stored/wire value stays 'off'
// (the store CHECK-constrains fed_visibility to off|all|allowlist|owner),
// but the UI shows 'local' so the option reads as a sharing scope (local /
// allowlist / owner only / all) instead of an on/off toggle. Display only —
// the <option value> and every PATCH payload still carry the raw enum.
export const FED_VISIBILITY_LABELS: Record<FedVisibility, string> = {
  off: 'local',
  all: 'all',
  allowlist: 'allowlist',
  owner: 'owner only',
};

/**
 * Tooltip for the Share dropdown, honest per federation role. On a spoke an
 * allowlist or owner-only share sends nothing (a spoke has no peer table of
 * its own — the catalog rule), so the option must not promise what never
 * happens. Framed as “who can use it in the federation” to contrast with the
 * Visibility column (“who can see it on this relay”) — the two dropdowns must
 * not read as duplicates.
 */
export function fedShareTitle(role?: string): string {
  return role === 'spoke'
    ? 'Who can use it in the federation — local: not shared; all: shared with the hub; allowlist / owner only: effectively local on a spoke (only “all” is pushed)'
    : 'Who can use it in the federation — local: not shared; all: every peer; allowlist: the selected users’ relays; owner only: the backend owner’s relays';
}

/** The PATCH commit fn both pages pass down: resolves true on success (the
 *  Editable* revert-on-rejection contract); the caller owns error surfacing.
 *  Typed with the full ModelPatch so the admin page can share the cells; the
 *  user page's narrower UserModelPatch fn is structurally assignable. */
export type ModelPatchFn = (id: number, p: ModelPatch) => Promise<boolean>;

// Meta numerics on the expanded row: Context plus the engine output limits
// (#37). Table-driven like PRICE_FIELDS — PATCH key, label, aria name and
// tooltip in one row each, so a fourth meta column is one line, not a third
// hand-copied cell shape. All three are informational: the relay surfaces
// them so clients size requests correctly; it never clamps anything.
const META_FIELDS = [
  {
    key: 'context_length',
    label: 'Context',
    aria: 'Context length',
    title:
      'Input window in tokens the engine advertises (0 = unset). Keep the prompt plus the output size inside this.',
  },
  {
    key: 'max_tokens_cap',
    label: 'Out cap',
    aria: 'Max tokens cap',
    title:
      'Hard per-request output token ceiling the engine advertises (0 = unset). Size request max_tokens at or below this. Informational: the relay surfaces it but never clamps.',
  },
  {
    key: 'max_tokens_default',
    label: 'Out default',
    aria: 'Max tokens default',
    title:
      'Output tokens the engine generates when the client omits max_tokens (0 = unset). May not exceed Out cap (server rule).',
  },
] as const satisfies readonly { key: PatchableKey; label: string; aria: string; title: string }[];

/** The four price columns + the meta numerics — Context and the engine
 *  output limits (#37) — on the expanded metrics row. */
export function PriceContextCells({
  m,
  currency,
  patch,
}: {
  m: CatalogModel;
  currency: string;
  patch: ModelPatchFn;
}) {
  return (
    <>
      {PRICE_FIELDS.map((p) => (
        <span className="metric" key={p.key}>
          <span className="metric-label">
            {p.label} <span className="dim">{currency ? `${currency}/1M` : 'per 1M'}</span>
          </span>
          <EditableNumber
            display={microToPerM(m[p.key])}
            ariaLabel={`${p.label} price of ${m.name}`}
            onCommit={(n) => patch(m.id, numPatch(p.key, Math.round(n * 1e6)))}
          />
        </span>
      ))}
      {META_FIELDS.map((f) => (
        <span className="metric" key={f.key} title={f.title}>
          <span className="metric-label">{f.label}</span>
          <EditableNumber
            display={String(m[f.key])}
            ariaLabel={`${f.aria} of ${m.name}`}
            onCommit={(n) => patch(m.id, numPatch(f.key, Math.round(n)))}
          />
        </span>
      ))}
    </>
  );
}

/**
 * A labelled enum select on the expanded metrics row (#50): the metric
 * wrapper, the label, the select and its options lived in one hand-copied
 * block per dropdown (Share, Fast-pass) — one implementation now. The
 * tooltip rides the select as well as the wrapper: a title on the wrapping
 * span alone is not announced together with the control.
 */
function EnumSelect<T extends string>({
  title,
  label,
  value,
  ariaLabel,
  options,
  labels,
  onChange,
}: {
  title: string;
  label: string;
  value: T;
  ariaLabel: string;
  options: readonly T[];
  labels?: Record<T, string>;
  onChange: (v: T) => unknown;
}) {
  // Pending value (#140): callers update the row only after the PATCH
  // round-trip, so a fully controlled select snaps back to the old option
  // the instant the user picks a new one and lands on the new value only
  // when the request resolves. The pending value shows the pick at once and
  // follows the prop whenever the prop moves. On a FAILED patch the prop
  // often never moves (the reload returns the same old value), so the
  // revert cannot ride the prop: onChange's promise resolving false
  // re-arms the stored value directly (review #140).
  const [pending, setPending] = useState(value);
  const valueRef = useRef(value);
  useEffect(() => {
    valueRef.current = value;
    setPending(value);
  }, [value]);
  return (
    <span className="metric" title={title}>
      <span className="metric-label">{label}</span>
      <select
        className="input input-inline"
        value={pending}
        title={title}
        aria-label={ariaLabel}
        onChange={(e) => {
          const next = e.target.value as T;
          setPending(next);
          void Promise.resolve(onChange(next)).then((ok) => {
            if (ok === false) setPending(valueRef.current);
          });
        }}
      >
        {options.map((v) => (
          <option key={v} value={v}>
            {labels ? labels[v] : v}
          </option>
        ))}
      </select>
    </span>
  );
}

/** Admission fast-pass (ticket #33): the concurrency_limit column is the
 *  gate; these configure who jumps its queue. Satellites render only while
 *  the mode is on (mode=off clears them server-side). */
export function FastpassCells({ m, patch }: { m: CatalogModel; patch: ModelPatchFn }) {
  return (
    <>
      <EnumSelect
        title="Admission fast-pass: who jumps the per-model request queue when concurrency_limit is reached — off: nobody (plain FIFO); owner: the backend owner's requests go first; allowlist: the owner plus the selected users. Needs concurrency_limit or fastpass_limit above 0."
        label="Fast-pass"
        value={m.fastpass_mode}
        ariaLabel={`Fast-pass mode of ${m.name}`}
        options={FASTPASS_MODES}
        onChange={(v) => safePatch(patch, m.id, { fastpass_mode: v })}
      />
      {m.fastpass_mode !== 'off' && (
        <>
          <span
            className="metric"
            title="Daily window HH:MM-HH:MM in server time (end before start wraps past midnight); empty = all day"
          >
            <span className="metric-label">FP window</span>
            <EditableText
              value={m.fastpass_schedule}
              allowEmpty
              mono
              placeholder="all day"
              ariaLabel={`Fast-pass schedule of ${m.name}`}
              onCommit={(v) => patch(m.id, { fastpass_schedule: v })}
            />
          </span>
          <span
            className="metric"
            title="Dynamic limit while the backend owner is active (a priority stream running or one ending within the idle window); 0 = keep concurrency_limit"
          >
            <span className="metric-label">FP limit</span>
            <EditableNumber
              display={String(m.fastpass_limit)}
              ariaLabel={`Fast-pass limit of ${m.name}`}
              onCommit={(n) => patch(m.id, { fastpass_limit: Math.round(n) })}
            />
          </span>
          <span
            className="metric"
            title="Max concurrent priority streams — batch keeps (limit − P) slots under a priority flood; 0 = unlimited"
          >
            <span className="metric-label">FP slots</span>
            <EditableNumber
              display={String(m.fastpass_slots)}
              ariaLabel={`Fast-pass slots of ${m.name}`}
              onCommit={(n) => patch(m.id, { fastpass_slots: Math.round(n) })}
            />
          </span>
        </>
      )}
    </>
  );
}

/** Shared explanation for the group rows (status cell + backend cell titles).
 *  Em-dash, not a colon: the MyServers guard reads the group word followed by
 *  a colon anywhere in this file as a PATCH-key leak, and a tooltip must not
 *  wear a key's clothes. */
export const POOL_HINT = 'Model group — several machines behind this name';

/** Health badges for a real (per-row) model (#112): online/offline, plus
 *  draining while online (a draining backend still serves running
 *  conversations). Extracted from Dashboard.tsx so the dashboard and the
 *  user Models page render ONE badge — the semantics (draining rides
 *  online, never alone) cannot drift between the pages. */
export function ModelStatusBadges({ online, draining }: { online: boolean; draining?: boolean }) {
  return (
    <>
      {online ? (
        <span className="badge ok">online</span>
      ) : (
        <span className="badge err">offline</span>
      )}
      {online && draining && (
        <span className="badge warn" title="No new sessions; running conversations finish">
          draining
        </span>
      )}
    </>
  );
}

/** Pool-row status cell (#112): the server sends no member status on purpose
 *  (wiring is admin-only) — claiming "offline" would be a lie, so the cell
 *  shows a bare em-dash. The dashboard and the user Models page dash group
 *  rows identically. */
export function PoolStatusCell() {
  return (
    <span className="dim" title={POOL_HINT}>
      —
    </span>
  );
}

/** Owner cell label (#47, review round): the "Server" claim is LOCAL-only.
 *  A federated row's ownership lives with the PROVIDER — on a spoke the
 *  hub:// row has no local owner, and the free claim is per model
 *  (models.server_owned from the catalog frame), not per backend — so a fed
 *  row without a resolved owner keeps the neutral dash instead of claiming
 *  the hub's capacity is this box's to give away. Shared with the Backends
 *  page and the admin catalog's Backend cell (#144): one label, one meaning. */
export function ownerCellLabel(b: Backend, fed: boolean, ownerName: string | undefined): string {
  if (b.owner_user_id !== null) return ownerName ?? `user #${b.owner_user_id}`;
  return fed ? '—' : 'Server';
}

export function ownerCellTitle(b: Backend, fed: boolean): string {
  if (b.owner_user_id !== null)
    return 'Federation fairness credit: usage this backend’s own hardware serves is credited to this user';
  if (fed)
    return 'Federated backend: ownership lives with the provider — its models are free here only where the provider declared them server-owned';
  return 'Server-owned: free for this relay’s own users and, on a hub, for every spoke — usage crossing the family boundary is metered normally and earns fairness credit';
}

/** Federation share (#21): who may use the model across relays. The caller
 *  decides WHEN the cell renders (admin hides it on synthetic rows or while
 *  the role is unknown); shareTitle comes from fedShareTitle(role). */
export function ShareCell({
  m,
  patch,
  shareTitle,
}: {
  m: CatalogModel;
  patch: ModelPatchFn;
  shareTitle: string;
}) {
  return (
    <EnumSelect
      title={shareTitle}
      label="Share"
      value={m.fed_visibility}
      ariaLabel={`Federation sharing of ${m.name}`}
      options={FED_VISIBILITIES}
      labels={FED_VISIBILITY_LABELS}
      onChange={(v) => safePatch(patch, m.id, { fed_visibility: v })}
    />
  );
}
