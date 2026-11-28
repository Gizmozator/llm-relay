import { useEffect, useMemo, useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, isRemoteBackendUrl, isSyntheticBackendUrl } from '../api';
import type { Backend } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { useToast } from '../components/Toast';
import { Banner, ConfirmButton, Empty, Field, Loading, Modal, Toggle } from '../components/ui';
import { addModelsToastText, BackendFormModal, BackendSyncModal, RemoteRenameModal, TokenReveal } from '../components/BackendModals';

/** Shared stem for the failed-users-feed message (page banner + modal
 *  note, #41 ocr round): the failure degrades BOTH the Owner selector and
 *  the Owner column, and the two hand-written copies would drift. */
function usersFeedError(error: string): string {
  return `Could not load the user list (${error}) — the owner selector is empty and the Owner column shows raw user IDs until this succeeds.`;
}

/** The modal variant of the feed problem (#41): sequential ifs, not a
 *  ternary chain; the flow word is honest for each modal — Add has no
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

/** Owner cell label (#47, review round): the "Server" claim is LOCAL-only.
 *  A federated row's ownership lives with the PROVIDER — on a spoke the
 *  hub:// row has no local owner, and the free claim is per model
 *  (models.server_owned from the catalog frame), not per backend — so a fed
 *  row without a resolved owner keeps the neutral dash instead of claiming
 *  the hub's capacity is this box's to give away. */
function ownerCellLabel(b: Backend, fed: boolean, name: string | undefined): string {
  if (b.owner_user_id != null) return name ?? `user #${b.owner_user_id}`;
  return fed ? '—' : 'Server';
}

function ownerCellTitle(b: Backend, fed: boolean): string {
  if (b.owner_user_id != null)
    return 'Federation fairness credit: usage this backend’s own hardware serves is credited to this user';
  if (fed)
    return 'Federated backend: ownership lives with the provider — its models are free here only where the provider declared them server-owned';
  return 'Server-owned: free for this relay’s own users and, on a hub, for every spoke — usage crossing the family boundary is metered normally and earns fairness credit';
}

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
  // poll is cheap. Modals hold their own copies, so a reload never disturbs
  // editing.
  useEffect(() => {
    const t = setInterval(() => backends.reload(), 10_000);
    return () => clearInterval(t);
  }, [backends.reload]);

  const [showAdd, setShowAdd] = useState(false);
  const [showAddRemote, setShowAddRemote] = useState(false);
  const [editTarget, setEditTarget] = useState<Backend | null>(null);
  const [remoteEditTarget, setRemoteEditTarget] = useState<Backend | null>(null);
  const [syncTarget, setSyncTarget] = useState<Backend | null>(null);

  const patch = async (id: number, p: { enabled?: boolean; draining?: boolean }) => {
    try {
      await api.patchBackend(id, p);
      backends.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      backends.reload();
    }
  };

  const remove = async (id: number) => {
    try {
      await api.deleteBackend(id);
      toast.push('success', 'Backend deleted.');
      backends.reload();
      models.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    }
  };

  const list = backends.data ?? [];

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
          {/* The central stale flag in action (#41 ocr round): while the
              10 s poll is in flight the rows on screen are the last
              successful load — say so instead of letting them read fresh. */}
          {backends.stale && !backends.error ? <p className="dim">Refreshing…</p> : null}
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
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th>Name</th>
                      <th>Base URL</th>
                      <th>Enabled</th>
                      <th>Draining</th>
                      <th>Status</th>
                      <th>Server version</th>
                      <th>Last probe</th>
                      <th className="num">Models</th>
                      <th>Owner</th>
                      <th></th>
                    </tr>
                  </thead>
                  <tbody>
                    {list.map((b) => {
                      // Synthetic (federation-materialized) backends: their
                      // health IS the channel (no HTTP to probe), and their
                      // rows are owned by the catalog sync, not by sync/edit.
                      const fed = isSyntheticBackendUrl(b.base_url);
                      // Remote backends: health is the live WS channel, the
                      // probe rides the tunnel, and Edit means rename + token
                      // rotate (there is no base_url to point anywhere).
                      const remote = isRemoteBackendUrl(b.base_url);
                      return (
                      <tr key={b.id}>
                        <td>
                          {b.name}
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
                        </td>
                        <td className="mono">{b.base_url}</td>
                        <td>
                          <Toggle checked={b.enabled} onChange={(v) => patch(b.id, { enabled: v })} />
                        </td>
                        <td>
                          <span title="Drain: refuse new sessions, let running conversations finish (graceful shutdown)">
                            <Toggle checked={b.draining} onChange={(v) => patch(b.id, { draining: v })} />
                          </span>
                        </td>
                        <td>
                          {b.online ? (
                            <span className="badge ok" title="Live reachability, re-checked at most once a minute">
                              ok
                            </span>
                          ) : (
                            <span className="badge err" title={b.health_error || 'unreachable'}>
                              offline
                            </span>
                          )}
                          {b.has_key && <span className="tag" title="API key stored">key</span>}
                        </td>
                        <td className="mono">{b.server_version ?? '—'}</td>
                        <td className="nowrap" title={b.last_probe_error ?? undefined}>
                          {fmtDateTime(b.last_probe_at)}
                        </td>
                        <td className="num">{b.model_count}</td>
                        <td title={ownerCellTitle(b, fed)}>
                          {ownerCellLabel(
                            b,
                            fed,
                            b.owner_user_id != null ? userNames.get(b.owner_user_id) : undefined,
                          )}
                        </td>
                        <td className="actions">
                          {/* Synthetic backends expose nothing editable: sync
                              and probe have nothing to talk to, an Edit would
                              repoint the base_url the materializer keys on
                              (validation failure or a detached federation),
                              and Delete 409s — the rows re-materialize
                              anyway on the next catalog frame. */}
                          {!fed && (
                            <>
                              <button className="btn small" onClick={() => setSyncTarget(b)}>
                                Sync models
                              </button>
                              <button className="btn small" onClick={() => (remote ? setRemoteEditTarget(b) : setEditTarget(b))}>
                                Edit
                              </button>
                              <ConfirmButton label="Delete" onConfirm={() => remove(b.id)} />
                            </>
                          )}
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

      {remoteEditTarget && (
        <RemoteRenameModal
          backend={remoteEditTarget}
          users={users.data ?? []}
          usersNote={usersNoteEdit}
          rotate={() => api.rotateRemoteToken(remoteEditTarget.id).then((r) => r.token)}
          onClose={() => setRemoteEditTarget(null)}
          onSave={async (name, owner) => {
            // Always send the owner so the selector is authoritative: a number
            // sets it, null clears it (0 on the wire) — same contract as the
            // plain modal.
            await api.patchBackend(remoteEditTarget.id, { name, owner_user_id: owner ?? 0 });
            setRemoteEditTarget(null);
            backends.reload();
          }}
        />
      )}

      {editTarget && (
        <BackendFormModal
          title={`Edit backend — ${editTarget.name}`}
          backend={editTarget}
          users={users.data ?? []}
          usersNote={usersNoteEdit}
          onClose={() => setEditTarget(null)}
          onSubmit={async (name, base_url, api_key, clearKey, owner) => {
            const patchBody: {
              name?: string;
              base_url?: string;
              api_key?: string;
              owner_user_id?: number | null;
            } = {
              name,
              base_url,
            };
            if (clearKey) patchBody.api_key = '';
            else if (api_key) patchBody.api_key = api_key;
            // Always send the owner so the selector is authoritative: a number
            // sets it, null clears it (0 on the wire).
            patchBody.owner_user_id = owner ?? 0;
            await api.patchBackend(editTarget.id, patchBody);
            toast.push('success', 'Backend updated.');
            setEditTarget(null);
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
      <Modal title={`Remote backend created — ${name}`} onClose={onCreated}>
        <div className="form-stack">
          <TokenReveal token={token} label="Connect token" />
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
