import { useRef, useState } from 'react';
import { ROUTES } from '../routes';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { api, errMsg } from '../api';
import { fmtAgo, fmtDateTime } from '../format';
import { apiBaseUrl } from '../relayurl';
import { keyDeletable, keyListView } from './keyRows';
import { confirmKey } from '../components/confirm';
import { useLoad } from '../useLoad';
import { usePoll, HEALTH_POLL_MS } from '../usePoll';
import { useToast, staleRefresh } from '../components/Toast';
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
  // The server-token table only means something on a hub, or once a token
  // exists (the render gate below, and the poll reads the same value so the
  // two cannot drift). A FAILED peers load joins the disjuncts: the gate's
  // job is hiding the EMPTY list, never the error — on a spoke-only relay
  // whose first myPeers() failed, the panel's error Banner was unreachable
  // (#258). While the error stands the gate stays true, so the poll keeps
  // retrying and the panel recovers on its own.
  const showServers = isHub || (peers.data?.length ?? 0) > 0 || peers.error !== null;

  // Both tables here carry a live clock and neither had one: a key's "Last
  // used" is the whole answer to "did the app take the key I just pasted?",
  // and a token's "Last seen" is how an operator sees a spoke is still
  // dialling in — both sat frozen at mount (#180's tooltip was the apology,
  // #188 fixes the cause). One hook for the pair, so a tab focus costs one
  // burst rather than two, and the token leg only fires when that table is
  // actually on screen. The cadence matches every other list page, and the
  // cost is bounded: /api/keys is one indexed per-user SELECT, and /api/peers
  // adds three catalog counts per token row (shared models, visible models,
  // served models) — a per-row count over the local catalog, no upstream
  // probe and no cross-box fan-out, so 10 s is cheap rather than free.
  // `info` (currency) and `fedRole` (role) are deliberately NOT polled:
  // nothing they feed ages.
  usePoll(
    () => Promise.allSettled([
      keys.reloadAsync(),
      ...(showServers ? [peers.reloadAsync()] : []),
    ]),
    HEALTH_POLL_MS,
  );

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
  // Revoked keys are hidden by default (#148): this list is the working set,
  // and a key retired a year ago should not push the live ones off the top.
  // The toggle below always shows the hidden count, so hiding is never silent
  // — and the rows are never deleted by it, only folded away.
  const [showRevoked, setShowRevoked] = useState(false);
  const [shown, setShown] = useState<ShownSecret | null>(null);
  // The shared copy-button state (#141): an explicit "Copy failed" label
  // carries the verdict on the button itself — a missed toast no longer
  // leaves "Copy" reading as untried next to a secret shown only once —
  // and the verdict resets when the secret changes (modal close included).
  const { copy: copySecret, label: copySecretLabel } = useCopyButton(shown?.secret ?? '');

  const effectiveType: CredType = isHub ? credType : 'key';
  const creating = pending.create !== undefined;
  // Order + visibility for the table (revoked last, hidden unless asked for).
  const view = keyListView(keys.data ?? [], showRevoked);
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
        // Await the refresh before releasing the guard (#180 follow-up): the
        // create landed, so a failed re-read is a STALE table, not a failed
        // create — it goes to the shared stale-refresh helper, the same
        // contract revoke/purgeKey use. Fire-and-forget here let the reload
        // fail silently while every retained key was revoked, so the
        // revoked-fold branch kept asserting a count that no longer included
        // the key just minted.
        try {
          await peers.reloadAsync();
        } catch (refreshErr: unknown) {
          staleRefresh(toast, 'Server token created', refreshErr);
        }
      } else {
        const k = await api.createKey(trimmed);
        setShown({ title: `Key created — ${k.name}`, secret: k.key });
        try {
          await keys.reloadAsync();
        } catch (refreshErr: unknown) {
          staleRefresh(toast, 'Key created', refreshErr);
        }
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
      await api.revokeKey(id);
      // Await the refresh before declaring success (#141, the #41
      // reloadAsync contract): a failed refetch must not read as a clean
      // revoke over a stale table — and its failure is a REFRESH failure,
      // not a failed mutation, so it goes to the shared stale-refresh
      // helper (the error is logged, the wording is the one sentence).
      try {
        await keys.reloadAsync();
        toast.push('success', 'Key revoked.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Key revoked', e);
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      end(`key-${id}`);
    }
  };

  // The hard delete, offered only on a revoked row the server marked deletable
  // (keyDeletable). The row guard is the SAME tag as revoke's: one key row
  // holds one action at a time, so a revoke still in flight cannot be raced by
  // a delete and vice versa (#55 rule, applied to the new action).
  const purgeKey = async (id: number) => {
    if (!begin(`key-${id}`, 'delete')) return;
    try {
      await api.purgeKey(id);
      // Same contract as revoke: the delete landed, so a failed re-read is a
      // stale table, not a failed delete — and the shared helper keeps the
      // real error (401 vs timeout vs 500) in the console instead of
      // discarding it in a bare catch.
      try {
        await keys.reloadAsync();
        toast.push('success', 'Key deleted.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Key deleted', e);
      }
    } catch (err: unknown) {
      // The 409 the server answers a key that served with ("key has usage
      // history — it can be revoked, not deleted") lands here. The row hides
      // the button for exactly that case, so this is the race path (usage
      // recorded between the list load and the click), and the reason is
      // shown rather than a bare failure.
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
      // The token is shown once, so it is handed over as soon as it is minted —
      // the awaited refresh below must not delay it behind a round-trip.
      setShown({ title: `Token rotated — ${peerName}`, secret: r.token });
      // Awaited refresh INSIDE the guard, deletePeer's exact ordering (#141):
      // end() in the finally releases the row only once the re-read settles, so
      // a second action cannot interleave with it, and a failed re-read is a
      // stale table said out loud through the shared helper — not a discarded
      // promise over a row that still shows the pre-rotate token state.
      try {
        await peers.reloadAsync();
      } catch (e: unknown) {
        staleRefresh(toast, 'Server token rotated', e);
      }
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
      // Awaited refresh before plain success, same contract as revoke (#141),
      // and the same shared helper for its failure.
      try {
        await peers.reloadAsync();
        toast.push('success', 'Server removed.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Server removed', e);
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
        {/* ONE refresh-failure note for the key list, hoisted above the chain
            (#188 — the debt the folded branch below recorded and paid here).
            The page polls, so a failed /api/keys tick is reachable in EVERY
            branch below: useLoad keeps the last good rows, usePoll swallows the
            rejection by design (no toast), and a note inside the table branch
            left the all-revoked branch silently asserting a count it could no
            longer verify. The data guard is what buys the single message (#115):
            the bare-error branch below only renders when there is nothing to
            show, this one only when rows are retained — they cannot both show. */}
        {keys.error && keys.data && keys.data.length > 0 && (
          <Banner>
            Refresh failed — showing the last loaded keys: {keys.error}{' '}
            <button className="btn small" onClick={() => keys.reload()}>
              Retry
            </button>
          </Banner>
        )}
        {keys.loading && !keys.data ? (
          <Loading />
        ) : keys.error && (!keys.data || keys.data.length === 0) ? (
          <Banner>{keys.error}</Banner>
        ) : !keys.data || keys.data.length === 0 ? (
          <Empty label="No API keys yet. Create one above." />
        ) : view.allHidden ? (
          // Every key is revoked and folded away: the table is empty, but
          // "No API keys yet" would be a lie — say what is hidden instead
          // (#148: hiding must never read as losing).
          //
          // DEBT PAID (#180 review → #188): this branch used to carry no
          // refresh-failure note at all, and once the page started polling a
          // failed tick left it asserting the folded count with nothing beside
          // it. The note now lives above the chain, gated on
          // `keys.error && keys.data && keys.data.length > 0`, so it covers this
          // branch and the table branch from one place. Do not move it back in
          // here: the hoisted copy plus one here is the same sentence twice over
          // one panel (#115), and keysRefreshStale188.test.ts pins both halves.
          <Empty
            label={`No active keys — all ${view.revoked} of your keys are revoked.`}
          />
        ) : (
          <>
            {/* A failed reload must not replace the table (#180, the two-case
                pattern of Models / Users / AdminModels): useLoad keeps `data`
                across a failed reload, so the retained rows stay and the
                failure rides above them with a retry — the operator can still
                read the names and prefixes and revoke a key. Only the no-data
                case above swaps the panel for the bare banner. Since #188 the
                note itself is hoisted above the chain rather than repeated in
                each branch that can show stale rows. */}
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Your API keys</caption>
                <thead>
                  <tr>
                    <th scope="col">Name</th>
                    <th scope="col">Prefix</th>
                    <th scope="col">Created</th>
                    <th scope="col">Last used</th>
                    <th scope="col">Status</th>
                    <th scope="col"><span className="visually-hidden">Actions</span></th>
                  </tr>
                </thead>
                <tbody>
                  {view.rows.map((k) => (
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
                          // identity: the arm is labelled with what it was armed
                          // for, so an armed Revoke cannot surface as an armed
                          // Delete when the live→revoked swap reuses the fiber
                          // (#148), and folding the row guard in drops an arm
                          // made before that guard landed (#181: disabled clears
                          // the button, not the arm).
                          <ConfirmButton
                            identity={confirmKey('revoke', pending[`key-${k.id}`])}
                            label="Revoke"
                            disabled={pending[`key-${k.id}`] !== undefined}
                            onConfirm={() => revoke(k.id)}
                          />
                        )}
                        {keyDeletable(k) && (
                          // Same row guard tag as Revoke above: one action per
                          // row at a time (#55), and the same guard in the
                          // identity so an arm made before the guard landed
                          // cannot survive it. The `delete-` prefix is what
                          // keeps this identity disjoint from Revoke's: without
                          // it the two collide and a reused fiber hands one
                          // action's arm to the other (#148).
                          <ConfirmButton
                            identity={confirmKey('delete', pending[`key-${k.id}`])}
                            label="Delete"
                            title="Remove this revoked key for good — it cannot be recovered."
                            disabled={pending[`key-${k.id}`] !== undefined}
                            onConfirm={() => purgeKey(k.id)}
                          />
                        )}
                        {k.revoked_at && k.has_usage && (
                          // The row that cannot be deleted says so itself instead
                          // of leaving a dead control or a silent gap: usage_log
                          // names this key, so the row stays to keep its name in
                          // the billing history (#148, the shape of #15).
                          <span
                            className="dim"
                            title="This key has usage history, so its row stays to keep the name in that history. Revoking is the end of its life."
                          >
                            kept for usage history
                          </span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
        {view.revoked > 0 && (
          // Outside the conditional above on purpose: when every key is
          // revoked the table is empty, and that is exactly when the only way
          // to see them must still be on screen.
          <p className="dim">
            <button className="btn small" onClick={() => setShowRevoked((v) => !v)}>
              {showRevoked ? `Hide revoked (${view.revoked})` : `Show revoked (${view.revoked})`}
            </button>
          </p>
        )}
      </section>

      {showServers && (
        <section className="panel">
          {/* The label here is deliberate (#91 review): this section lists the
              caller's federation tokens (api.myPeers(), minted above as type
              "Server token") — connected spokes, not the user's own backends,
              so it belongs to the token vocabulary and not to the renamed
              self-service page. */}
          <h3>My servers</h3>
          {peers.loading && !peers.data ? (
            <Loading />
          ) : peers.error && (!peers.data || peers.data.length === 0) ? (
            <Banner>{peers.error}</Banner>
          ) : !peers.data || peers.data.length === 0 ? (
            <Empty label="No server tokens yet. Create one above (type: Server token)." />
          ) : (
            <>
              {/* The same two-case rule as the key table above (#180): a failed
                  reload keeps the rows and says so beside them, with a retry. */}
              {peers.error && (
                <Banner>
                  Refresh failed — showing the last loaded server tokens: {peers.error}{' '}
                  <button className="btn small" onClick={() => peers.reload()}>
                    Retry
                  </button>
                </Banner>
              )}
              <div className="table-scroll">
                <table>
                  <caption className="visually-hidden">Server tokens</caption>
                  <thead>
                    <tr>
                      <th scope="col">Name</th>
                      <th scope="col">Created</th>
                      <th scope="col">Last seen</th>
                      <th scope="col">Spoke version</th>
                      <th scope="col">Status</th>
                      <th scope="col"><span className="visually-hidden">Actions</span></th>
                    </tr>
                  </thead>
                  <tbody>
                    {peers.data.map((p) => (
                      <tr key={p.id}>
                        <td>{p.name}</td>
                        <td className="nowrap">{fmtDateTime(p.created_at)}</td>
                        {/* fmtAgo is recomputed on every render and the page
                            now polls (#188), so the relative text follows the
                            spoke instead of freezing for the session; the
                            tooltip still gives the exact instant — the
                            AdminFederation servers table's shape. */}
                        <td className="nowrap" title={p.last_seen ? fmtDateTime(p.last_seen) : undefined}>
                          {p.last_seen ? fmtAgo(p.last_seen) : 'never'}
                        </td>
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
                              begin() refuses the other (#55). Both ConfirmButtons
                              label their arm with the guard (identity), so an arm
                              made before the guard landed does not survive it
                              (scan2 ocr round — disabled clears the button, not
                              the arm), and the per-action namespace keeps the two
                              arms disjoint, so Rotate cannot inherit Delete's arm
                              when the row re-renders (#148 rule). Rotate is armed
                              for the same reason Delete is (#180): it invalidates
                              a live credential, and the blast radius is the peer's
                              tunnel, not this browser. */}
                          <ConfirmButton
                            identity={confirmKey('rotate', pending[`peer-${p.id}`])}
                            label={pending[`peer-${p.id}`] === 'rotate' ? 'Rotating…' : 'Rotate token'}
                            title="Rotating invalidates the current token immediately — the spoke's tunnel drops and it cannot reconnect until its owner is given the new token."
                            disabled={pending[`peer-${p.id}`] !== undefined}
                            onConfirm={() => rotatePeer(p.id, p.name)}
                          />
                          <ConfirmButton
                            identity={confirmKey('delete', pending[`peer-${p.id}`])}
                            label={pending[`peer-${p.id}`] === 'delete' ? 'Deleting…' : 'Delete'}
                            disabled={pending[`peer-${p.id}`] !== undefined}
                            onConfirm={() => deletePeer(p.id)}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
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
