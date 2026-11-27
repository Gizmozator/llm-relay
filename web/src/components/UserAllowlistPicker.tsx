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
  return (
    <span className="metric" title={title}>
      <span className="metric-label">{label}</span>
      {error ? (
        <span className="tag err" title={error}>users unavailable</span>
      ) : loading && (users ?? []).length === 0 ? (
        <span className="dim">loading…</span>
      ) : (users ?? []).length === 0 ? (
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
          {(users ?? []).map((u) => (
            <option key={u.id} value={String(u.id)}>
              {u.display_name || u.username}
            </option>
          ))}
        </select>
      )}
    </span>
  );
}
