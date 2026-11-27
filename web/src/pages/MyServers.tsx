// My servers (ticket #35): self-service backend registration for ordinary
// users — own backends only, CRUD + probe/sync. The whole page is gated on
// the user_backends admin toggle (the nav entry only appears when it is on;
// the API itself 404s when off). Fairness note: a backend you register is
// owned by you, so what its hardware serves credits your fairness ledger.
// The modals are the shared pair from components/BackendModals — same
// implementation the admin Backends page runs, minus the admin-only props
// (owner selector, vanished block, token rotate).
import { useEffect, useState } from 'react';
import { api, ApiError, errMsg, isRemoteBackendUrl } from '../api';
import type { Backend } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { useToast } from '../components/Toast';
import { Banner, ConfirmButton, Empty, Loading, Toggle } from '../components/ui';
import { BackendFormModal, BackendSyncModal, RemoteRenameModal } from '../components/BackendModals';

export default function MyServersPage() {
  const toast = useToast();

  // Toggle-off detection (#9): with user_backends off the whole surface
  // answers the plain 404 — that is not a transient error to retry, it is
  // the feature being off (e.g. a bookmark opened after the admin turned it
  // off). Recognise it, show a calm state, and stop the poll: hammering a
  // disabled endpoint every 10 s helps nobody. A later success (admin flips
  // it back on while the page is open) clears the state.
  const [disabled, setDisabled] = useState(false);
  const backends = useLoad(
    () =>
      api
        .myBackends()
        .then((r) => {
          setDisabled(false);
          return r.backends;
        })
        .catch((e: unknown) => {
          if (e instanceof ApiError && e.status === 404) setDisabled(true);
          throw e;
        }),
    [],
  );

  // Live status badge honesty (same shared health cache as the admin page,
  // one real probe per backend per minute max). Modals hold their own copies.
  useEffect(() => {
    if (disabled) return;
    const t = setInterval(() => backends.reload(), 10_000);
    return () => clearInterval(t);
  }, [backends.reload, disabled]);

  const [showAdd, setShowAdd] = useState(false);
  const [editTarget, setEditTarget] = useState<Backend | null>(null);
  // Remote rows an admin assigned (#19) are addressed by their connect
  // token, not a base_url — the server refuses base_url changes on them —
  // so Edit routes them to the rename-only modal (same split as the admin
  // page) instead of offering a field that can only 400.
  const [remoteEditTarget, setRemoteEditTarget] = useState<Backend | null>(null);
  const [syncTarget, setSyncTarget] = useState<Backend | null>(null);

  const patch = async (id: number, p: { enabled?: boolean }) => {
    try {
      await api.patchMyBackend(id, p);
      backends.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      backends.reload();
    }
  };

  const remove = async (id: number) => {
    try {
      await api.deleteMyBackend(id);
      toast.push('success', 'Server removed.');
      backends.reload();
    } catch (e: unknown) {
      // The 409 is the dead end the row's Models count already warns about:
      // user-side model management is a companion ticket, so the honest
      // advice is "an admin has to remove its models first".
      if (e instanceof ApiError && e.status === 409) {
        toast.push(
          'error',
          'This server still has catalog models — remove its models first (ask an admin: user-side model management is not open yet).',
        );
      } else {
        toast.push('error', errMsg(e));
      }
    }
  };

  const list = backends.data ?? [];

  if (disabled) {
    return (
      <div className="page">
        <div className="page-head">
          <h2>My servers</h2>
        </div>
        <Banner kind="info">
          Self-service server registration is disabled on this relay. An admin
          can turn it on on the Settings page (“Let users register their own
          servers”).
        </Banner>
      </div>
    );
  }

  return (
    <div className="page">
      <div className="page-head">
        <h2>My servers</h2>
        <div className="page-head-actions">
          <button className="btn primary" onClick={() => setShowAdd(true)}>
            + Add server
          </button>
        </div>
      </div>

      <Banner kind="info">
        A server you register here is yours: its uptime and what its hardware
        serves count as your contribution in the fairness ledger. Models you
        sync in enter the shared catalog — ask an admin if you want them priced
        or grouped.
      </Banner>

      {backends.loading && !backends.data ? (
        <Loading />
      ) : backends.error ? (
        <Banner>{backends.error}</Banner>
      ) : (
        <section className="panel">
          {list.length === 0 ? (
            <Empty label="You have no servers registered yet." />
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Base URL</th>
                    <th>Enabled</th>
                    <th>Status</th>
                    <th>Server version</th>
                    <th>Last probe</th>
                    <th className="num">Models</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((b) => (
                    <tr key={b.id}>
                      <td>
                        {b.name}
                        {isRemoteBackendUrl(b.base_url) && (
                          <span className="badge remote" title="Remote backend — dials in over the remote channel; only its name is editable here">
                            remote
                          </span>
                        )}
                      </td>
                      <td className="mono">{b.base_url}</td>
                      <td>
                        <Toggle checked={b.enabled} onChange={(v) => patch(b.id, { enabled: v })} />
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
                      <td className="actions">
                        <button className="btn small" onClick={() => setSyncTarget(b)}>
                          Sync models
                        </button>
                        <button
                          className="btn small"
                          onClick={() => (isRemoteBackendUrl(b.base_url) ? setRemoteEditTarget(b) : setEditTarget(b))}
                        >
                          Edit
                        </button>
                        {/* A backend with catalog models cannot be deleted (409)
                            and a user cannot remove those models — so the
                            button is blocked where it can only fail, with the
                            reason on hover, instead of a dead-end toast. */}
                        <span
                          title={
                            b.model_count > 0
                              ? `${b.model_count} catalog model(s) still point at this server — ask an admin to remove them first`
                              : undefined
                          }
                        >
                          <ConfirmButton label="Delete" onConfirm={() => remove(b.id)} disabled={b.model_count > 0} />
                        </span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {showAdd && (
        <BackendFormModal
          title="Add server"
          onClose={() => setShowAdd(false)}
          onSubmit={async (name, base_url, api_key) => {
            await api.createMyBackend(name, base_url, api_key || undefined);
            toast.push('success', 'Server added.');
            setShowAdd(false);
            backends.reload();
          }}
        />
      )}

      {editTarget && (
        <BackendFormModal
          title={`Edit server — ${editTarget.name}`}
          backend={editTarget}
          onClose={() => setEditTarget(null)}
          onSubmit={async (name, base_url, api_key, clearKey) => {
            const p: { name?: string; base_url?: string; api_key?: string } = { name, base_url };
            if (clearKey) p.api_key = '';
            else if (api_key) p.api_key = api_key;
            await api.patchMyBackend(editTarget.id, p);
            toast.push('success', 'Server updated.');
            setEditTarget(null);
            backends.reload();
          }}
        />
      )}

      {remoteEditTarget && (
        <RemoteRenameModal
          backend={remoteEditTarget}
          onClose={() => setRemoteEditTarget(null)}
          onSave={async (name) => {
            // Rename only: no owner selector (fairness owner is the caller
            // already) and no token rotate (admin-only endpoint).
            await api.patchMyBackend(remoteEditTarget.id, { name });
            toast.push('success', 'Server renamed.');
            setRemoteEditTarget(null);
            backends.reload();
          }}
        />
      )}

      {syncTarget && (
        <BackendSyncModal
          // Keyed on the backend id: the modal seeds its probe/checked state
          // per mount (same rule as the admin Backends page).
          key={syncTarget.id}
          backend={syncTarget}
          probe={api.probeMyBackend}
          addModels={api.addMyBackendModels}
          onClose={() => setSyncTarget(null)}
          onAdded={(count, skipped) => {
            toast.push(
              'success',
              skipped.length > 0
                ? `Added ${count} model(s); skipped ${skipped.length} (name already in catalog): ${skipped.join(', ')}.`
                : `Added ${count} model(s) to the catalog.`,
            );
            setSyncTarget(null);
            backends.reload();
          }}
        />
      )}
    </div>
  );
}
