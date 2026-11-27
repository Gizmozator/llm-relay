// Shared model-editing cells (#36 review): the price/context/output-limit/
// fast-pass/share cells render identically on the admin Models page and on the
// user My-servers model table, so the field lists, the display labels and the
// cell markup live in ONE module — a fifth price column or a new fed_visibility
// value can no longer be added on one side only. Behaviour that genuinely
// differs stays in the pages: name editing, bench speeds, group badges and
// synthetic-row locking are admin-only; the user table has none of them.
import { FASTPASS_MODES, FED_VISIBILITIES } from '../api';
import type { CatalogModel, FastpassMode, FedVisibility, ModelPatch } from '../api';
import { microToPerM } from '../format';
import { EditableNumber, EditableText } from './ui';

export const PRICE_FIELDS = [
  { key: 'price_in', label: 'Input' },
  { key: 'price_out', label: 'Output' },
  { key: 'price_cache_read', label: 'Cache read' },
  { key: 'price_cache_write', label: 'Cache write' },
] as const;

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
] as const;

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
            onCommit={(n) => patch(m.id, { [p.key]: Math.round(n * 1e6) } as ModelPatch)}
          />
        </span>
      ))}
      {META_FIELDS.map((f) => (
        <span className="metric" key={f.key} title={f.title}>
          <span className="metric-label">{f.label}</span>
          <EditableNumber
            display={String(m[f.key])}
            ariaLabel={`${f.aria} of ${m.name}`}
            onCommit={(n) => patch(m.id, { [f.key]: Math.round(n) } as ModelPatch)}
          />
        </span>
      ))}
    </>
  );
}

/** Admission fast-pass (ticket #33): the concurrency_limit column is the
 *  gate; these configure who jumps its queue. Satellites render only while
 *  the mode is on (mode=off clears them server-side). */
export function FastpassCells({ m, patch }: { m: CatalogModel; patch: ModelPatchFn }) {
  return (
    <>
      <span
        className="metric"
        title="Admission fast-pass: who jumps the per-model request queue when concurrency_limit is reached — off: nobody (plain FIFO); owner: the backend owner's requests go first; allowlist: the owner plus the selected users. Needs concurrency_limit or fastpass_limit above 0."
      >
        <span className="metric-label">Fast-pass</span>
        <select
          className="input input-inline"
          value={m.fastpass_mode}
          aria-label={`Fast-pass mode of ${m.name}`}
          onChange={(e) => void patch(m.id, { fastpass_mode: e.target.value as FastpassMode })}
        >
          {FASTPASS_MODES.map((v) => (
            <option key={v} value={v}>
              {v}
            </option>
          ))}
        </select>
      </span>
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
    <span className="metric" title={shareTitle}>
      <span className="metric-label">Share</span>
      <select
        className="input input-inline"
        value={m.fed_visibility}
        aria-label={`Federation sharing of ${m.name}`}
        onChange={(e) => void patch(m.id, { fed_visibility: e.target.value as FedVisibility })}
      >
        {FED_VISIBILITIES.map((v) => (
          <option key={v} value={v}>
            {FED_VISIBILITY_LABELS[v]}
          </option>
        ))}
      </select>
    </span>
  );
}
