import { useRef, useState } from 'react';
import { ROUTES } from '../routes';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { api, errMsg } from '../api';
import { fmtAgo, fmtDateTime } from '../format';
import { apiBaseUrl } from '../relayurl';
import { useLoad } from '../useLoad';
import { useToast } from '../components/Toast';
import {
  Banner,
  ConfirmButton,
  CopyField,
  Empty,
  Field,
  Loading,
  Modal,
  useCopyButton,
} from '../components/ui';

/** A secret shown exactly once (API key or server token share this modal). */
interface ShownSecret {
  title: string;
  secret: string;
}

type CredType = 'key' | 'peer';

/** Which action holds a guard tag — a union, not a bare string: a typo at
 *  a begin() call site would still block the row but silently break the
 *  in-flight button label (scan2 ocr round). */
type PendingAction = 'create' | 'revoke' | 'rotate' | 'delete';

export default function KeysPage() {
  const toast = useToast();
  const keys = useLoad(() => api.keys().then((r) => r.keys), []);
  const peers = useLoad(() => api.myPeers().then((r) => r.peers), []);
  const info = useLoad(() => api.info(), []);
  // Server tokens only mean something while this instance is a hub (only a
  // hub accepts federation channels), so the choice follows the role.
  const fedRole = useLoad(() => api.fedRole(), []);
  const isHub = fedRole.data?.role === 'hub';

  const [credType, setCredType] = useState<CredType>('key');
  const [name, setName] = useState('');
  // Actions in flight, keyed per ROW (create has its own tag): a second
  // click while any action's round-trip is still running would double-submit
  // (rotate mints a second token, delete 404s noisily) — and a per-action
  // key would let Rotate and Delete→Confirm on one row interleave: the
  // delete lands first and the secret modal still pops a token for a
  // server that no longer exists (scan2 #55). The map records which action
  // holds the row (for button labels); the create form shares the guard.
  const [pending, setPending] = useState<Record<string, PendingAction>>({});
  // The check-then-set must be synchronous (ticket #41): `pending` here is
  // the render's closure, so two clicks in one frame both read the old map
  // and both pass. The ref is the truth; the state only mirrors it for
  // rendering (labels, disabled buttons).
  const pendingRef = useRef(new Set<string>());
  const begin = (tag: string, action: PendingAction) => {
    if (pendingRef.current.has(tag)) return false;
    pendingRef.current.add(tag);
    setPending((p) => ({ ...p, [tag]: action }));
    return true;
  };
  const end = (tag: string) => {
    pendingRef.current.delete(tag);
    setPending((p) => {
      const { [tag]: _drop, ...rest } = p;
      return rest;
    });
  };
  const [shown, setShown] = useState<ShownSecret | null>(null);
  // The shared copy-button state (#141): an explicit "Copy failed" label
  // carries the verdict on the button itself — a missed toast no longer
  // leaves "Copy" reading as untried next to a secret shown only once —
  // and the verdict resets when the secret changes (modal close included).
  const { copy: copySecret, label: copySecretLabel } = useCopyButton(shown?.secret ?? '');

  const effectiveType: CredType = isHub ? credType : 'key';
  const creating = pending.create !== undefined;
  // Flattened from a nested ternary (#141): the in-flight label cannot
  // desync from the idle one.
  const idleLabel = effectiveType === 'peer' ? 'Create server token' : 'Create key';
  const submitLabel = creating ? 'Creating…' : idleLabel;

  const create = async (e: FormEvent) => {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) return;
    // The same synchronous ref guard as the row actions (scan2 #55): busy
    // state alone lets two same-frame submits through — the check-then-set
    // on it is not synchronous, which is why the rows use the ref.
    if (!begin('create', 'create')) return;
    try {
      if (effectiveType === 'peer') {
        const r = await api.createPeer(trimmed);
        setShown({ title: `Server token created — ${r.peer.name}`, secret: r.token });
        peers.reload();
      } else {
        const k = await api.createKey(trimmed);
        setShown({ title: `Key created — ${k.name}`, secret: k.key });
        keys.reload();
      }
      setName('');
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      end('create');
    }
  };

  const revoke = async (id: number) => {
    if (!begin(`key-${id}`, 'revoke')) return;
    try {
      await api.deleteKey(id);
      // Await the refresh before declaring success (#141, the #41
      // reloadAsync contract): a failed refetch must not read as a clean
      // revoke over a stale table — and its failure is a REFRESH failure,
      // not a failed mutation.
      try {
        await keys.reloadAsync();
        toast.push('success', 'Key revoked.');
      } catch {
        toast.push('error', 'Key revoked, but the list could not be refreshed — reload to confirm.');
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      end(`key-${id}`);
    }
  };

  const rotatePeer = async (id: number, peerName: string) => {
    // Row-level tag: while a rotate round-trip runs, Delete on this row is
    // refused too (#55 — per-action keys let the two interleave).
    if (!begin(`peer-${id}`, 'rotate')) return;
    try {
      const r = await api.rotateMyPeer(id);
      setShown({ title: `Token rotated — ${peerName}`, secret: r.token });
      peers.reload();
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      end(`peer-${id}`);
    }
  };

  const deletePeer = async (id: number) => {
    if (!begin(`peer-${id}`, 'delete')) return;
    try {
      await api.deleteMyPeer(id);
      // Awaited refresh before plain success, same contract as revoke (#141).
      try {
        await peers.reloadAsync();
        toast.push('success', 'Server removed.');
      } catch {
        toast.push('error', 'Server removed, but the list could not be refreshed — reload to confirm.');
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      end(`peer-${id}`);
    }
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>My API keys</h2>
      </div>

      {/* fedRole drives the server-token UI; on failure the conservative
          default (not a hub) applies, but the operator must know why the
          federation controls are missing rather than silently misled. */}
      {fedRole.error && (
        <Banner>
          Could not load the federation role ({fedRole.error}) — assuming this relay is
          not a hub, so server-token creation is hidden.
        </Banner>
      )}

      <section className="panel">
        <h3>API base URL for your apps</h3>
        {info.loading && !info.data ? (
          <Loading />
        ) : info.error ? (
          <Banner>{info.error}</Banner>
        ) : (
          <CopyField
            value={apiBaseUrl(info.data?.relay_url)}
            hint="Not configured by the admin (PUBLIC_RELAY_URL)."
          />
        )}
      </section>

      <form className="panel form-row" onSubmit={create}>
        {isHub && (
          <Field label="Credential type">
            <select
              className="input"
              value={effectiveType}
              onChange={(e) => setCredType(e.target.value as CredType)}
            >
              <option value="key">API key (sk-…)</option>
              <option value="peer">Server token (fed-…)</option>
            </select>
          </Field>
        )}
        <Field label={effectiveType === 'peer' ? 'New server name' : 'New key name'}>
          <input
            className="input"
            placeholder={effectiveType === 'peer' ? 'e.g. home-server' : 'e.g. laptop'}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </Field>
        <button className="btn primary" type="submit" disabled={creating || !name.trim()}>
          {submitLabel}
        </button>
      </form>
      {isHub && effectiveType === 'peer' && (
        <p className="dim">
          A server token lets one of your relays (a spoke) connect to this hub —
          see the <Link to={ROUTES.setup}>setup guide</Link>. It cannot be used for inference.
        </p>
      )}

      <section className="panel">
        {keys.loading && !keys.data ? (
          <Loading />
        ) : keys.error ? (
          <Banner>{keys.error}</Banner>
        ) : !keys.data || keys.data.length === 0 ? (
          <Empty label="No API keys yet. Create one above." />
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Prefix</th>
                  <th>Created</th>
                  <th>Last used</th>
                  <th>Status</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {keys.data.map((k) => (
                  <tr key={k.id}>
                    <td>{k.name}</td>
                    <td className="mono">{k.prefix}…</td>
                    <td className="nowrap">{fmtDateTime(k.created_at)}</td>
                    <td className="nowrap">{k.last_used_at ? fmtDateTime(k.last_used_at) : 'never'}</td>
                    <td>
                      {k.revoked_at ? (
                        <span className="badge err" title={fmtDateTime(k.revoked_at)}>
                          revoked
                        </span>
                      ) : (
                        <span className="badge ok">active</span>
                      )}
                    </td>
                    <td className="actions">
                      {!k.revoked_at && (
                        // key: remount on guard-state change clears a stale
                        // arm — an armed Revoke that went disabled mid-arm
                        // must not come back armed when the guard lifts.
                        <ConfirmButton
                          key={pending[`key-${k.id}`] ?? 'idle'}
                          label="Revoke"
                          disabled={pending[`key-${k.id}`] !== undefined}
                          onConfirm={() => revoke(k.id)}
                        />
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {(isHub || (peers.data?.length ?? 0) > 0) && (
        <section className="panel">
          {/* The label here is deliberate (#91 review): this section lists the
              caller's federation tokens (api.myPeers(), minted above as type
              "Server token") — connected spokes, not the user's own backends,
              so it belongs to the token vocabulary and not to the renamed
              self-service page. */}
          <h3>My servers</h3>
          {peers.loading && !peers.data ? (
            <Loading />
          ) : peers.error ? (
            <Banner>{peers.error}</Banner>
          ) : !peers.data || peers.data.length === 0 ? (
            <Empty label="No server tokens yet. Create one above (type: Server token)." />
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Created</th>
                    <th>Last seen</th>
                    <th>Spoke version</th>
                    <th>Status</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {peers.data.map((p) => (
                    <tr key={p.id}>
                      <td>{p.name}</td>
                      <td className="nowrap">{fmtDateTime(p.created_at)}</td>
                      <td className="nowrap">{p.last_seen ? fmtAgo(p.last_seen) : 'never'}</td>
                      <td className="mono">{p.version || '—'}</td>
                      <td>
                        {p.enabled ? (
                          <span className="badge ok">enabled</span>
                        ) : (
                          <span className="badge err">disabled</span>
                        )}
                      </td>
                      <td className="actions">
                        {/* One row-level guard covers both actions: while
                            either holds the row, both buttons go inert and
                            begin() refuses the other (#55). The Delete
                            ConfirmButton remounts on guard change (key):
                            an arm made before the guard landed must not
                            survive it (scan2 ocr round — disabled clears
                            the button, not the arm). */}
                        <button
                          className="btn small"
                          disabled={pending[`peer-${p.id}`] !== undefined}
                          onClick={() => rotatePeer(p.id, p.name)}
                        >
                          {pending[`peer-${p.id}`] === 'rotate'
                            ? 'Rotating…'
                            : pending[`peer-${p.id}`] === 'delete'
                              ? 'Deleting…'
                              : 'Rotate token'}
                        </button>
                        <ConfirmButton
                          key={pending[`peer-${p.id}`] ?? 'idle'}
                          label="Delete"
                          disabled={pending[`peer-${p.id}`] !== undefined}
                          onConfirm={() => deletePeer(p.id)}
                        />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {shown && (
        // Not dismissable: this secret is shown exactly once and cannot be
        // recovered — the same hazard scan2 #53 closed for invite codes
        // (stray overlay click / Escape on the way to Copy destroys it).
        // Done is the only exit (scan2 ocr round).
        <Modal title={shown.title} onClose={() => setShown(null)} dismissable={false}>
          <Banner kind="info">
            This is the only time the full value is shown. Copy it now and store it
            safely.
          </Banner>
          <div className="key-box">
            <code className="key-text mono">{shown.secret}</code>
            <button className="btn" onClick={copySecret}>
              {copySecretLabel}
            </button>
          </div>
          <div className="modal-actions">
            <button className="btn primary" onClick={() => setShown(null)}>
              Done
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}
