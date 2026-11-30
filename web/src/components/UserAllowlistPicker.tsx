// UserAllowlistPicker: the user-id multi-select shared by BOTH allowlist
// pairs (fed_user_ids ↔ fed_visibility and fastpass_user_ids ↔ fastpass_mode):
// same states (error / empty / picker), same commit shape — only the label,
// tooltip and the fields the caller's onCommit writes differ. Lives here
// since #36 so the user-side model editor (My backends) mirrors the admin
// Models cells with the exact same control.
//
// #53: the old ctrl/⌘-click listbox was hostile — nobody found the modifier,
// and a stray click replaced the whole selection. It is now a checkbox list:
// one row per user, a click toggles membership, and a filter box appears
// once the list is long enough to need one. The commit contract is unchanged
// from the listbox era: ghosts never ride the payload.
import { useState } from 'react';
import type { ReactNode } from 'react';

type KnownUser = { id: number; username: string; display_name?: string };

// A flat list of every relay user gets long fast; past this many the picker
// grows a filter box so the wanted name stays reachable without scrolling.
const SEARCH_AT = 7;

/**
 * The state-dependent part of the control, as early returns instead of the
 * four-deep ternary chain it used to be (#50). State precedence is the
 * original one: a failed feed outranks a retry in flight, an in-flight first
 * load outranks the empty state.
 */
function PickerControl({
  ids,
  known,
  knownIds,
  ghosts,
  error,
  loading,
  ariaLabel,
  onCommit,
}: {
  ids: number[];
  known: KnownUser[];
  knownIds: Set<number>;
  ghosts: number[];
  error: string | null | undefined;
  loading: boolean;
  ariaLabel: string;
  onCommit: (ids: number[]) => void;
}): ReactNode {
  // Declared before the early returns: hooks must run on every render of
  // this component, including the error/loading ones.
  const [query, setQuery] = useState('');
  // The users feed is down: the stored ids must stay VISIBLE even though
  // they cannot be labelled (#50) — hiding the whole control left the admin
  // staring at an empty cell that actually holds an allowlist. Editing is
  // disabled on purpose: with no user list every id looks unknown, and a
  // commit would strip the entire allowlist to satisfy the server.
  if (error) {
    return (
      <>
        <span className="tag err" title={error}>
          users unavailable
        </span>
        {ids.length > 0 && (
          <span className="dim">stored: {ids.map((id) => `#${id}`).join(', ')}</span>
        )}
      </>
    );
  }
  if (loading && known.length === 0) return <span className="dim">loading…</span>;
  if (known.length === 0 && ghosts.length === 0) return <span className="dim">no users</span>;
  // Ghosts never ride the commit: the payload only carries ids the server
  // can still resolve (it REJECTS unresolvable ids with a raw 400 — keeping
  // them would make the row unsaveable, scan2 #27 ocr round). Pruning them
  // from the payload is the cleanup the server can never do to itself.
  const live = ids.filter((id) => knownIds.has(id));
  const toggle = (id: number, on: boolean) =>
    onCommit(on ? [...live, id] : live.filter((x) => x !== id));
  const q = query.trim().toLowerCase();
  const shown = q
    ? known.filter((u) => `${u.display_name ?? ''} ${u.username}`.toLowerCase().includes(q))
    : known;
  return (
    <>
      {known.length > SEARCH_AT && (
        <input
          className="input input-inline user-check-search"
          type="text"
          placeholder="filter…"
          value={query}
          aria-label={`Filter ${ariaLabel}`}
          onChange={(e) => setQuery(e.target.value)}
        />
      )}
      <div className="user-check-list" role="group" aria-label={ariaLabel}>
        {ghosts.map((id) => (
          // A ghost is stored-but-deleted: shown checked and disabled so the
          // editor sees the full stored state (scan2 #27 honesty layer) —
          // untoggling one is not an edit the server would accept anyway.
          <label className="user-check ghost" key={`removed-${id}`}>
            <input type="checkbox" checked disabled aria-label={`Removed user #${id}`} />
            <span className="dim">{`removed user #${id}`}</span>
          </label>
        ))}
        {shown.map((u) => (
          <label className="user-check" key={u.id}>
            <input
              type="checkbox"
              checked={ids.includes(u.id)}
              onChange={(e) => toggle(u.id, e.target.checked)}
            />
            <span>{u.display_name || u.username}</span>
          </label>
        ))}
        {q && shown.length === 0 && <span className="dim">no match</span>}
      </div>
      {ghosts.length > 0 && <span className="dim">removed users are pruned on save</span>}
    </>
  );
}

export function UserAllowlistPicker(props: {
  label?: string;
  title: string;
  ariaLabel: string;
  ids: number[];
  users?: KnownUser[] | null;
  /** The user list is still in flight: show a loading state, not the empty
   *  "no users" lie (#36 review). */
  loading?: boolean;
  error?: string | null;
  onCommit: (ids: number[]) => void;
}) {
  const { label, title, ariaLabel, ids, users, loading, error, onCommit } = props;
  const known = users ?? [];
  const knownIds = new Set(known.map((u) => u.id));
  // Ids the user list does not know: deleting a user never strips their id
  // from a stored allowlist, so ghosts persist in fed_user_ids /
  // fastpass_user_ids. They are rendered as visible placeholders so the
  // editor sees the full stored state (scan2 #27 honesty layer).
  // Ghosts are only computed once the user list has actually arrived:
  // while it is in flight every real id would be "unknown" and every row
  // would mislabel as removed (ocr round — the #36 loading-lie inverted).
  const ghosts = users ? ids.filter((id) => !knownIds.has(id)) : [];
  return (
    <span className="metric" title={title}>
      {label && <span className="metric-label">{label}</span>}
      <PickerControl
        ids={ids}
        known={known}
        knownIds={knownIds}
        ghosts={ghosts}
        error={error}
        loading={Boolean(loading)}
        ariaLabel={ariaLabel}
        onCommit={onCommit}
      />
    </span>
  );
}
