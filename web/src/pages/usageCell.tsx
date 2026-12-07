import type { UsageRow } from '../api';
import { userOrigin } from './usageKey';

/** The tooltip both detail pages put on a federation identity's name. ONE
 *  string, because a wording fix made twice is a wording fix that lands once:
 *  the two pages must not be able to disagree about what a federation identity
 *  looks like. */
const FED_IDENTITY_TITLE =
  'Not a local account: a federation ledger identity — this box serving the ' +
  'federation, one federation per hub connection, or a peering partner org';

/** The User cell of a usage detail row, shared by Usage.tsx and History.tsx.
 *
 *  The server already resolved the label (store.UserLabeler, #150); this only
 *  decides how to PRESENT it — a local account is plain text, a non-user
 *  ledger identity gets the badge. Keyed on the raw user_id through
 *  userOrigin, never on the label text.
 *
 *  Extracted because the two pages carried a verbatim copy of this JSX,
 *  tooltip included: a wording fix had to be made twice, and the pages could
 *  silently drift about what a federation identity looks like. */
export function UserCell({ r }: { r: Pick<UsageRow, 'user_id' | 'username'> }) {
  if (userOrigin(r) === 'local') return <>{r.username}</>;
  return (
    <span className="badge fed" title={FED_IDENTITY_TITLE}>
      {r.username}
    </span>
  );
}
