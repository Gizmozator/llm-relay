// Hub↔hub peering (ticket #46): links to OTHER federation hubs. Each
// link shares an explicit list of this box's local models with the partner
// hub (and shows the partner's shared list as <partner>/<model>), over a
// mutually-proven WebSocket channel. Peering requires role=hub with a
// federation name, and a publicly CA-valid TLS endpoint on the listening
// side — pins are not supported here.
//
// #88 moved the old /admin/peering page into the Federation page as a
// section; #90 moved it again — it is now the body of the Federation page's
// Peering drawer (wide variant, lazy-loaded through lazyPage, like the Fed
// performance drawer), which is why it lives in components/ next to
// FairnessPanel rather than under pages/. The default export is what
// lazyPage needs; the panel, its data fetch and every control are the old
// page's, unchanged.
import { useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { api, errMsg } from '../api';
import type { PeerLink } from '../api';
import { fmtDateTime } from '../format';
import { awaitsPartnerToken, linkStatus, toggleId } from '../peering';
import { useLoad } from '../useLoad';
import type { LoadState } from '../useLoad';
import { useToast, staleRefresh } from './Toast';
import { Banner, ConfirmButton, CopyField, Empty, Field, Loading, Modal } from './ui';
import { confirmKey } from './confirm';

export default function PeeringSection() {
  const toast = useToast();
  const links = useLoad(() => api.peerLinks(), []);
  const [editing, setEditing] = useState<PeerLink | 'new' | null>(null);
  const [sharing, setSharing] = useState<PeerLink | null>(null);
  // A mint-once token waiting to be read: the create/rotate response is
  // the ONLY place the plaintext exists, so it gets its own modal until
  // the operator dismisses it.
  const [minted, setMinted] = useState<{ name: string; token: string } | null>(null);
  const [busyId, setBusyId] = useState<Record<number, boolean>>({});

  // One row action with the honest sequence: mutate → await the refetch →
  // then toast (a fire-and-forget reload used to claim success while the
  // stale row sat on screen — the Settings.tsx staleRefresh rule).
  const act = async (id: number, fn: () => Promise<unknown>, msg: string) => {
    setBusyId((b) => ({ ...b, [id]: true }));
    try {
      await fn();
      try {
        await links.reloadAsync();
        toast.push('success', msg);
      } catch (e: unknown) {
        staleRefresh(toast, msg, e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setBusyId((b) => {
        const { [id]: _drop, ...rest } = b;
        return rest;
      });
    }
  };

  // Rotate answers with the mint-once token, so it bypasses act(): the
  // token must reach the modal even though the list reload follows. Inside
  // the busyId guard it still runs act()'s awaited-refresh core, in the
  // order the hand-over dictates — mutate → hand over the token → await the
  // refetch — so the row stays disabled until the fresh list lands: the old
  // fire-and-forget links.reload() released the guard while the re-read was
  // in flight, leaving a stale row live (#248, the act() invariant comment
  // above; the AdminFederation Servers row's rotate is the same shape).
  const rotate = async (l: PeerLink) => {
    setBusyId((b) => ({ ...b, [l.id]: true }));
    try {
      const r = await api.rotatePeerLink(l.id);
      setMinted({ name: l.name, token: r.peer_token });
      try {
        await links.reloadAsync();
      } catch (e: unknown) {
        staleRefresh(toast, `Link “${l.name}” token rotated`, e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setBusyId((b) => {
        const { [l.id]: _drop, ...rest } = b;
        return rest;
      });
    }
  };

  return (
    <section className="panel">
      <div className="panel-head">
        <h3>Peering</h3>
        <button className="btn primary" onClick={() => setEditing('new')}>
          New link
        </button>
      </div>
      <p className="dim">
        Links to other federation hubs. Each link shares an explicit list of THIS box&apos;s
        models with the partner — nothing is shared until it is listed — and shows the
        partner&apos;s shared models here as <code>partner/model</code>. The side with the publicly
        CA-valid HTTPS endpoint listens; the other side dials. Certificates are verified against
        public CAs; pins are not supported. Requires role = hub with a federation name.
      </p>

      <LinkPanel
        state={links}
        busy={busyId}
        onEdit={setEditing}
        onShare={setSharing}
        onRotate={rotate}
        onAct={act}
      />

      {editing && (
        <LinkModal
          key={editing === 'new' ? 'new' : editing.id}
          initial={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onMinted={(name, token) => setMinted({ name, token })}
          onSaved={(msg) => {
            setEditing(null);
            toast.push('success', msg);
            links.reload();
          }}
        />
      )}
      {sharing && (
        <ShareModal
          link={sharing}
          onClose={() => setSharing(null)}
          onSaved={(msg) => {
            setSharing(null);
            toast.push('success', msg);
            links.reload();
          }}
        />
      )}
      {minted && (
        <Modal title="Link token — shown once" onClose={() => setMinted(null)}>
          <Banner kind="info">
            Send this token to the partner&apos;s admin over a channel of your choice. It is stored
            hashed and can never be read back — rotate the link to replace it.
          </Banner>
          <CopyField value={minted.token} hint="" label="Link token" />
          <div className="modal-actions">
            <button className="btn primary" onClick={() => setMinted(null)}>
              I have copied it
            </button>
          </div>
        </Modal>
      )}
    </section>
  );
}

function LinkPanel({
  state,
  busy,
  onEdit,
  onShare,
  onRotate,
  onAct,
}: {
  state: LoadState<PeerLink[]>;
  busy: Record<number, boolean>;
  onEdit: (l: PeerLink) => void;
  onShare: (l: PeerLink) => void;
  onRotate: (l: PeerLink) => Promise<void>;
  onAct: (id: number, fn: () => Promise<unknown>, msg: string) => Promise<void>;
}) {
  if (state.loading && !state.data) return <Loading />;
  if (!state.data || state.data.length === 0) {
    if (state.error) return <Banner>{state.error}</Banner>;
    return <Empty label="No peering links." />;
  }
  return (
    <>
      {/* An in-flight refetch says nothing (#115): the rows update in place.
          A failing one keeps the rows and says so — the banner naming the
          error is the single message (ocr #115: the shared note would have
          double-messaged exactly this page too). */}
      {state.error && <Banner>Refresh failed — showing the last loaded values. {state.error}</Banner>}
      <div className="table-scroll">
        <table>
          <caption className="visually-hidden">Peering links with other hubs</caption>
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Partner URL</th>
              <th scope="col">Direction</th>
              <th scope="col">Status</th>
              <th scope="col">Partner</th>
              <th scope="col">Last seen</th>
              <th scope="col">Shares</th>
              {/* #211: Share / Edit / Rotate / Disconnect sat under a header
                  that announced nothing. Hidden name: the column keeps the
                  width of its buttons. */}
              <th scope="col"><span className="visually-hidden">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {state.data.map((l) => {
              const st = linkStatus(l);
              return (
                <tr key={l.id}>
                  <td>{l.name}</td>
                  <td className="dim">
                    {l.partner_url || <span title="the partner has not shared their address yet — a listener link works without it">—</span>}
                  </td>
                  <td>{l.direction}</td>
                  <td>
                    <span className={st.cls}>{st.label}</span>
                    {awaitsPartnerToken(l) && (
                      <div>
                        <span className="badge warn">needs partner token</span>
                      </div>
                    )}
                  </td>
                  <td>
                    {l.partner_name || <span className="dim">—</span>}
                    {l.version && <span className="dim"> · {l.version}</span>}
                  </td>
                  <td className="nowrap">
                    {l.last_seen ? fmtDateTime(l.last_seen) : <span className="dim">never</span>}
                  </td>
                  <td>
                    {l.shared_models}m / {l.shared_groups}g
                  </td>
                  <td className="actions">
                    <button className="btn small" onClick={() => onShare(l)}>
                      Share
                    </button>
                    <button className="btn small" onClick={() => onEdit(l)}>
                      Edit
                    </button>
                    <ConfirmButton
                      identity={confirmKey('rotate', busy[l.id] ? 'busy' : undefined)}
                      label="Rotate"
                      title="Rotate this link's token? The partner must adopt the new token or its proofs stop verifying."
                      disabled={busy[l.id]}
                      onConfirm={() => onRotate(l)}
                    />
                    <ConfirmButton
                      // The disconnect is in the identity, not only in
                      // `disabled`: an arm made while the channel was live must
                      // not survive the re-read that says it is not, and must
                      // not come back when a later re-read says it is live
                      // again (#197, same fold as MyServers' blocked Delete).
                      identity={confirmKey('kick', busy[l.id] ? 'busy' : l.connected ? undefined : 'offline')}
                      label="Kick"
                      title="Drop the live channel now? The partner reconnects immediately unless the link is disabled."
                      disabled={busy[l.id] || !l.connected}
                      onConfirm={() => onAct(l.id, () => api.kickPeerLink(l.id), 'Channel dropped.')}
                    />
                    <button
                      className="btn small"
                      disabled={busy[l.id]}
                      onClick={() =>
                        onAct(
                          l.id,
                          () => api.patchPeerLink(l.id, { enabled: !l.enabled }),
                          l.enabled ? 'Link disabled.' : 'Link enabled.',
                        )
                      }
                    >
                      {l.enabled ? 'Disable' : 'Enable'}
                    </button>
                    <ConfirmButton
                      identity={confirmKey('delete', busy[l.id] ? 'busy' : undefined)}
                      label="Delete"
                      title="Delete this link? Its shared models vanish from the partner and the partner's rows are removed here."
                      disabled={busy[l.id]}
                      onConfirm={() => onAct(l.id, () => api.deletePeerLink(l.id), 'Link deleted.')}
                    />
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </>
  );
}

function LinkModal({
  initial,
  onClose,
  onMinted,
  onSaved,
}: {
  initial: PeerLink | null;
  onClose: () => void;
  onMinted: (name: string, token: string) => void;
  onSaved: (msg: string) => void;
}) {
  const [name, setName] = useState(initial?.name ?? '');
  const [url, setUrl] = useState(initial?.partner_url ?? '');
  const [direction, setDirection] = useState<'dialer' | 'listener'>(initial?.direction ?? 'listener');
  const [peerToken, setPeerToken] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      if (initial) {
        await api.patchPeerLink(initial.id, {
          name: name.trim(),
          partner_url: url.trim(),
          direction,
          // An empty field keeps the stored partner token (it is never
          // echoed back, so there is nothing to pre-fill).
          peer_token: peerToken.trim() || undefined,
        });
        onSaved('Link updated — the live channel was dropped to apply it.');
        return;
      }
      const r = await api.createPeerLink({
        name: name.trim(),
        partner_url: url.trim(),
        direction,
        peer_token: peerToken.trim() || undefined,
      });
      // The minted token goes to the parent FIRST: onSaved unmounts this
      // modal, and the token must already be in the parent's state when
      // the minted modal renders.
      onMinted(r.link.name, r.peer_token);
      onSaved(r.warning ? `Link created — ${r.warning}` : 'Link created.');
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  // The submit button's idle label (#141) — see the flattened button below.
  const idleLabel = initial ? 'Save' : 'Create';

  return (
    <Modal
      title={initial ? `Edit link: ${initial.name}` : 'New peering link'}
      onClose={onClose}
      dismissable={!busy}
    >
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <Field label="Name (this side's label for the partner)">
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
        </Field>
        <Field label="Partner URL (the partner hub's https:// address — its listener)">
          <input
            className="input"
            value={url}
            placeholder="https://relay.example.fi"
            onChange={(e) => setUrl(e.target.value)}
          />
          {/* #90: a listener-side operator usually has no partner address yet
              (the partner dials THIS box), so the URL is optional there and
              the hint says what it is actually for. */}
          {direction === 'listener' && (
            <p className="dim">
              Optional — needed only for probing the partner side. Leave it empty
              until the partner shares their address; you hand them this box&apos;s
              URL and link token.
            </p>
          )}
        </Field>
        <Field label="Direction (only flip this if this box's endpoint role actually changed)">
          <select
            className="input"
            value={direction}
            onChange={(e) => setDirection(e.target.value as 'dialer' | 'listener')}
          >
            <option value="listener">listener — this box is dialed by the partner</option>
            <option value="dialer">dialer — this box dials the partner</option>
          </select>
        </Field>
        <Field
          label={
            initial
              ? 'Partner token (leave empty to keep the stored one)'
              : 'Partner token (optional — paste the token the partner admin handed you)'
          }
        >
          <input
            className="input"
            value={peerToken}
            placeholder="hp-…"
            onChange={(e) => setPeerToken(e.target.value)}
          />
        </Field>
        <div className="modal-actions">
          <button className="btn" type="button" disabled={busy} onClick={onClose}>
            Cancel
          </button>
          {/* #90: the URL is required only for a dialer link (that is the side
              that dials out); a listener can be created before the partner's
              address exists. */}
          <button
            className="btn primary"
            type="submit"
            disabled={busy || !name.trim() || (direction === 'dialer' && !url.trim())}
          >
            {/* Flattened from a nested ternary (#141): the idle label first,
                the in-flight label can never desync from it. */}
            {busy ? 'Saving…' : idleLabel}
          </button>
        </div>
      </form>
    </Modal>
  );
}

function ShareModal({
  link,
  onClose,
  onSaved,
}: {
  link: PeerLink;
  onClose: () => void;
  onSaved: (msg: string) => void;
}) {
  const share = useLoad(() => api.peerLinkShare(link.id), [link.id]);
  // null = untouched (the loaded list is submitted unchanged); an array =
  // the edited set. Both halves are always PUT, so the server's "omitted
  // field keeps the stored half" rule never applies from this editor.
  const [modelIds, setModelIds] = useState<number[] | null>(null);
  const [groupIds, setGroupIds] = useState<number[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Intersect with the candidate lists (#140): an id the server still has in
  // model_ids/group_ids but no longer offers as a candidate (row deleted,
  // became federated/materialized) is invisible in the checkbox lists, yet
  // the verbatim PUT made SetPeerLinkShare reject the WHOLE write — every
  // save failed with no checkbox to uncheck. Dropped ids leave the share;
  // the visible checkboxes are exactly what is submitted.
  const candModelIds = new Set((share.data?.candidate_models ?? []).map((m) => m.id));
  const candGroupIds = new Set((share.data?.candidate_groups ?? []).map((g) => g.id));
  const models = (modelIds ?? share.data?.model_ids ?? []).filter((id) => candModelIds.has(id));
  const groups = (groupIds ?? share.data?.group_ids ?? []).filter((id) => candGroupIds.has(id));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api.putPeerLinkShare(link.id, { model_ids: models, group_ids: groups });
      onSaved('Share list updated — pushed to the partner.');
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      // Clear busy on BOTH paths (the LinkModal does the same): a throw out
      // of onSaved must not strand the modal with busy=true and a dead
      // dismissable={!busy} — the user could not close it.
      setBusy(false);
    }
  };

  // Loading and error render INSIDE the Modal shell (#140): the old early
  // returns put a bare spinner/banner outside any dialog — no title bar, no
  // Cancel — so the only way out of a failed share load was to click Share
  // on another row (clicking the same row re-rendered the same error).
  let body: ReactNode;
  if (share.loading && !share.data) {
    body = <Loading />;
  } else if (!share.data) {
    body = <Banner>{share.error ?? 'Share list unavailable.'}</Banner>;
  } else {
    body = (
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <p className="dim">
          Only what is checked here is visible to the partner, as <code>your-name/model</code>.
          Models learned from another hub or partner are never shareable onward — two hops is the
          cap.
        </p>
        <fieldset>
          <legend>Models</legend>
          {share.data.candidate_models.length === 0 && <p className="dim">No local models yet.</p>}
          {share.data.candidate_models.map((m) => (
            <label key={m.id} className="checkbox-line">
              <input
                type="checkbox"
                checked={models.includes(m.id)}
                onChange={() => setModelIds(toggleId(models, m.id))}
              />
              <span>
                {m.name}
                {!m.enabled && <span className="dim"> (disabled)</span>}
              </span>
            </label>
          ))}
        </fieldset>
        <fieldset>
          <legend>Groups</legend>
          {share.data.candidate_groups.length === 0 && <p className="dim">No local groups yet.</p>}
          {share.data.candidate_groups.map((g) => (
            <label key={g.id} className="checkbox-line">
              <input
                type="checkbox"
                checked={groups.includes(g.id)}
                onChange={() => setGroupIds(toggleId(groups, g.id))}
              />
              <span>
                {g.name}
                {!g.enabled && <span className="dim"> (disabled)</span>}
              </span>
            </label>
          ))}
        </fieldset>
        <div className="modal-actions">
          <button className="btn" type="button" disabled={busy} onClick={onClose}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>
    );
  }
  return (
    <Modal title={`Share with ${link.name}`} onClose={onClose} dismissable={!busy}>
      {body}
    </Modal>
  );
}
