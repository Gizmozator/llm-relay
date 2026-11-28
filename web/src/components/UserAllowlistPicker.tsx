// UserAllowlistPicker: the user-id multi-select shared by BOTH allowlist
// pairs (fed_user_ids ↔ fed_visibility and fastpass_user_ids ↔ fastpass_mode):
// same states (error / empty / picker), same commit shape — only the label,
// tooltip and the fields the caller's onCommit writes differ. Lives here
// since #36 so the user-side model editor (My servers) mirrors the admin
// Models cells with the exact same control.
export function UserAllowlistPicker(props: {
  label: string;
  title: string;
  ariaLabel: string;
  ids: number[];
  users?: { id: number; username: string; display_name?: string }[] | null;
  /** The user list is still in flight: show a loading state, not the empty
   *  "no users" lie (#36 review). */
  loading?: boolean;
  error?: string | null;
  onCommit: (ids: number[]) => void;
}) {
  const { label, title, ariaLabel, ids, users, loading, error, onCommit } = props;
  const known = users ?? [];
  // Ids the user list does not know: deleting a user never strips their id
  // from a stored allowlist, so ghosts persist in fed_user_ids /
  // fastpass_user_ids. An onChange that rebuilt the list from the visible
  // selectedOptions alone silently dropped every id without an <option>,
  // and the caller persisted the truncated list on the next edit (scan2
  // #27). Rendering each ghost as a placeholder option keeps the committed
  // list complete: ghosts stay visible and removable, and unrelated edits
  // no longer lose them.
  const knownIds = new Set(known.map((u) => u.id));
  const ghosts = ids.filter((id) => !knownIds.has(id));
  return (
    <span className="metric" title={title}>
      <span className="metric-label">{label}</span>
      {error ? (
        <span className="tag err" title={error}>users unavailable</span>
      ) : loading && known.length === 0 && ghosts.length === 0 ? (
        <span className="dim">loading…</span>
      ) : known.length === 0 && ghosts.length === 0 ? (
        <span className="dim">no users</span>
      ) : (
        <select
          className="input fed-user-select"
          multiple
          size={3}
          aria-label={ariaLabel}
          value={ids.map(String)}
          onChange={(e) => onCommit(Array.from(e.target.selectedOptions).map((o) => Number(o.value)))}
        >
          {ghosts.map((id) => (
            <option key={`removed-${id}`} value={String(id)}>
              {`removed user #${id}`}
            </option>
          ))}
          {known.map((u) => (
            <option key={u.id} value={String(u.id)}>
              {u.display_name || u.username}
            </option>
          ))}
        </select>
      )}
    </span>
  );
}
