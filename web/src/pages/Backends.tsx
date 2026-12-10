// Backends page (#55 rework): the table is a pure SCAN layer — one row per
// backend at a constant height, the Enabled quick toggle and a read-only
// summary line; nothing expands inline and no row carries an action column
// any more. Every editable setting lives in the per-backend side DRAWER as a
// labeled row with a VISIBLE one-line helper — the design language the model
// catalog adopted in #53. Creation stays a one-shot modal (owner-approved
// lean: the drawer owns a backend only after it exists). All edits still ride
// the existing PATCH / DELETE / probe endpoints with the existing validation
// and 409 semantics — this is a UI restructure only.
import { useEffect, useMemo, useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { api, errMsg, isRemoteBackendUrl, isSyntheticBackendUrl } from '../api';
import type { AdminUser, Backend } from '../api';
import { fmtDateTime } from '../format';
import { ROUTES } from '../routes';
import { useLoad } from '../useLoad';
import { HEALTH_POLL_MS, usePoll } from '../usePoll';
import { useSort } from '../useSort';
import type { SortColumn } from '../useSort';
import { useToast, staleRefresh } from '../components/Toast';
import { SortHeader } from '../components/SortHeader';
import { Banner, ConfirmButton, EditableText, Empty, Field, Loading, Modal, Toggle } from '../components/ui';
import { confirmKey } from '../components/confirm';
import { Drawer, DrawerRow } from '../components/Drawer';
import {
  addModelsToastText,
  BackendFormModal,
  BackendSyncModal,
  TokenReveal,
} from '../components/BackendModals';
// Owner cell label/title (#47): shared with the admin catalog's Backend cell
// (#144) — one label, one meaning, cannot drift between the two pages.
import { ownerCellLabel, ownerCellTitle } from '../components/ModelCells';

/** Shared stem for the failed-users-feed message (page banner + modal note,
 *  #41 ocr round): the failure degrades BOTH the Owner selector and the
 *  Owner column, and the two hand-written copies would drift. */
function usersFeedError(error: string): string {
  return `Could not load the user list (${error}) — the owner selector is empty and the Owner column shows raw user IDs until this succeeds.`;
}

/** The modal variant of the feed problem (#41): sequential ifs, not a
 *  ternary chain; the flow word is honest for each surface — Add has no
 *  stored owner (the backend would land server-owned), Edit keeps the
 *  current one (the seeded select value rides the PATCH unchanged). */
function usersFeedNote(
  error: string | null,
  loading: boolean,
  hasData: boolean,
  flow: 'add' | 'edit',
): string | undefined {
  if (error)
    return `${usersFeedError(error)} Close this dialog and retry; saving now leaves the owner ${flow === 'edit' ? 'unchanged' : 'server-owned'}.`;
  if (loading && !hasData) return 'The user list is still loading — the owner selector may be incomplete.';
  return undefined;
}

/** What the backend IS, in two words (scan summary + drawer meta): the three
 *  base_url shapes the relay knows, decided by the same predicates the rows
 *  have always used. */
function backendKind(b: Backend): string {
  if (isSyntheticBackendUrl(b.base_url)) return 'federation mirror';
  if (isRemoteBackendUrl(b.base_url)) return 'remote tunnel';
  return 'local engine';
}

/** Last sync state for the one-line summary: the probe is the sync feed, so
 *  its timestamp (and failure) IS the last sync result. A federation row has
 *  no probe at all — its health and its models arrive over the channel. */
function syncSummary(b: Backend): string {
  if (isSyntheticBackendUrl(b.base_url)) return 'health is the peer channel';
  if (!b.last_probe_at) return 'never probed';
  return b.last_probe_error
    ? `probe failed ${fmtDateTime(b.last_probe_at)}`
    : `probed ${fmtDateTime(b.last_probe_at)}`;
}

/** The writable field set of PATCH /api/admin/backends/<id> — the drawer
 *  commits one field at a time through the page's single patch path. */
type BackendPatch = {
  name?: string;
  base_url?: string;
  api_key?: string;
  enabled?: boolean;
  draining?: boolean;
  owner_user_id?: number | null;
};

// The sortable columns (#189): the two text columns compare as names (the
// `peer://`/`remote://` prefixes fall inside the string, so federation rows
// group together), Enabled and the model count as numbers.
const BACKEND_COLUMNS: SortColumn<Backend>[] = [
  { key: 'name', type: 'text', value: (b) => b.name },
  { key: 'base_url', type: 'text', value: (b) => b.base_url },
  { key: 'enabled', type: 'number', value: (b) => (b.enabled ? 1 : 0) },
  { key: 'models', type: 'number', value: (b) => b.model_count },
];

// Module-level like the column list, so the sort hook's memo has stable
// inputs and re-sorts only when the list or the order actually changed.
const byBackendId = (b: Backend): number => b.id;

export default function BackendsPage() {
  const toast = useToast();
  const backends = useLoad(() => api.backends().then((r) => r.backends), []);
  const models = useLoad(() => api.models().then((r) => r.models), []);
  // Users feed the backend owner selector (ticket #12): the fairness-credit
  // owner is one of these accounts. Admin-only page, so the list is available.
  const users = useLoad(() => api.users().then((r) => r.users), []);
  const userNames = useMemo(() => {
    const m = new Map<number, string>();
    for (const u of users.data ?? []) m.set(u.id, u.display_name || u.username);
    return m;
  }, [users.data]);

  // Keep the live status badge honest without a manual refresh; the shared
  // health cache caps the real probes at one per backend per minute, so this
  // poll is cheap. The drawer reads the live row, so a reload never disturbs
  // a half-typed edit (EditableText keeps its own draft until commit).
  // `reloadAsync` so the hook can see the request still running and skip a
  // tick instead of stacking one (#188); its rejection is the hook's to drop,
  // useLoad keeps the error the banner renders.
  usePoll(() => backends.reloadAsync(), HEALTH_POLL_MS);

  const [showAdd, setShowAdd] = useState(false);
  const [showAddRemote, setShowAddRemote] = useState(false);
  const [syncTarget, setSyncTarget] = useState<Backend | null>(null);
  // #55: the Edit modals are gone — the drawer owns per-backend settings.
  // Keyed by id so the drawer always renders the LIVE row (the 10 s poll and
  // every PATCH reload land through backends.data) and closes itself when the
  // row disappears (deleted mid-flight, un-materialized by federation).
  const [drawerBackendId, setDrawerBackendId] = useState<number | null>(null);
  const drawerBackend =
    drawerBackendId === null ? null : (backends.data ?? []).find((x) => x.id === drawerBackendId) ?? null;

  // Connect-token rotation (remote rows) lives on the PAGE, not in the
  // drawer, so an unacknowledged one-time token survives — and blocks — a row
  // switch: rotate() kills the old token server-side the moment it resolves,
  // so walking away (row switch, ×, Escape, scrim) before copying would
  // destroy the only copy. Same invariant RemoteRenameModal pins (#35), kept
  // on the new surface: the drawer goes undismissable and rows inert until
  // the token is acknowledged.
  const [rotating, setRotating] = useState(false);
  const [issued, setIssued] = useState<{ id: number; token: string } | null>(null);
  const [tokenAck, setTokenAck] = useState(false);
  const tokenPending = rotating || (issued !== null && !tokenAck);

  // The delete's own in-flight set (#202). The drawer's Delete folds the token
  // lock into its identity but had nothing for the round-trip, and ConfirmButton
  // disarms on confirm: arm → confirm → arm → confirm fired a SECOND DELETE,
  // whose only answer was a 404 toast landing on the success one. Keyed per row
  // (the same per-row rule as Users.tsx's `del-${id}` tag and the Federation
  // page's `pendingTags`), so an unrelated backend stays deletable.
  const [deletingIds, setDeletingIds] = useState<Set<number>>(new Set());

  // The Ack control lives inside the drawer: if the issuing row vanishes
  // (deleted by another admin/tab, un-materialized by federation on the
  // 10 s poll) the drawer unmounts with the only Ack control, so release
  // the lock instead of blocking every later openDrawer() until a page
  // reload (#140).
  useEffect(() => {
    if (issued !== null && drawerBackend?.id !== issued.id) {
      setIssued(null);
      setTokenAck(true);
    }
  }, [issued, drawerBackend]);

  const openDrawer = (id: number) => {
    if (tokenPending) return; // copy the pending token first — see above
    setDrawerBackendId(id);
  };

  const rotateToken = async (id: number) => {
    setRotating(true);
    try {
      const r = await api.rotateRemoteToken(id);
      setIssued({ id, token: r.token });
      setTokenAck(false);
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setRotating(false);
    }
  };

  const patch = async (id: number, p: BackendPatch): Promise<boolean> => {
    try {
      await api.patchBackend(id, p);
      backends.reload();
      return true;
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      // Revert optimistic controls (toggles, selects) to what the server
      // actually holds — the same reload-on-failure rule as #53's patch.
      backends.reload();
      return false;
    }
  };

  const remove = async (id: number) => {
    // The short-circuit Users.tsx keeps (#50): `deletingIds` is the affordance
    // mirror, so a confirm that lands before the re-render greying the button out
    // is refused here instead of firing a second DELETE. Per-row rather than one
    // page-wide lock so an unrelated backend stays deletable — and a single id
    // would be worse than useless: the first delete's `finally` would clear the
    // flag while a second row's DELETE was still in flight and re-arm it.
    if (deletingIds.has(id)) return;
    setDeletingIds((s) => new Set(s).add(id));
    try {
      await api.deleteBackend(id);
      // The catalog list is a different table: fire-and-forget, fired once the
      // delete has landed. The backends list is the one the row lives in, so it
      // is awaited INSIDE the guard (#181's span) — a bare reload() only bumps a
      // nonce, so the flag would release while the deleted row was still on
      // screen and live. A failed re-read is a stale table, not a failed delete.
      models.reload();
      try {
        await backends.reloadAsync();
        toast.push('success', 'Backend deleted.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Backend deleted', e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setDeletingIds((s) => {
        const next = new Set(s);
        next.delete(id);
        return next;
      });
    }
  };

  // The operator's order (#189), kept in state so the 10 s poll that replaces
  // the list re-sorts it instead of resetting the table to server order.
  const sort = useSort(backends.data ?? [], 'name', BACKEND_COLUMNS, byBackendId);
  const list = sort.rows;

  // One stem for both surfaces (page banner + modal note) so they cannot
  // drift (#41 ocr round): a failed users load empties the Owner selector
  // AND degrades the Owner column to raw ids — say both, once.
  const usersError = users.error ? usersFeedError(users.error) : null;
  const usersNoteAdd = usersFeedNote(users.error, users.loading, users.data !== null, 'add');
  const usersNoteEdit = usersFeedNote(users.error, users.loading, users.data !== null, 'edit');

  return (
    <div className="page">
      <div className="page-head">
        <h2>Backends</h2>
        <div className="page-head-actions">
          <button className="btn" onClick={() => setShowAddRemote(true)}>
            + Remote backend
          </button>
          <button className="btn primary" onClick={() => setShowAdd(true)}>
            + Add backend
          </button>
        </div>
      </div>

      {backends.loading && !backends.data ? (
        <Loading />
      ) : !backends.data ? (
        <Banner>{backends.error ?? 'Could not load backends.'}</Banner>
      ) : (
        <>
          {/* The owner selector feeds off the users load: when it fails the
              Owner select is silently empty and the fairness owner becomes
              unmanageable — surface it above the table with a retry, at the
              same spot as the refresh banner so failures are never
              off-screen (#41 ocr round). */}
          {usersError && (
            <Banner>
              {usersError}{' '}
              <button className="btn small" onClick={() => users.reload()}>
                Retry
              </button>
            </Banner>
          )}
          {/* Background polls are silent (#115): an in-flight poll shows
              nothing and the rows update in place — the old in-flight blink
              jumped the table down for a blink every 10 s. The #41
              honesty lives in the failed-poll state instead: the shared
              note below stays up while the poll is failing. */}
          {/* A failed poll must not replace the table (ticket #41): the
              rows shown are the last successful load — say so beside them
              instead of swapping the whole table for a banner for ≤10 s. */}
          {backends.error && (
            <Banner>Refresh failed — showing the last loaded list: {backends.error}</Banner>
          )}
          <section className="panel">
            {list.length === 0 ? (
              <Empty label="No backends configured yet." />
            ) : (
              // Scan layer (#55, the #53 contract): one row per backend,
              // constant height — nothing expands here. The whole row opens
              // the drawer and the name itself is the focusable keyboard/AT
              // trigger, so every trigger lives in the left region the drawer
              // never covers; no details button, no right-edge action column.
              // Health and draining ride as badges next to the name; the
              // summary line carries engine kind, key state and last sync.
              <div className="table-scroll table-wrap">
                <table>
                  <caption className="visually-hidden">Backends</caption>
                  <thead>
                    <tr>
                      <SortHeader sort={sort} colKey="name" label="Backend" />
                      <SortHeader sort={sort} colKey="base_url" label="Base URL" />
                      <SortHeader sort={sort} colKey="enabled" label="Enabled" />
                      <SortHeader sort={sort} colKey="models" label="Models" className="num" />
                      <th scope="col" className="col-owner">Owner</th>
                      <th scope="col" className="col-metrics">Summary</th>
                    </tr>
                  </thead>
                  <tbody>
                    {list.map((b) => {
                      // Synthetic (federation-materialized) backends: their
                      // health IS the channel (no HTTP to probe), and their
                      // rows are owned by the catalog sync, not by sync/edit.
                      const fed = isSyntheticBackendUrl(b.base_url);
                      // Remote backends: health is the live WS channel, the
                      // probe rides the tunnel, and there is no base_url to
                      // point anywhere — the connect token addresses them.
                      const remote = isRemoteBackendUrl(b.base_url);
                      return (
                        // Whole-row click opens the drawer. Keyboard/AT
                        // access stays on the name button (Enter on it fires
                        // a click that bubbles to this handler too).
                        <tr key={b.id} className="row-click" onClick={() => openDrawer(b.id)}>
                          <td className="model-name">
                            <button
                              type="button"
                              className="model-name-link"
                              title="Open settings"
                              onClick={() => openDrawer(b.id)}
                            >
                              {b.name}
                            </button>
                            {fed && (
                              <span className="badge fed" title="Materialized by federation — health is the peer channel">
                                federation
                              </span>
                            )}
                            {remote && (
                              <span className="badge remote" title="Remote backend — dials in over the remote channel; health is the live connection">
                                remote
                              </span>
                            )}
                            {b.online ? (
                              <span className="badge ok" title="Live reachability, re-checked at most once a minute">
                                ok
                              </span>
                            ) : (
                              <span className="badge err" title={b.health_error || 'unreachable'}>
                                offline
                              </span>
                            )}
                            {b.draining && (
                              <span className="tag warn" title="Draining: no new sessions; running conversations finish (graceful shutdown)">
                                draining
                              </span>
                            )}
                          </td>
                          <td className="mono dim">{b.base_url}</td>
                          {/* The toggle cell stops propagation: flipping
                              Enabled must never pop the drawer open
                              (row-click rule). */}
                          <td onClick={(e) => e.stopPropagation()}>
                            <Toggle
                              checked={b.enabled}
                              ariaLabel={`Enable ${b.name}`}
                              onChange={(v) => patch(b.id, { enabled: v })}
                            />
                          </td>
                          <td className="num">{b.model_count}</td>
                          <td className="col-owner" title={ownerCellTitle(b, fed)}>
                            {ownerCellLabel(
                              b,
                              fed,
                              b.owner_user_id !== null ? userNames.get(b.owner_user_id) : undefined,
                            )}
                          </td>
                          <td className="col-metrics">
                            {/* Read-only summary (one constant-height line);
                                clicking it opens the drawer like the row. */}
                            <button
                              type="button"
                              className="model-summary"
                              title="engine kind · stored API key · engine-reported version · last probe — click for settings"
                              aria-label={`Summary of ${b.name} — open settings`}
                              onClick={() => openDrawer(b.id)}
                            >
                              {backendKind(b)} · {b.has_key ? 'key set' : 'key unset'} ·{' '}
                              {b.server_version ? `v ${b.server_version}` : 'version unknown'} ·{' '}
                              {syncSummary(b)}
                            </button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </>
      )}

      {drawerBackend && (
        <BackendDrawer
          b={drawerBackend}
          users={users.data ?? []}
          usersNote={usersNoteEdit}
          rotating={rotating}
          issued={issued}
          tokenPending={tokenPending}
          deleting={deletingIds.has(drawerBackend.id)}
          onRotate={rotateToken}
          onAck={() => {
            setIssued(null);
            setTokenAck(true);
          }}
          patch={patch}
          onSync={setSyncTarget}
          onDelete={remove}
          onClose={() => setDrawerBackendId(null)}
        />
      )}

      {showAdd && (
        <BackendFormModal
          title="Add backend"
          users={users.data ?? []}
          usersNote={usersNoteAdd}
          onClose={() => setShowAdd(false)}
          onSubmit={async (name, base_url, api_key, _clearKey, owner) => {
            await api.createBackend(name, base_url, api_key || undefined, owner ?? undefined);
            toast.push('success', 'Backend added.');
            setShowAdd(false);
            backends.reload();
          }}
        />
      )}

      {showAddRemote && (
        <RemoteCreateModal
          onClose={() => setShowAddRemote(false)}
          onCreated={() => {
            setShowAddRemote(false);
            backends.reload();
          }}
        />
      )}

      {syncTarget && (
        <BackendSyncModal
          // Keyed on the backend id: the modal seeds its probe/checked state
          // per mount, so a re-render that swaps the target must remount it
          // rather than carry one backend's checked ids into another.
          key={syncTarget.id}
          backend={syncTarget}
          catalog={models.data ?? []}
          // Retained rows are still rows: with a stale-but-present catalog the
          // vanished block is computed from it, so the feed is not "down" and
          // must not be announced as such beside it (#50 ocr).
          catalogError={models.data ? null : models.error}
          probe={api.probeBackend}
          addModels={api.addBackendModels}
          patchModel={api.patchModel}
          metaWhere="the Models page"
          onClose={() => setSyncTarget(null)}
          onAdded={(count, skipped, metaFailed, metaError) => {
            toast.push(
              'success',
              addModelsToastText(count, skipped, metaFailed, 'the Models page', metaError),
            );
            setSyncTarget(null);
            backends.reload();
            models.reload();
          }}
        />
      )}
    </div>
  );
}

// ---------- backend settings drawer ----------

/**
 * One drawer row per setting (#55), each with a VISIBLE one-line helper —
 * every commit rides the page's single patch path (per-field PATCH,
 * revert-on-failure via reload, existing validation untouched). The three
 * backend kinds differ in what is editable, and every locked field says WHY
 * in its helper instead of silently disabling: federation rows are peer-
 * managed (identity from catalog frames, delete 409s), remote rows are
 * addressed by their connect token (base_url is the channel registry key),
 * and the engine API key only exists where the relay dials the engine itself.
 */
function BackendDrawer({
  b,
  users,
  usersNote,
  rotating,
  issued,
  tokenPending,
  deleting,
  onRotate,
  onAck,
  patch,
  onSync,
  onDelete,
  onClose,
}: {
  b: Backend;
  users: AdminUser[];
  usersNote?: string;
  rotating: boolean;
  issued: { id: number; token: string } | null;
  tokenPending: boolean;
  deleting: boolean;
  onRotate: (id: number) => Promise<void>;
  onAck: () => void;
  patch: (id: number, p: BackendPatch) => Promise<boolean>;
  onSync: (b: Backend) => void;
  onDelete: (id: number) => void;
  onClose: () => void;
}) {
  const fed = isSyntheticBackendUrl(b.base_url);
  const remote = isRemoteBackendUrl(b.base_url);
  // #202: the two reasons this Delete cannot run, in ONE value so the affordance
  // and the arm's identity cannot drift — the token lock (deleting would destroy
  // the one-time token with the drawer) and this row's own DELETE being in
  // flight. `disabled` gates the click; only the identity destroys an arm that
  // was made before either of them landed (#197).
  const deleteBlocked = tokenPending || deleting;
  // #202 sweep: `disabled` gates the CLICK and nothing else, so the tooltip is
  // the only explanation a greyed Delete ever gets — and it must cover every
  // reason the button is grey, not just the first. The drawer's own contract is
  // that a locked field says WHY instead of silently disabling, and the
  // in-flight case used to grey the button while the tooltip stayed empty.
  // Sequential ifs over one value (not a nested ternary): a third reason is one
  // more branch. Both true reads as the token case, because copying the token is
  // what unblocks the operator either way and the delete landing destroys it —
  // the in-flight sentence would point at a step that is already lost.
  let deleteBlockedWhy: string | undefined;
  if (tokenPending) {
    deleteBlockedWhy = 'Copy the new connect token first — deleting destroys it';
  } else if (deleting) {
    deleteBlockedWhy = 'Delete already in flight — this backend is being removed';
  }
  // The key draft is per-backend: the drawer stays mounted when another row
  // is clicked, so a half-typed key must not follow to the next backend
  // (the same live-row rule #53's drawer follows, done as a render-phase
  // reset instead of an effect — no stale frame in between).
  const [keyDraft, setKeyDraft] = useState('');
  const [draftFor, setDraftFor] = useState(b.id);
  if (draftFor !== b.id) {
    setDraftFor(b.id);
    setKeyDraft('');
  }
  const ownerValue = b.owner_user_id !== null ? String(b.owner_user_id) : '';
  // Resolved owner name for the read-only (federation) state — the same
  // label the Owner column prints, from the same feed.
  const ownerUser = b.owner_user_id !== null ? users.find((u) => u.id === b.owner_user_id) : undefined;
  const ownerName = ownerUser ? ownerUser.display_name || ownerUser.username : undefined;

  return (
    // Undismissable while a rotated token is unacknowledged (× , Escape and
    // the scrim all honour dismissable — the Drawer's own contract).
    <Drawer title={b.name} target={b.id} onClose={onClose} dismissable={!tokenPending}>
      {fed && (
        <Banner kind="info">
          Materialized by federation — this row mirrors a peer’s catalog over the channel. Its
          identity belongs to the catalog frames; only the serving switches below apply here.
        </Banner>
      )}
      <p className="dim drawer-meta">
        {b.online ? 'online' : 'offline'} · {backendKind(b)}
        {b.health_error ? ` — ${b.health_error}` : ''}
      </p>

      <DrawerRow
        label="Name"
        help={
          fed
            ? 'The peer names this row in its catalog frames — the label is theirs to choose.'
            : 'The label shown across the dashboard; catalog rows keep pointing at this backend.'
        }
      >
        {fed ? (
          <span>{b.name}</span>
        ) : (
          <EditableText
            value={b.name}
            ariaLabel={`Name of backend ${b.name}`}
            onCommit={(v) => patch(b.id, { name: v })}
          />
        )}
      </DrawerRow>

      <DrawerRow
        label="Engine URL"
        help={
          fed
            ? 'The peer://… channel key is materialized from catalog frames — federation owns it, editing would detach the channel from its row.'
            : remote
              ? 'remote://… is the channel registry key — the box dials in, there is no URL to point at.'
              : 'Where the engine lives (http(s) URL the relay dials). Changing it repoints every catalog row on this backend.'
        }
      >
        {fed || remote ? (
          <span className="mono">{b.base_url}</span>
        ) : (
          <EditableText
            mono
            value={b.base_url}
            ariaLabel={`Engine URL of backend ${b.name}`}
            onCommit={(v) => patch(b.id, { base_url: v })}
          />
        )}
      </DrawerRow>

      {!fed && !remote && (
        <DrawerRow
          label="API key"
          help="Sent to the engine as Authorization: Bearer on every request. Stored server-side and never shown back — set it, replace it, or clear it here."
        >
          <div className="drawer-fields">
            {b.has_key ? (
              <span className="mono" title="An API key is stored; its value is never sent back to the browser">
                •••••••• stored
              </span>
            ) : (
              <span className="dim">no key stored</span>
            )}
            <input
              className="input input-inline mono"
              type="password"
              placeholder={b.has_key ? 'replace…' : 'sk-…'}
              value={keyDraft}
              aria-label={`API key of backend ${b.name}`}
              onChange={(e) => setKeyDraft(e.target.value)}
            />
            <button
              className="btn small"
              disabled={!keyDraft.trim()}
              onClick={async () => {
                if (await patch(b.id, { api_key: keyDraft.trim() })) setKeyDraft('');
              }}
            >
              {b.has_key ? 'Replace key' : 'Set key'}
            </button>
            {b.has_key && (
              <button className="btn small" onClick={() => void patch(b.id, { api_key: '' })}>
                Clear key
              </button>
            )}
          </div>
        </DrawerRow>
      )}

      {remote && (
        <DrawerRow
          label="Connect token"
          help="The remote box authenticates over the channel with this token. Rotating kills the old one immediately and drops the live connection — the new token is shown exactly once, copy it before doing anything else."
        >
          {issued && issued.id === b.id ? (
            // Keyed on the token value: a second rotation must remount the
            // reveal, or its internal "Copied" state survives reconciliation
            // and the fresh, never-copied token reads as already secured.
            <TokenReveal
              key={issued.token}
              token={issued.token}
              label="New connect token (the old one is dead)"
              onAck={onAck}
            />
          ) : (
            <button className="btn small" disabled={rotating} onClick={() => void onRotate(b.id)}>
              {rotating ? 'Rotating…' : 'Rotate token'}
            </button>
          )}
        </DrawerRow>
      )}

      <DrawerRow
        label="Owner"
        help="Fairness credit: usage this backend’s own hardware serves is credited to this user in the federation ledger. Server-owned is free inside this relay’s own family."
      >
        {fed ? (
          <span>
            {ownerCellLabel(b, true, ownerName)}
          </span>
        ) : (
          <>
            <select
              className="input input-inline"
              value={ownerValue}
              aria-label={`Owner of backend ${b.name}`}
              onChange={(e) =>
                // 0 on the wire clears the owner (same contract the old edit
                // modal used): a number sets it, '' becomes 0.
                void patch(b.id, { owner_user_id: e.target.value === '' ? 0 : Number(e.target.value) })
              }
            >
              <option value="">Server — free to downstream</option>
              {users.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.display_name || u.username}
                </option>
              ))}
            </select>
            {usersNote && <Banner kind="info">{usersNote}</Banner>}
          </>
        )}
      </DrawerRow>

      <DrawerRow
        label="Draining"
        help="Graceful shutdown: refuse new sessions on this backend while running conversations finish. Off resumes normal routing."
      >
        <Toggle
          checked={b.draining}
          ariaLabel={`Drain backend ${b.name}`}
          onChange={(v) => void patch(b.id, { draining: v })}
        />
      </DrawerRow>

      <DrawerRow
        label="Model sync"
        help={
          fed
            ? 'Model rows arrive in the peer’s catalog frames — there is no endpoint to probe and nothing to add by hand.'
            : 'Probes the engine for its model list and offers the new ones for the catalog. Health is re-checked at most once a minute.'
        }
      >
        {fed ? (
          <span>Synced from the peer channel</span>
        ) : (
          <>
            <button className="btn small" onClick={() => onSync(b)}>
              Sync models…
            </button>
            <span className="dim">
              {b.last_probe_at
                ? b.last_probe_error
                  ? `last probe failed ${fmtDateTime(b.last_probe_at)}: ${b.last_probe_error}`
                  : `last probe ok ${fmtDateTime(b.last_probe_at)}`
                : 'never probed'}
            </span>
          </>
        )}
      </DrawerRow>

      <DrawerRow
        label={`Models in catalog (${b.model_count})`}
        help="Catalog rows this backend serves — prices, visibility and sharing are edited on the Model catalog page."
      >
        <Link to={ROUTES.adminModels}>Open the model catalog</Link>
      </DrawerRow>

      {fed ? (
        <div className="danger-zone">
          <span className="drawer-row-label">Removal</span>
          <p className="drawer-help">
            A federation row cannot be deleted here — it re-materializes from the next catalog
            frame. Disable the peer on the Federation page to stop serving it.
          </p>
        </div>
      ) : (
        <div className="danger-zone">
          <span className="drawer-row-label">Danger zone</span>
          {/* The explanation rides a wrapping <span>, not the button: a disabled
              control shows no `title` tooltip in Chromium/WebKit, so a title on
              the button is invisible in exactly the greyed state it explains —
              the same #44 finding the Usage/History filter hints already follow
              and MyServers' delete already fixes. The button stays `disabled`,
              so it is still genuinely inert while the delete is in flight; only
              the hover text moves to the span that still receives the hover. */}
          <span title={deleteBlockedWhy}>
            <ConfirmButton
              // The identity names the backend, not just the action: the drawer
              // stays mounted when another row is clicked, so an arm made here
              // would otherwise be waiting on the next backend's Delete (#197).
              // Every reason the click cannot run is folded in — the token lock and
              // this row's own in-flight delete (#202) — for the same reason
              // `disabled` cannot do it alone: it gates the click, not the arm.
              identity={confirmKey('delete', deleteBlocked ? `${b.id}-busy` : b.id)}
              label="Delete backend"
              // Deleting the row mid-rotation would destroy the one-time token
              // with the drawer (same hazard the modal's dismissal lock pins), and
              // re-confirming mid-delete would fire a second DELETE at a row the
              // first one already removed (#202).
              disabled={deleteBlocked}
              onConfirm={() => onDelete(b.id)}
            />
          </span>
          <p className="drawer-help">
            Removes the backend and its catalog rows. The engine keeps serving; a re-sync can add
            the models back.
          </p>
        </div>
      )}
    </Drawer>
  );
}

// ---------- remote backends ----------

function RemoteCreateModal({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: () => void;
}) {
  const [name, setName] = useState('');
  const [token, setToken] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The reveal's explicit acknowledgement: until it fires, the modal is
  // undismissable (scrim, × and Escape all route to onCreated, which would
  // destroy the only copy of a hash-only-stored token — the rotate flow in
  // this file pins the same invariant, #140).
  const [tokenAcked, setTokenAcked] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await api.createRemoteBackend(name.trim());
      setToken(res.token);
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  if (token) {
    return (
      <Modal title={`Remote backend created — ${name}`} onClose={onCreated} dismissable={tokenAcked}>
        <div className="form-stack">
          <TokenReveal token={token} label="Connect token" onAck={() => setTokenAcked(true)} />
          <p className="dim">
            Put it in the remote box’s env as <code>RELAY_TOKEN</code>, together with{' '}
            <code>HEADLESS=true</code>, <code>RELAY_URL</code> (this relay’s public URL,
            which must be <code>https://</code>) and <code>ENGINE_URL</code> (the engine it
            should expose). If this relay uses a self-signed cert (see Settings → TLS), also
            set <code>RELAY_PIN</code> to its fingerprint. The box dials in and shows online
            here.
          </p>
          <div className="modal-actions">
            <button className="btn primary" onClick={onCreated}>
              Done
            </button>
          </div>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title="Add remote backend" onClose={onClose}>
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <p className="dim">
          A remote backend lives on another machine (behind NAT is fine): that box dials in
          over the remote channel and exposes its local engine here. No inbound ports, no
          URL to fill in — just a connect token.
        </p>
        <Field label="Name">
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
        </Field>
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim()}>
            {busy ? 'Creating…' : 'Create & show token'}
          </button>
        </div>
      </form>
    </Modal>
  );
}
