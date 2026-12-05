// PeerAllowlistPicker: the peer-id checkbox list behind a borrowed row's
// fed_peer_ids allowlist (#116). The user picker's sibling, deliberately
// NOT shared code: peers cascade (deleting a peer prunes fed_peer_allowlist
// rows in the DB), so every id on the list always names a live peer and the
// labels are peer names local to this hub — usernames never enter federation visibility
// semantics at all (owner scope revision). Same commit contract as
// UserAllowlistPicker: every toggle replaces the whole list.
import { useState } from 'react';

export type KnownPeer = { id: number; name: string };

// Same filter-box threshold as the user picker: past this many peers a
// name search keeps the wanted spoke reachable without scrolling.
const SEARCH_AT = 7;

export function PeerAllowlistPicker(props: {
  title: string;
  ariaLabel: string;
  ids: number[];
  peers?: KnownPeer[] | null;
  /** The peer list is still in flight: show loading, not the empty
   *  "no peers" lie (the UserAllowlistPicker rule). */
  loading?: boolean;
  error?: string | null;
  onCommit: (ids: number[]) => void;
}) {
  const { title, ariaLabel, ids, peers, loading, error, onCommit } = props;
  const [query, setQuery] = useState('');
  const toggle = (id: number, on: boolean) =>
    onCommit(on ? [...ids, id] : ids.filter((x) => x !== id));
  let control;
  if (error) {
    // The peer feed is down: show the stored ids (unlabelled) rather than
    // an empty control that hides a real allowlist; editing is disabled —
    // with no list every commit would strip the whole allowlist.
    control = (
      <>
        <span className="tag err" title={error}>
          peers unavailable
        </span>
        {ids.length > 0 && (
          <span className="dim">stored: {ids.map((id) => `#${id}`).join(', ')}</span>
        )}
      </>
    );
  } else if (loading && (peers ?? []).length === 0) {
    control = <span className="dim">loading…</span>;
  } else if ((peers ?? []).length === 0) {
    control = <span className="dim">no peers</span>;
  } else {
    const known = peers ?? [];
    const q = query.trim().toLowerCase();
    const shown = q ? known.filter((p) => p.name.toLowerCase().includes(q)) : known;
    control = (
      <>
        {/* The input also stays up while a query is active: if the list
            shrinks below the threshold the query must remain clearable, not
            keep filtering invisibly with no input on screen (#141). */}
        {(known.length > SEARCH_AT || query !== '') && (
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
          {shown.map((p) => (
            <label className="user-check" key={p.id}>
              <input
                type="checkbox"
                checked={ids.includes(p.id)}
                onChange={(e) => toggle(p.id, e.target.checked)}
              />
              <span>{p.name}</span>
            </label>
          ))}
          {q && shown.length === 0 && <span className="dim">no match</span>}
        </div>
      </>
    );
  }
  return (
    <span className="metric" title={title}>
      {control}
    </span>
  );
}
