// Shared backend modals (ticket #35 review): the add/edit form, the model-sync
// modal and the remote rename modal live here so the admin Backends page and
// the self-service My backends page run ONE implementation — the clone that
// briefly existed in MyServers.tsx started drifting immediately (remote rows,
// vanished block, dismissal lock). Every behaviour difference is an explicit
// prop:
//   users     — owner selector (admin only: a self-service user may not
//               reassign fairness credit, the server refuses it too)
//   catalog   — the "vanished" block (admin only: users cannot delete catalog
//               models, so "in catalog but gone upstream" is not theirs to act on)
//   rotate    — connect-token rotation (admin-only endpoint; omitted = plain
//               rename, which is what a user gets for an assigned remote row)
//   probe / addModels — the API pair, so the user surface rides /api/backends
//               and the admin surface /api/admin/backends through one flow.
import { useEffect, useMemo, useState } from 'react';
import type { FormEvent } from 'react';
import { errMsg } from '../api';
import type { AdminUser, Backend, CatalogModel, ModelPatch, ProbeResult } from '../api';
import { Banner, Empty, Field, Loading, Modal } from './ui';

/** The owner help paragraph (#47), SHARED by both modals so the two copies
 *  cannot drift (same reasoning as usersFeedError in Backends.tsx). The
 *  wording reads the same on a hub and on a spoke: the family is free, and
 *  only boundary crossings are metered — on a spoke that is what the hub
 *  borrows from this box; on a hub it is what this box borrows from a spoke
 *  (the spokes themselves are INSIDE the family, so "peered orgs" would
 *  contradict "free for every spoke" on a hub). */
function OwnerHelp({ subject }: { subject: string }) {
  return (
    <p className="dim">
      Every backend has an owner: a user, or the server itself. A user owner is credited in the
      federation fairness ledger when {subject} serves a peer — the hub-side mirror of a spoke’s
      capacity crediting its peer owner. Server-owned is free inside this relay’s own federation
      family: for its own users and, on a hub, for every spoke. Only traffic that crosses the
      family boundary is metered and earns credit — on a spoke, what the hub borrows from this
      box; on a hub, what this box borrows from a spoke.
    </p>
  );
}

// ---------- token reveal ----------

// TokenReveal shows a connect token exactly once: the server stores only the
// hash, so whatever is not copied here is gone. Copy button + explicit
// warning; the modal cannot be dismissed by an outside click (the default
// Modal has none — closing is the button). With onAck set (the rotate flow),
// a successful copy — or the explicit acknowledgement button — reports that
// the user has secured the token, which is what releases the modal's
// dismissal lock.
export function TokenReveal({ token, label, onAck }: { token: string; label: string; onAck?: () => void }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(token);
      setCopied(true);
      onAck?.();
    } catch {
      /* clipboard unavailable (http origin): the field is selectable anyway */
    }
  };
  return (
    <>
      <Banner kind="info">
        {label} — it is shown once and cannot be recovered; rotating replaces it.
      </Banner>
      <div className="token-row">
        <input className="input mono" readOnly value={token} onFocus={(e) => e.currentTarget.select()} />
        {/* type="button" is load-bearing: TokenReveal renders inside the
            edit modal's <form>, and a type-less button is an IMPLICIT
            SUBMIT — clicking Copy would also fire rename (PATCHing
            half-typed edits) and the save handler would unmount the modal,
            destroying the one-time token mid-copy. */}
        <button type="button" className="btn" onClick={copy}>
          {copied ? 'Copied' : 'Copy'}
        </button>
        {onAck && (
          <button type="button" className="btn" onClick={onAck}>
            I copied the token
          </button>
        )}
      </div>
    </>
  );
}

// ---------- add / edit form ----------

export function BackendFormModal({
  title,
  backend,
  users,
  usersNote,
  onClose,
  onSubmit,
}: {
  title: string;
  backend?: Backend;
  /** Owner-selector feed (admin only). Omitted = no owner field: a
   *  self-service user cannot move fairness credit. */
  users?: AdminUser[];
  /** Why the owner feed is unusable (failed/loading users load, ticket #41);
   *  rendered under the selector so an empty dropdown is not read as
   *  "no users exist". */
  usersNote?: string;
  onClose: () => void;
  onSubmit: (
    name: string,
    base_url: string,
    apiKey: string,
    clearKey?: boolean,
    owner?: number | null,
  ) => Promise<void>;
}) {
  const [name, setName] = useState(backend?.name ?? '');
  const [baseUrl, setBaseUrl] = useState(backend?.base_url ?? '');
  const [apiKey, setApiKey] = useState('');
  const [clearKey, setClearKey] = useState(false);
  // Fairness-credit owner (ticket #12, renamed to Server-owned in #47):
  // '' = the server itself owns the backend, else the user id.
  const [owner, setOwner] = useState<string>(backend?.owner_user_id != null ? String(backend.owner_user_id) : '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const ownerVal = owner === '' ? null : Number(owner);
      await onSubmit(name.trim(), baseUrl.trim(), apiKey.trim(), clearKey, ownerVal);
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      // Cleared on every path: on success the parent unmounts this modal,
      // but a handler that keeps it open must not leave the form stuck in
      // "Saving…".
      setBusy(false);
    }
  };

  return (
    // dismissable={!busy}: a save is one POST away from a half-written row;
    // an overlay click mid-flight closes the modal on a request nobody is
    // watching any more (the Modal contract the sibling modals honour).
    <Modal title={title} onClose={onClose} dismissable={!busy}>
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <Field label="Name">
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
        </Field>
        <Field label="Base URL">
          <input
            className="input mono"
            placeholder="http://localhost:8080"
            value={baseUrl}
            onChange={(e) => setBaseUrl(e.target.value)}
          />
        </Field>
        <Field label={backend?.has_key ? 'API key (leave blank to keep)' : 'API key (optional)'}>
          <input
            className="input"
            type="password"
            placeholder={backend?.has_key ? '••••••••' : 'sk-…'}
            value={apiKey}
            disabled={clearKey}
            onChange={(e) => setApiKey(e.target.value)}
          />
        </Field>
        {backend?.has_key && (
          <label className="checkbox-line">
            <input type="checkbox" checked={clearKey} onChange={(e) => setClearKey(e.target.checked)} />
            <span>Remove stored API key</span>
          </label>
        )}
        {users && (
          <>
            <Field label="Owner">
              <select className="input" value={owner} onChange={(e) => setOwner(e.target.value)}>
                <option value="">Server — free to downstream</option>
                {users.map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.display_name || u.username}
                  </option>
                ))}
              </select>
            </Field>
            {usersNote && <Banner kind="info">{usersNote}</Banner>}
            <OwnerHelp subject="this backend’s own hardware" />
          </>
        )}
        <div className="modal-actions">
          {/* Cancel is gated like the × and the overlay (dismissable={!busy}):
              a save already in flight must not be walked away from through
              the one control that ignored the busy state (#50). */}
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim() || !baseUrl.trim()}>
            {busy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>
    </Modal>
  );
}

// ---------- remote backends (rename, optional token rotate) ----------

// A remote backend is addressed by its connect token, not a base_url — the
// server refuses base_url changes on those rows — so editing one means
// rename (+ owner, admin) and, for an admin, rotating the token. The self-
// service surface passes neither users nor rotate: rename only.
export function RemoteRenameModal({
  backend,
  users,
  usersNote,
  rotate,
  onClose,
  onSave,
}: {
  backend: Backend;
  /** Owner-selector feed (admin only). */
  users?: AdminUser[];
  /** Why the owner feed is unusable (ticket #41), see BackendFormModal. */
  usersNote?: string;
  /** Connect-token rotation (admin-only endpoint): resolves to the fresh
   *  token, which is shown exactly once. Omitted = plain rename. */
  rotate?: () => Promise<string>;
  onClose: () => void;
  onSave: (name: string, owner: number | null) => Promise<void>;
}) {
  const [name, setName] = useState(backend.name);
  // Fairness-credit owner (ticket #19): the plain modal's selector, same
  // semantics — '' = no owner, else the user id. The API already accepts
  // owner_user_id on remote rows; only base_url edits are refused there.
  const [owner, setOwner] = useState<string>(backend.owner_user_id != null ? String(backend.owner_user_id) : '');
  const [token, setToken] = useState<string | null>(null);
  // A rotated token kills the old one server-side and is shown exactly once.
  // Until the user copies it (or acknowledges they have), every path that
  // closes this modal — ×, overlay click, Close, and a successful rename,
  // which closes via the parent's save handler — would destroy the only copy
  // and lock the remote box out until another rotation. So dismissal stays
  // locked.
  const [tokenAck, setTokenAck] = useState(false);
  const tokenPending = token !== null && !tokenAck;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The rotation REQUEST in flight counts too: rotate() has already killed
  // the old token server-side, but setToken has not landed yet — closing
  // during that window loses the new token before it was ever shown.
  // Same idiom as ResetPasswordModal: busy also holds the dialog shut.
  const locked = busy || tokenPending;

  const rename = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await onSave(name.trim(), owner === '' ? null : Number(owner));
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  const rotateNow = async () => {
    if (!rotate) return;
    setBusy(true);
    setError(null);
    try {
      setToken(await rotate());
      setTokenAck(false); // a fresh rotation re-locks the modal until acknowledged
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      title={`Edit remote backend — ${backend.name}`}
      onClose={onClose}
      dismissable={!locked}
    >
      <form onSubmit={rename} className="form-stack">
        {error && <Banner>{error}</Banner>}
        {token && (
          <TokenReveal
            // Keyed on the token value: a second rotation must remount the
            // reveal, or its internal "Copied" state survives reconciliation
            // and the fresh, never-copied token reads as already secured.
            key={token}
            token={token}
            label="New connect token (the old one is dead)"
            onAck={() => setTokenAck(true)}
          />
        )}
        <Field label="Name">
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        {users && (
          <>
            <Field label="Owner">
              <select className="input" value={owner} onChange={(e) => setOwner(e.target.value)}>
                <option value="">Server — free to downstream</option>
                {users.map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.display_name || u.username}
                  </option>
                ))}
              </select>
            </Field>
            {usersNote && <Banner kind="info">{usersNote}</Banner>}
            <OwnerHelp subject="this remote box’s own hardware" />
          </>
        )}
        <div className="modal-actions">
          {rotate && (
            <button
              type="button"
              className="btn"
              disabled={busy}
              onClick={rotateNow}
              title="Replaces the connect token and drops the live connection"
            >
              Rotate token
            </button>
          )}
          <button
            type="button"
            className="btn"
            onClick={onClose}
            disabled={locked}
            title={locked ? 'The connect token is being rotated or still needs copying — it is gone once this dialog closes' : undefined}
          >
            Close
          </button>
          <button
            type="submit"
            className="btn primary"
            disabled={busy || !name.trim() || tokenPending}
            title={tokenPending ? 'Saving closes this dialog — copy the new connect token first' : undefined}
          >
            {busy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>
    </Modal>
  );
}

// ---------- model sync ----------

export interface AddModelsResult {
  created: { id: number; name: string; upstream_model: string }[];
  skipped?: string[];
}

/** Toast copy for a finished add — ONE composition for both pages (#37
 *  review): the two copies differed only in where the user is told to fix
 *  unapplied engine meta, which `metaWhere` now carries. */
export function addModelsToastText(
  count: number,
  skipped: string[],
  metaFailed: number | undefined,
  metaWhere: string,
  metaError?: string,
): string {
  const base =
    skipped.length > 0
      ? `Added ${count} model(s); skipped ${skipped.length} (name already in catalog): ${skipped.join(', ')}.`
      : `Added ${count} model(s) to the catalog.`;
  if (!metaFailed) return base;
  return (
    base +
    ` Engine meta could not be applied to ${metaFailed} model(s) — set it on ${metaWhere}.` +
    (metaError ? ` Last error: ${metaError}.` : '')
  );
}

export function BackendSyncModal({
  backend,
  catalog,
  catalogError,
  probe,
  addModels,
  patchModel,
  metaWhere,
  onClose,
  onAdded,
}: {
  backend: Backend;
  /** Catalog feed for the vanished block (admin only): a user cannot delete
   *  catalog models, so showing them what they cannot clean up is noise. */
  catalog?: CatalogModel[];
  /** Why the catalog feed failed, if it did: the vanished block is a diff
   *  against the catalog, so a down feed must be named, not shown as an
   *  empty list (#50). */
  catalogError?: string | null;
  probe: (id: number) => Promise<ProbeResult>;
  addModels: (
    id: number,
    ids: string[],
    /** Detected modality seeds (#119) keyed by upstream id: the probe's
     *  detection for the rows being added, stored on the NEW rows at
     *  creation (source 'auto'). Rows already in the catalog are skipped
     *  server-side — a re-scan never rewrites declared modalities. */
    modalities?: Record<string, { input_modalities: string[]; output_modalities: string[] }>,
  ) => Promise<AddModelsResult>;
  /** PATCH fn used to adopt the engine's proposed meta (#37) onto the rows
   *  the admin adds — admin page passes the admin PATCH, the user page the
   *  owner PATCH (the proposal fields are in both field sets). Omitted =
   *  proposals are shown but never applied. */
  patchModel?: (id: number, p: ModelPatch) => Promise<unknown>;
  /** Where the engine meta can be edited afterwards ("the Models page" on
   *  the admin surface, "your model row" on the self-service one) — the
   *  tooltip must not send users on the user surface to an admin page. */
  metaWhere: string;
  onClose: () => void;
  /** metaFailed/metaError: how many added rows could not take the engine's
   *  proposed limits (#37) and the first failure's message — informational
   *  cells, editable wherever metaWhere says. */
  onAdded: (count: number, skipped: string[], metaFailed?: number, metaError?: string) => void;
}) {
  const [probe_, setProbe] = useState<ProbeResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [checked, setChecked] = useState<Set<string>>(new Set());
  const [adding, setAdding] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    probe(backend.id)
      .then((p) => {
        if (cancelled) return;
        setProbe(p);
        // Pre-check every newly discovered model (not yet in the catalog).
        setChecked(new Set((p.models ?? []).filter((m) => !m.in_catalog).map((m) => m.id)));
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(errMsg(e));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [backend.id]);

  // The backend sends null when the probe failed or found nothing.
  const discovered = useMemo(() => probe_?.models ?? [], [probe_]);

  const discoveredIds = useMemo(() => new Set(discovered.map((m) => m.id)), [discovered]);

  // In the catalog for this backend but no longer offered upstream. Only a
  // successful probe tells us what upstream actually offers; a failed probe
  // would make every catalog model look vanished.
  const catalogRows = catalog ?? [];
  const vanished = useMemo(
    () =>
      probe_?.ok
        ? catalogRows.filter(
            (m) => m.backend_id === backend.id && !discoveredIds.has(m.upstream_model),
          )
        : [],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [probe_, catalog, backend.id, discoveredIds],
  );

  const toggle = (id: string) => {
    setChecked((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const addSelected = async () => {
    const ids = [...checked];
    if (ids.length === 0) return;
    setAdding(true);
    // #119: carry the probe's detected modalities for the rows being added
    // — new rows are BORN with them (source 'auto', the seed is a guess).
    // Only detected rows contribute a seed; text/text is the column
    // default anyway. Rows already in the catalog are skipped server-side.
    const seeds: Record<string, { input_modalities: string[]; output_modalities: string[] }> = {};
    for (const m of discovered) {
      if (m.detected && m.input_modalities && m.output_modalities) {
        seeds[m.id] = {
          input_modalities: m.input_modalities,
          output_modalities: m.output_modalities,
        };
      }
    }
    let res: AddModelsResult;
    try {
      res = await addModels(backend.id, ids, seeds);
    } catch (e: unknown) {
      setError(errMsg(e));
      setAdding(false);
      return;
    }
    // Engine proposals (#37): the admin just chose to add these rows, so
    // adopt what the engine advertised FOR THE NEW ROWS ONLY. Rows already
    // in the catalog are never touched — admin-set values always win over
    // proposed ones. Best-effort: a failed PATCH leaves that row's cells at
    // 0 (editable wherever metaWhere says). The PATCHes are independent, so
    // they run CONCURRENTLY (#37 review) — serial awaits would block the
    // modal on "Adding…" for N round-trips; allSettled keeps a per-item
    // verdict, counts failures, and keeps the first error for the toast.
    let metaFailed = 0;
    let metaError: string | undefined;
    if (patchModel) {
      const byId = new Map(discovered.map((m) => [m.id, m]));
      const jobs: Promise<unknown>[] = [];
      for (const c of res.created) {
        const p = byId.get(c.upstream_model);
        if (!p) continue;
        const body: ModelPatch = {};
        if (p.context_length) body.context_length = p.context_length;
        if (p.max_tokens_cap) body.max_tokens_cap = p.max_tokens_cap;
        if (p.max_tokens_default) body.max_tokens_default = p.max_tokens_default;
        if (Object.keys(body).length === 0) continue;
        jobs.push(patchModel(c.id, body));
      }
      const results = await Promise.allSettled(jobs);
      for (const r of results) {
        if (r.status === 'rejected') {
          metaFailed++;
          metaError ??= errMsg(r.reason);
        }
      }
    }
    // OUTSIDE the try: the add succeeded, so a throw from the parent's
    // handler must not surface as an add-failure banner (and re-arm the
    // button for a duplicate submit).
    onAdded(res.created.length, res.skipped ?? [], metaFailed, metaError);
    // Normal path only (a throw above skips this): both call sites unmount
    // the modal here, but a call site that kept it open must not stay frozen
    // on "Adding…" with dismissable={!adding} locking every other exit (#50).
    setAdding(false);
    setChecked(new Set());
  };

  const newCount = discovered.filter((m) => !m.in_catalog).length;

  return (
    // dismissable={!adding}: the add is a committed batch — closing mid-flight
    // hides a write that still lands (the Modal contract).
    <Modal title={`Sync models — ${backend.name}`} onClose={onClose} wide dismissable={!adding}>
      {loading ? (
        <Loading label="Probing backend…" />
      ) : (
        <>
          {error && <Banner>{error}</Banner>}
          {probe_ && !probe_.ok && <Banner>{probe_.error || 'Probe failed.'}</Banner>}
          {probe_ && probe_.ok && (
            <Banner kind="info">
              Connected{probe_.server_version ? ` — server version ${probe_.server_version}` : ''}.{' '}
              {discovered.length} model(s) discovered, {newCount} new.
            </Banner>
          )}

          {probe_ && probe_.ok && discovered.length === 0 && !error && (
            <Empty label="No models discovered." />
          )}

          {probe_ && discovered.length > 0 && (
            <div className="table-scroll sync-list">
              <table>
                <thead>
                  <tr>
                    <th></th>
                    <th>Upstream model id</th>
                    <th>Status</th>
                    <th>Engine meta</th>
                  </tr>
                </thead>
                <tbody>
                  {discovered.map((m) => (
                    <tr key={m.id} className={m.in_catalog ? 'row-muted' : ''}>
                      <td>
                        <input
                          type="checkbox"
                          checked={checked.has(m.id)}
                          disabled={m.in_catalog}
                          onChange={() => toggle(m.id)}
                          aria-label={`Select ${m.id}`}
                        />
                      </td>
                      <td className="mono">{m.id}</td>
                      <td>
                        {m.in_catalog ? (
                          <span className="badge ok">in catalog</span>
                        ) : (
                          <span className="badge new">new</span>
                        )}
                      </td>
                      {/* Engine-advertised sizing (#37): applied to the row
                          when it is added; an in-catalog row keeps whatever
                          the catalog already says (proposals never overwrite
                          admin-set values). */}
                      <td className="dim">
                        {/* Boolean condition (#37 review): `a || b || c` would
                            render a stray "0" if the server ever sends an
                            explicit zero — compare, don't coerce. */}
                        {((m.context_length ?? 0) > 0 ||
                          (m.max_tokens_cap ?? 0) > 0 ||
                          (m.max_tokens_default ?? 0) > 0) && (
                          <span
                            title={
                              m.in_catalog
                                ? `Engine advertises these values; this row is already in the catalog, so its stored values stand (edit them on ${metaWhere}).`
                                : 'Engine-advertised values; adopted when the model is added.'
                            }
                          >
                            {[m.context_length && `ctx ${m.context_length}`,
                              m.max_tokens_cap && `cap ${m.max_tokens_cap}`,
                              m.max_tokens_default && `def ${m.max_tokens_default}`]
                              .filter(Boolean)
                              .join(' · ')}
                          </span>
                        )}
                        {/* Detected modalities (#119): shown the same way the
                            sizing proposal is — only when detection says more
                            than the text/text default. Adopted by NEW rows at
                            creation (source 'auto'); an in-catalog row keeps
                            whatever it declares (a re-scan never touches it). */}
                        {m.detected && (
                          <div
                            className="modality-detected"
                            title={
                              m.in_catalog
                                ? 'Detected from the engine; this row is already in the catalog, so its declared modalities stand (edit them in its drawer).'
                                : 'Detected from the engine (declared fields, else name heuristics); the new row is born with these and the admin can override them any time.'
                            }
                          >
                            in {m.input_modalities?.join(',')} · out {m.output_modalities?.join(',')}
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          {vanished.length > 0 && (
            <div className="vanished">
              <h4>⚠ In catalog but not discovered upstream</h4>
              {vanished.map((m) => (
                <div key={m.id} className="vanished-row">
                  <span className="mono">{m.upstream_model}</span>
                  <span className="dim">as “{m.name}”</span>
                </div>
              ))}
            </div>
          )}
          {/* The vanished list is a diff against the catalog: with the catalog
              feed down it is not empty, it is unknown — and silence read as
              "nothing vanished" (#50). */}
          {catalogError && (
            <p className="dim">
              The model catalog could not be loaded ({catalogError}), so nothing that vanished
              upstream can be listed here.
            </p>
          )}

          <div className="modal-actions">
            {/* Gated like the overlay/× (dismissable={!adding} on the Modal):
                closing mid-batch unmounts the modal and loses the committed
                POST's result and its toast (#140). */}
            <button className="btn" onClick={onClose} disabled={adding}>
              Close
            </button>
            <button
              className="btn primary"
              disabled={adding || checked.size === 0}
              onClick={addSelected}
            >
              {adding ? 'Adding…' : `Add selected (${checked.size})`}
            </button>
          </div>
        </>
      )}
    </Modal>
  );
}
