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
  const knownIds = new Set(known.map((u) => u.id));
  // Ids the user list does not know: deleting a user never strips their id
  // from a stored allowlist, so ghosts persist in fed_user_ids /
  // fastpass_user_ids. They are rendered as removable placeholders so the
  // editor sees the full stored state (scan2 #27 honesty layer) — but the
  // server REJECTS any list containing an unresolvable id, so ghosts are
  // stripped at commit: keeping them would make the row unsaveable with a
  // raw 400 (ocr round). Pruning them from the payload is the cleanup the
  // server can never do to itself.
  // Ghosts are only computed once the user list has actually arrived:
  // while it is in flight every real id would be "unknown" and every row
  // would mislabel as removed (ocr round — the #36 loading-lie inverted).
  const ghosts = users ? ids.filter((id) => !knownIds.has(id)) : [];
  return (
    <span className="metric" title={title}>
      <span className="metric-label">{label}</span>
      {error ? (
        <span className="tag err" title={error}>users unavailable</span>
      ) : loading && known.length === 0 ? (
        <span className="dim">loading…</span>
      ) : known.length === 0 && ghosts.length === 0 ? (
        <span className="dim">no users</span>
      ) : (
        <>
          <select
            className="input fed-user-select"
            multiple
            size={3}
            aria-label={ariaLabel}
            value={ids.map(String)}
            onChange={(e) =>
              // Ghosts never ride the commit (see above): the payload only
              // carries ids the server can still resolve.
              onCommit(
                Array.from(e.target.selectedOptions)
                  .map((o) => Number(o.value))
                  .filter((id) => knownIds.has(id)),
              )
            }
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
          {ghosts.length > 0 && (
            <span className="dim">removed users are pruned on save</span>
          )}
        </>
      )}
    </span>
  );
}
