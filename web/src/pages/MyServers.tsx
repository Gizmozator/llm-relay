// My backends (tickets #35 + #36): self-service backend registration for
// ordinary users — own backends only, CRUD + probe/sync, and the model
// settings for the models on them (per-backend Models panel with inline
// editing: prices, context, concurrency, fast-pass, sharing). The whole page
// is gated on the user_backends admin toggle (the nav entry only appears when
// it is on; the API itself 404s when off). Fairness note: a backend you
// register is owned by you, so what its hardware serves credits your
// fairness ledger — and the prices you set on its models are what consumers
// pay and what you earn. The modals are the shared pair from
// components/BackendModals — same implementation the admin Backends page
// runs, minus the admin-only props (owner selector, vanished block, token
// rotate).
import { Fragment, useState } from 'react';
import { api, ApiError, errMsg, isRemoteBackendUrl } from '../api';
import type { Backend, CatalogModel, UserModelPatch } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { HEALTH_POLL_MS, usePoll } from '../usePoll';
import { useToast, staleRefresh } from '../components/Toast';
import { Banner, ConfirmButton, Empty, Loading, Toggle } from '../components/ui';
import { confirmKey } from '../components/confirm';
import { addModelsToastText, BackendFormModal, BackendSyncModal, RemoteRenameModal } from '../components/BackendModals';
import { OwnedModelTable } from '../components/OwnedModelTable';
import { fedShareTitle } from '../components/ModelCells';

export default function MyServersPage() {
  const toast = useToast();

  // Toggle-off detection (#9): with user_backends off the whole surface
  // answers the plain 404 — that is not a transient error to retry, it is
  // the feature being off (e.g. a bookmark opened after the admin turned it
  // off). Recognise it and show a calm state; the poll slows to a minute
  // instead of stopping — hammering a disabled endpoint every 10 s helps
  // nobody, but stopping it entirely made the state terminal: the loader's
  // setDisabled(false) below is the only recovery path this page has, and
  // it needs a poll to fire (admin flips it back on while the page is
  // open) (#140).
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
  // The poll keeps running while disabled (slower cadence): the plain 404
  // flips back to a 200 when the admin re-enables the toggle, and the
  // loader's setDisabled(false) is the only recovery path this page has —
  // the old early return made the disabled view a dead end until a
  // navigation away and back (#140). So the cadence is a value the hook
  // re-arms on, never an `enabled` gate: slowing down is fine, stopping is
  // what made the state terminal (#188).
  usePoll(() => backends.reloadAsync(), disabled ? 60_000 : HEALTH_POLL_MS);

  const [showAdd, setShowAdd] = useState(false);
  const [editTarget, setEditTarget] = useState<Backend | null>(null);
  // Remote rows an admin assigned (#19) are addressed by their connect
  // token, not a base_url — the server refuses base_url changes on them —
  // so Edit routes them to the rename-only modal (same split as the admin
  // page) instead of offering a field that can only 400.
  const [remoteEditTarget, setRemoteEditTarget] = useState<Backend | null>(null);
  const [syncTarget, setSyncTarget] = useState<Backend | null>(null);

  // Which row's DELETE is in flight (#202), keyed per backend like `modelsOpen`.
  // The Delete folds the model_count block into its identity but had nothing for
  // the round-trip, and ConfirmButton disarms on confirm: arm → confirm → arm →
  // confirm fired a second DELETE whose only answer was a 404/409 toast over the
  // success one. A set rather than one id: the first delete's `finally` would
  // clear a shared flag while a second row's DELETE was still running.
  const [deletingIds, setDeletingIds] = useState<Set<number>>(new Set());

  // Models on the caller's own backends (#36): one list, grouped per backend
  // at render. The rows copy mirrors the Admin Models pattern: a field commit
  // merges the PATCH response in place instead of a reload clobbering mid-edit
  // values in the other inputs of the table.
  //
  // The render-phase reset below is deliberate (#50 verdict): it is React's
  // documented "adjust state when the feed changes" shape — no half-applied
  // state is ever rendered — and an in-flight edit survives it because
  // EditableText ignores an adopt while its field has focus and commits on
  // blur otherwise. A useEffect reset would paint one frame of stale rows.
  const models = useLoad(() => api.myModels().then((r) => r.models), []);
  const [rows, setRows] = useState<CatalogModel[] | null>(null);
  const [rowsBase, setRowsBase] = useState<CatalogModel[] | null>(null);
  if (models.data !== rowsBase) {
    setRowsBase(models.data);
    setRows(models.data);
  }
  // Identity list for the share / fast-pass allowlist pickers (id + names
  // only — the minimal shape the user surface exposes).
  const users = useLoad(() => api.publicUsers().then((r) => r.users), []);
  // Currency for the price column labels (public-safe info endpoint).
  const info = useLoad(() => api.info(), []);
  const currency = info.data?.currency ?? '';
  // Federation role for the Share tooltip (the endpoint is auth-gated, not
  // admin-gated): on a spoke an allowlist / owner-only share never publishes,
  // and the tooltip must say so — same helper the admin page uses.
  const fedRole = useLoad(() => api.fedRole(), []);

  // Which backends' Models panels are expanded.
  const [modelsOpen, setModelsOpen] = useState<Set<number>>(new Set());
  const toggleModels = (id: number) =>
    setModelsOpen((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  const patchModel = async (id: number, p: UserModelPatch): Promise<boolean> => {
    try {
      const updated = await api.patchMyModel(id, p);
      setRows((prev) => (prev ?? []).map((m) => (m.id === id ? updated : m)));
      return true;
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      models.reload();
      return false;
    }
  };

  // The open row's models panel: loading / error / empty / table as early
  // returns (#141) — the old chain was a four-level nested ternary inside
  // the row map. A plain function (not a component) so the table keeps its
  // remount identity while the row stays open.
  const renderModelsPanel = (b: Backend) => {
    if (models.loading && !models.data)
      // In flight: the empty branch below would lie ("No models yet")
      // while the list is still arriving (#36 review).
      return <Loading />;
    if (models.error && !models.data)
      return <Banner>Model list unavailable: {models.error}</Banner>;
    const mine = (rows ?? []).filter((m) => m.backend_id === b.id);
    // Same two-case rule as the backends table above (#140): a failed
    // refetch rides as a note above retained rows, it does not replace them.
    if (models.error)
      return (
        <>
          <Banner>Model list refresh failed — showing the last loaded rows: {models.error}</Banner>
          {mine.length === 0 ? (
            <Empty label="No models on this backend yet — use Sync models to add some." />
          ) : (
            <OwnedModelTable
              models={mine}
              users={users.data}
              usersLoading={users.loading}
              usersError={users.error}
              currency={currency}
              shareTitle={fedRole.data ? fedShareTitle(fedRole.data.role) : null}
              patch={patchModel}
            />
          )}
        </>
      );
    if (mine.length === 0)
      return <Empty label="No models on this backend yet — use Sync models to add some." />;
    return (
      <OwnedModelTable
        models={mine}
        users={users.data}
        usersLoading={users.loading}
        usersError={users.error}
        currency={currency}
        shareTitle={fedRole.data ? fedShareTitle(fedRole.data.role) : null}
        patch={patchModel}
      />
    );
  };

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
    // The short-circuit Users.tsx keeps (#50): `deletingIds` is the affordance
    // mirror, so a confirm that lands before the re-render greying the button out
    // is refused here instead of firing a second DELETE at a gone backend.
    if (deletingIds.has(id)) return;
    setDeletingIds((s) => new Set(s).add(id));
    try {
      await api.deleteMyBackend(id);
      // Awaited refresh INSIDE the guard (#181's span): `reload()` only bumps a
      // nonce, so a fire-and-forget refetch would release the flag while the
      // deleted row was still on screen and live. A failed re-read is a stale
      // table, not a failed delete, so it goes to the shared helper.
      try {
        await backends.reloadAsync();
        toast.push('success', 'Backend removed.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Backend removed', e);
      }
    } catch (e: unknown) {
      // The 409 is the dead end the row's Models count already warns about:
      // owners manage their models' settings (#36) but removal stays
      // admin-only, so the honest advice is "an admin has to remove them".
      if (e instanceof ApiError && e.status === 409) {
        toast.push(
          'error',
          'This backend still has catalog models — model removal stays admin-only; ask an admin to remove them first.',
        );
      } else {
        toast.push('error', errMsg(e));
      }
    } finally {
      setDeletingIds((s) => {
        const next = new Set(s);
        next.delete(id);
        return next;
      });
    }
  };

  // Why this row's Delete cannot run, in ONE place so the affordance and the
  // arm's identity cannot drift (#197): 'blocked' is the 409 the server would
  // answer a backend that still has catalog models, 'busy' is this row's own
  // DELETE still being in flight (#202).
  const deleteGuard = (b: Backend) =>
    deletingIds.has(b.id) ? 'busy' : b.model_count > 0 ? 'blocked' : undefined;

  const list = backends.data ?? [];

  if (disabled) {
    return (
      <div className="page">
        <div className="page-head">
          <h2>My backends</h2>
        </div>
        <Banner kind="info">
          Self-service backend registration is disabled on this relay. An admin
          can turn it on on the Settings page (“Let users register their own
          backends”).
        </Banner>
      </div>
    );
  }

  return (
    <div className="page">
      <div className="page-head">
        <h2>My backends</h2>
        <div className="page-head-actions">
          <button className="btn primary" onClick={() => setShowAdd(true)}>
            + Add backend
          </button>
        </div>
      </div>

      <Banner kind="info">
        A backend you register here is yours: its uptime and what its hardware
        serves count as your contribution in the fairness ledger. Models you
        sync in enter the shared catalog — open a backend’s <b>Models</b> panel
        to price, tune and share them: the prices you set are what consumers
        pay and what your hardware earns. Renames, grouping, benchmarks and
        model removal stay with admins.
      </Banner>

      {backends.loading && !backends.data ? (
        <Loading />
      ) : backends.error && !backends.data ? (
        <Banner>{backends.error ?? 'Could not load backends.'}</Banner>
      ) : (
        <>
          {/* A failed background poll must not replace the retained table
              (#140, the admin Backends two-case pattern): useLoad keeps
              `data` across a failed reload, so the error rides as a note
              above the rows; only the no-data case replaces the panel. */}
          {backends.error && (
            <Banner>Refresh failed — showing the last loaded list: {backends.error}</Banner>
          )}
          <section className="panel">
          {list.length === 0 ? (
            <Empty label="You have no backends registered yet." />
          ) : (
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Your backends</caption>
                <thead>
                  <tr>
                    <th scope="col">Name</th>
                    <th scope="col">Base URL</th>
                    <th scope="col">Enabled</th>
                    <th scope="col">Status</th>
                    <th scope="col">Server version</th>
                    <th scope="col">Last probe</th>
                    <th scope="col" className="num">Models</th>
                    <th scope="col"><span className="visually-hidden">Actions</span></th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((b) => (
                    <Fragment key={b.id}>
                    <tr>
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
                        {/* Per-backend model settings (#36): prices, context,
                            concurrency, fast-pass, sharing — own models only. */}
                        <button
                          className="btn small"
                          aria-expanded={modelsOpen.has(b.id)}
                          onClick={() => toggleModels(b.id)}
                        >
                          {modelsOpen.has(b.id) ? '▾' : '▸'} Models
                        </button>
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
                              ? `${b.model_count} catalog model(s) still point at this backend — ask an admin to remove them first`
                              : undefined
                          }
                        >
                          <ConfirmButton
                            // Every reason the click cannot run is in the
                            // identity, not only in `disabled`: an arm made while
                            // the delete was allowed must not survive the poll
                            // that adds a model and blocks it (#197), nor the
                            // row's own DELETE landing under it (#202).
                            identity={confirmKey('delete', deleteGuard(b))}
                            label="Delete"
                            onConfirm={() => remove(b.id)}
                            disabled={deleteGuard(b) !== undefined}
                          />
                        </span>
                      </td>
                    </tr>
                    {modelsOpen.has(b.id) && (
                      <tr className="sub-row">
                        <td colSpan={8}>{renderModelsPanel(b)}</td>

                      </tr>
                    )}
                    </Fragment>
                  ))}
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
          onClose={() => setShowAdd(false)}
          onSubmit={async (name, base_url, api_key) => {
            await api.createMyBackend(name, base_url, api_key || undefined);
            toast.push('success', 'Backend added.');
            setShowAdd(false);
            backends.reload();
          }}
        />
      )}

      {editTarget && (
        <BackendFormModal
          title={`Edit backend — ${editTarget.name}`}
          backend={editTarget}
          onClose={() => setEditTarget(null)}
          onSubmit={async (name, base_url, api_key, clearKey) => {
            const p: { name?: string; base_url?: string; api_key?: string } = { name, base_url };
            if (clearKey) p.api_key = '';
            else if (api_key) p.api_key = api_key;
            await api.patchMyBackend(editTarget.id, p);
            toast.push('success', 'Backend updated.');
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
            toast.push('success', 'Backend renamed.');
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
          patchModel={api.patchMyModel}
          metaWhere="your model row"
          onClose={() => setSyncTarget(null)}
          onAdded={(count, skipped, metaFailed, metaError) => {
            toast.push(
              'success',
              addModelsToastText(count, skipped, metaFailed, 'your model row', metaError),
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
