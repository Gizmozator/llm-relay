import { Suspense, useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { api, errMsg, MAX_PASSWORD_BYTES, MIN_PASSWORD_LEN, passwordTooLong, passwordTooShort } from '../api';
import type { AdminUser, Role, User } from '../api';
import { fmtDateTime, DISPLAY_NAME_MAX_BYTES, utf8ByteLen } from '../format';
import { useLoad } from '../useLoad';
import { useToast } from '../components/Toast';
import { Banner, ConfirmButton, EditableNumber, EditableText, Empty, Field, Loading, Modal } from '../components/ui';
import { confirmKey } from '../components/confirm';
import { useAuth } from '../auth';
import { Drawer } from '../components/Drawer';
import { ErrorBoundary } from '../components/ErrorBoundary';
import { MAX_LIMIT } from '../components/RedLimitPanel';
import { lazyPage } from '../lazyPage';
import { chainPatch } from './patchChain';

/**
 * Invites drawer (#100): the section #88 merged under the users table now
 * opens from a head button as a wide drawer — the exact shape the Federation
 * page gave Peering and Fed performance (#90/#88). The body carries its own
 * table and modals, so it stays code-split: lazy-loaded when the drawer
 * first opens, through the shared one-retry lazyPage rule. The page is
 * admin-only by its route gate (RequireAdmin), so the drawer needs no gate of
 * its own — open state is all it tracks.
 */
const InvitesContent = lazyPage(() => import('../components/InvitesSection'));

export default function UsersPage() {
  const toast = useToast();
  const { user: me } = useAuth();
  const users = useLoad(() => api.users().then((r) => r.users), []);

  const [username, setUsername] = useState('');
  const [displayName, setDisplayName] = useState('');
  // Byte (not code-unit) gate on the display name — the server counts UTF-8
  // bytes, so maxLength alone lets a 64-CJK-character name through to a
  // rejected PATCH (#141).
  const nameTooLong = utf8ByteLen(displayName) > DISPLAY_NAME_MAX_BYTES;
  const [password, setPassword] = useState('');
  const [role, setRole] = useState<Role>('user');
  const [busy, setBusy] = useState(false);
  const [resetFor, setResetFor] = useState<number | null>(null);
  // Row actions in flight (per user+action): a second click while a
  // patch round-trip is running would double-submit.
  const [pending, setPending] = useState<Record<string, boolean>>({});

  // Invites drawer (#100): open state only — the body loads its own invite
  // list and mounts only while open. The #88 anchor contract: /admin/invites
  // redirects to /admin/users#invites and the hash OPENS the drawer — on a
  // cold load (initial state) AND on warm navigations (back/forward into the
  // anchored URL while this page is mounted: the route match is unchanged,
  // so nothing remounts and only a hash-watching effect fires). The router
  // location is the source, not window.location, so the effect and the
  // close-path hash cleanup below see exactly what the router sees.
  const location = useLocation();
  const navigate = useNavigate();
  const [invitesOpen, setInvitesOpen] = useState(() => location.hash === '#invites');
  useEffect(() => {
    if (location.hash === '#invites') setInvitesOpen(true);
  }, [location.hash]);

  // Closing CONSUMES the anchor: the drawer is gone, so the URL must stop
  // claiming #invites — otherwise a reload pops open the drawer the admin
  // just dismissed. replace, not push: the cleared URL replaces the anchored
  // entry instead of stacking a second history record for one dismissal.
  const closeInvites = () => {
    setInvitesOpen(false);
    if (location.hash === '#invites') {
      navigate(`${location.pathname}${location.search}`, { replace: true });
    }
  };

  const create = async (e: FormEvent) => {
    e.preventDefault();
    if (!username.trim() || passwordTooShort(password) || passwordTooLong(password) || nameTooLong) return;
    setBusy(true);
    try {
      await api.createUser(username.trim(), password, role, displayName.trim() || undefined);
      toast.push('success', `User “${username.trim()}” created.`);
      setUsername('');
      setDisplayName('');
      setPassword('');
      setRole('user');
      users.reload();
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  const patch = async (
    id: number,
    p: {
      disabled?: boolean;
      role?: Role;
      display_name?: string;
      /** Rename (#134): the server refuses a taken name (409) with create's
       *  rules; the original name lands in previous_username. */
      username?: string;
      price_multiplier?: number;
      fed_red_limit?: number;
      fed_red_exempt?: boolean;
    },
  ): Promise<boolean> => {
    try {
      await api.patchUser(id, p);
      // Reload only on success: the revert contract already restores the
      // input on failure, and a failed refetch would replace the whole
      // table (users.error) in the middle of someone's edit.
      users.reload();
      return true;
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      return false;
    }
  };

  // Permanent removal (the Disable toggle stays the soft lever). The
  // server refuses self-deletion, the last enabled admin, and owners of
  // federation servers — those surface as toasts, not silent failures.
  const remove = async (u: User) => {
    const tag = `del-${u.id}`;
    // Same double-fire guard toggleDisabled below has (#50): without it a
    // second click in the same frame fires a second DELETE whose only
    // answer is a confusing 404 toast.
    if (pending[tag]) return;
    setPending((p) => ({ ...p, [tag]: true }));
    try {
      await api.deleteUser(u.id);
      toast.push('success', `User “${u.username}” deleted.`);
      users.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setPending((p) => ({ ...p, [tag]: false }));
    }
  };

  const toggleDisabled = async (u: User) => {
    const tag = `dis-${u.id}`;
    if (pending[tag]) return;
    setPending((p) => ({ ...p, [tag]: true }));
    try {
      await patch(u.id, { disabled: !u.disabled });
    } finally {
      setPending((p) => {
        const { [tag]: _drop, ...rest } = p;
        return rest;
      });
    }
  };

  // Force-logout (#57): bump the account's token epoch so every dashboard
  // session it holds — remember-me tokens included — dies at its next
  // request. Idempotent and non-destructive: the target just signs in again,
  // API keys keep working. Allowed on your own row (sign yourself out).
  const signOut = async (u: User) => {
    const tag = `out-${u.id}`;
    if (pending[tag]) return;
    setPending((p) => ({ ...p, [tag]: true }));
    try {
      await api.signOutAll(u.id);
      toast.push('success', `“${u.username}” signed out of all sessions.`);
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setPending((p) => {
        const { [tag]: _drop, ...rest } = p;
        return rest;
      });
    }
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>Users</h2>
        <div className="page-head-actions">
          {/* #100: Invites moved from an inline section under the users
              table to this head button + drawer (the Peering /
              Fed-performance shape). No extra gate: the whole page is
              admin-only already, and nothing here reads draft state. */}
          <button className="btn" onClick={() => setInvitesOpen(true)}>
            Invites
          </button>
        </div>
      </div>

      <form className="panel form-row" onSubmit={create}>
        <Field label="Username">
          <input
            className="input"
            value={username}
            autoComplete="off"
            onChange={(e) => setUsername(e.target.value)}
          />
        </Field>
        <Field label="Display name (optional)">
          <input
            className="input"
            value={displayName}
            // maxLength counts UTF-16 code units; the server caps at BYTES
            // (DISPLAY_NAME_MAX_BYTES, mirrored from maxDisplayNameBytes) —
            // so this is only a coarse cap and the byte check below is the
            // real gate (#141).
            maxLength={DISPLAY_NAME_MAX_BYTES}
            onChange={(e) => setDisplayName(e.target.value)}
          />
        </Field>
        {nameTooLong && (
          <p className="dim">
            Display name must fit in {DISPLAY_NAME_MAX_BYTES} bytes — CJK and emoji take up to
            4 bytes each.
          </p>
        )}
        <Field label="Password">
          <input
            className="input"
            type="password"
            value={password}
            autoComplete="new-password"
            onChange={(e) => setPassword(e.target.value)}
          />
        </Field>
        {password !== '' && passwordTooShort(password) && (
          <p className="dim">Password must be at least {MIN_PASSWORD_LEN} bytes.</p>
        )}
        {password !== '' && passwordTooLong(password) && (
          <p className="dim">Password must be at most {MAX_PASSWORD_BYTES} bytes (the server hash limit).</p>
        )}
        <Field label="Role">
          <select className="input" value={role} onChange={(e) => setRole(e.target.value as Role)}>
            <option value="user">user</option>
            <option value="admin">admin</option>
          </select>
        </Field>
        <button
          className="btn primary"
          type="submit"
          disabled={busy || !username.trim() || passwordTooShort(password) || passwordTooLong(password) || nameTooLong}
        >
          {busy ? 'Creating…' : 'Create user'}
        </button>
      </form>

      <section className="panel">
        {users.loading && !users.data ? (
          <Loading />
        ) : !users.data || users.data.length === 0 ? (
          users.error ? (
            <Banner>{users.error}</Banner>
          ) : (
            <Empty label="No users." />
          )
        ) : (
          <>
            {/* A failed background refetch must NOT replace the table: the
                last good rows stay on screen (useLoad retains data) so
                inline editors mid-edit are not unmounted — the per-cell
                adopt rule already folds real server changes in by id. */}
            {users.error && (
              <Banner>Refresh failed — showing the last loaded values. {users.error}</Banner>
            )}
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Users</caption>
                <thead>
                  <tr>
                    <th scope="col">ID</th>
                    <th scope="col">Username</th>
                    <th scope="col">Name</th>
                    <th scope="col">Role</th>
                    <th scope="col" className="num">
                      Multiplier
                      <div className="th-sub">price ×</div>
                    </th>
                    <th scope="col" className="num">
                      Red limit
                      <div className="th-sub">inherit / limit / exempt</div>
                    </th>
                    <th scope="col">Status</th>
                    <th scope="col">Created</th>
                    <th scope="col"><span className="visually-hidden">Actions</span></th>
                  </tr>
                </thead>
                <tbody>
                  {users.data.map((u) => {
                    const isSelf = me?.id === u.id;
                    return (
                      <tr key={u.id}>
                        <td className="num">{u.id}</td>
                        <td>
                          {/* Admin rename (#134): the row edits the username
                              like it edits the display name — the server
                              refuses a taken name (409 toast) and EditableText
                              reverts the cell on failure. */}
                          <EditableText
                            value={u.username}
                            ariaLabel={`Username of ${u.username}`}
                            onCommit={(v) => patch(u.id, { username: v })}
                          />
                          {isSelf && <span className="tag">you</span>}
                          {/* The original name, admin surface only (#134):
                              previous_username never reaches a non-admin
                              payload, so rendering it here leaks nothing. */}
                          {u.previous_username && (
                            <div className="dim">formerly known as {u.previous_username}</div>
                          )}
                        </td>
                        <td>
                          <EditableText
                            value={u.display_name ?? ''}
                            allowEmpty
                            placeholder="—"
                            ariaLabel={`Display name of ${u.username}`}
                            onCommit={(v) => patch(u.id, { display_name: v })}
                          />
                        </td>
                        <td>
                          <RoleSelect
                            user={u}
                            disabled={isSelf}
                            onPatch={(next) => patch(u.id, { role: next })}
                          />
                        </td>
                        <td className="num">
                          <EditableNumber
                            display={String(u.price_multiplier ?? 1)}
                            max={1000}
                            ariaLabel={`Price multiplier of ${u.username}`}
                            onCommit={(n) => patch(u.id, { price_multiplier: n })}
                          />
                        </td>
                        <td className="num">
                          {/* Fairness red-limit override (tickets #26, #58):
                              three states — inherit the global limit, an
                              explicit limit, or exempt (∞, never cut off).
                              Admins are exempt server-side, so the cell
                              says so instead of offering a dead editor. */}
                          {u.role === 'admin' ? (
                            <span className="dim">exempt</span>
                          ) : (
                            <RedLimitCell user={u} onPatch={(p) => patch(u.id, p)} />
                          )}
                        </td>
                        <td>
                          {u.disabled ? (
                            <span className="badge err">disabled</span>
                          ) : (
                            <span className="badge ok">active</span>
                          )}
                        </td>
                        <td className="nowrap">{fmtDateTime(u.created_at)}</td>
                        <td className="actions">
                          <button className="btn small" onClick={() => setResetFor(u.id)}>
                            Reset password
                          </button>
                          <button
                            className="btn small"
                            disabled={Boolean(pending[`out-${u.id}`])}
                            onClick={() => signOut(u)}
                          >
                            {pending[`out-${u.id}`] ? 'Signing out…' : 'Sign out'}
                          </button>
                          {!isSelf && (
                            <button
                              className="btn small"
                              disabled={Boolean(pending[`dis-${u.id}`])}
                              onClick={() => toggleDisabled(u)}
                            >
                              {pending[`dis-${u.id}`]
                                ? u.disabled ? 'Enabling…' : 'Disabling…'
                                : u.disabled ? 'Enable' : 'Disable'}
                            </button>
                          )}
                          {!isSelf && (
                            <ConfirmButton
                              identity={confirmKey('delete', pending[`del-${u.id}`] ? 'busy' : undefined)}
                              label={pending[`del-${u.id}`] ? 'Deleting…' : 'Delete'}
                              disabled={Boolean(pending[`del-${u.id}`])}
                              onConfirm={() => remove(u)}
                            />
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </>
        )}
      </section>

      {resetFor !== null && (
        <ResetPasswordModal
          // Keyed on the user: a direct A→B switch (no null in between) must
          // remount with B's state rather than reuse A's mounted instance (#50).
          key={resetFor}
          userId={resetFor}
          onClose={() => setResetFor(null)}
          onDone={() => {
            toast.push('success', 'Password reset.');
            setResetFor(null);
          }}
        />
      )}

      {/* Invites drawer (#100): the old inline section, same panel and
          controls, behind the head button. Rendered only while open —
          Escape / the × / onClose runs closeInvites (clears the flag and
          consumes the #invites anchor) and unmounts the body (Drawer's
          contract), so the invite list never loads for a page view that does
          not show it. The create + shown-once-code modals live inside it;
          while one is up the Drawer stands down (its trap goes inert under a
          .modal-overlay), so the mint-once code keeps its
          no-accidental-dismiss guarantee. */}
      {invitesOpen && (
        <Drawer title="Invites" onClose={closeInvites} wide>
          {/* lazyPage retries once, then the rejection stands: a chunk that
              stays missing (tab left open across a redeploy) throws at
              render, and Suspense does not catch throws. The same boundary
              Layout puts around routes keeps that crash inside the drawer —
              the users table and any half-finished edit survive. Honest
              escape: Reload page (React.lazy caches the rejection, so the
              fallback's in-place retry cannot re-fetch a gone chunk; a
              reload picks up the new index.html and its real hashes). */}
          <ErrorBoundary label="the Invites drawer">
            <Suspense fallback={<Loading label="Loading invites…" />}>
              <InvitesContent />
            </Suspense>
          </ErrorBoundary>
        </Drawer>
      )}
    </div>
  );
}

/** Role select with revert-on-failure: a plain controlled select keeps the
 *  rejected choice on screen until some other render happens, so the pick
 *  lives in local state and snaps back when the PATCH is refused (same
 *  contract EditableText follows with its boolean return). */
function RoleSelect({
  user,
  disabled,
  onPatch,
}: {
  user: User;
  disabled: boolean;
  onPatch: (next: Role) => Promise<boolean>;
}) {
  const [val, setVal] = useState<Role>(user.role);
  // The revert must read the LATEST known role, not the prop captured when
  // the change handler was created (#41): if a reload lands a concurrent
  // role change while the PATCH is in flight, snapping back to the stale
  // closure value would show a role the server no longer holds.
  const latest = useRef<Role>(user.role);
  // While a PATCH is in flight the pick on screen is the user's, not the
  // server's: a reload that lands mid-flight carries the pre-change role and
  // would snap the select back under their cursor (#50). The in-flight value
  // wins until the PATCH resolves, then the next adopt catches up.
  const inFlight = useRef(false);
  // Overlapping PATCHes: pick admin then immediately user and the first
  // reply must not clear the second one's guard or revert the newer pick
  // (#50 ocr). Only the newest request owns the select.
  const seq = useRef(0);
  useEffect(() => {
    latest.current = user.role;
    if (!inFlight.current) setVal(user.role);
  }, [user.role]);
  return (
    <select
      className="input input-inline"
      value={val}
      disabled={disabled}
      onChange={(e) => {
        const next = e.target.value as Role;
        setVal(next);
        const mine = (seq.current += 1);
        inFlight.current = true;
        void onPatch(next).then((ok) => {
          if (mine !== seq.current) return; // a newer pick owns the select
          inFlight.current = false;
          if (!ok) setVal(latest.current);
        });
      }}
      aria-label={`Role of ${user.username}`}
    >
      <option value="user">user</option>
      <option value="admin">admin</option>
    </select>
  );
}

type RedLimitMode = 'inherit' | 'limit' | 'exempt';

/**
 * Fairness red-limit override cell (tickets #26, #58): a three-state
 * control — inherit the global limit, an explicit limit (the number editor
 * appears beside it), or exempt (∞: the account is never cut off, whatever
 * the global limit). The server stores exempt as the negative sentinel in
 * fed_red_limit, so the mode derives from the same column: null = inherit,
 * < 0 = exempt, ≥ 0 = limit. Selecting "limit" starts at 0 — the strictest
 * explicit limit, fail-safe while the admin types the real number.
 */
function RedLimitCell({
  user,
  onPatch,
}: {
  user: AdminUser;
  onPatch: (p: { fed_red_limit?: number; fed_red_exempt?: boolean }) => Promise<boolean>;
}) {
  const mode: RedLimitMode =
    user.fed_red_limit === null ? 'inherit' : user.fed_red_limit < 0 ? 'exempt' : 'limit';
  // Same revert discipline as RoleSelect (#41/#50): the revert reads the
  // LATEST known mode (a mid-flight reload must not snap the select to a
  // stale prop), and only the newest PATCH owns the select.
  const [val, setVal] = useState<RedLimitMode>(mode);
  const latest = useRef<RedLimitMode>(mode);
  const inFlight = useRef(false);
  const seq = useRef(0);
  // The mode PATCH and the number PATCH write the SAME column, so they must
  // not race (#140): picking "limit" sends {fed_red_limit: 0}, and a number
  // blurred while that request is still in flight would otherwise land as a
  // second, unordered PATCH — last-write-wins could silently discard the
  // typed limit. Both writers enqueue through chainPatch (#245): every write
  // to the column lands in the order the admin made them.
  const modeSettled = useRef<Promise<unknown>>(Promise.resolve());
  useEffect(() => {
    latest.current = mode;
    if (!inFlight.current) setVal(mode);
  }, [mode]);
  return (
    <span className="red-limit-cell">
      <select
        className="input input-inline"
        value={val}
        aria-label={`Red limit mode of ${user.username}`}
        onChange={(e) => {
          const next = e.target.value as RedLimitMode;
          if (next === val) return;
          setVal(next);
          const mine = (seq.current += 1);
          inFlight.current = true;
          const p =
            next === 'exempt'
              ? { fed_red_exempt: true }
              : next === 'limit'
                ? { fed_red_limit: 0 }
                : { fed_red_exempt: false };
          // Queued behind any pending number commit AND extending the chain
          // (#245): both writers to this column ride ONE order. The page's
          // patch resolves false instead of rejecting, and chainPatch's link
          // swallows anyway — the queue cannot be poisoned from either end.
          void chainPatch(modeSettled, () =>
            onPatch(p).then((ok) => {
              if (mine !== seq.current) return; // a newer pick owns the select
              inFlight.current = false;
              if (!ok) setVal(latest.current);
            }),
          );
        }}
      >
        <option value="inherit">inherit</option>
        <option value="limit">limit</option>
        <option value="exempt">exempt (∞)</option>
      </select>
      {val === 'limit' && (
        <EditableNumber
          // Mid-flight from inherit/exempt the column does not hold a limit
          // yet — show the 0 the switch just committed, not "null".
          display={user.fed_red_limit !== null && user.fed_red_limit >= 0 ? String(user.fed_red_limit) : '0'}
          // The shared server-ceiling constant, not a bare literal that can
          // drift from fedRedLimitMax (#141).
          max={MAX_LIMIT}
          ariaLabel={`Red limit of ${user.username}`}
          // Queued behind whatever the chain already holds and extending it
          // (#140/#245): the two writes share a column and must land in the
          // order the admin made them — consecutive commits included, which
          // the pre-#245 bare chain did not guarantee. EditableNumber's
          // contract accepts the promise: resolving false reverts the draft.
          onCommit={(n) => chainPatch(modeSettled, () => onPatch({ fed_red_limit: n }))}
        />
      )}
    </span>
  );
}

function ResetPasswordModal({
  userId,
  onClose,
  onDone,
}: {
  userId: number;
  onClose: () => void;
  onDone: () => void;
}) {
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // A settlement that lands after this dialog unmounted must stay silent:
  // the parent reuses this component for whichever user is selected, so a
  // PATCH closed mid-flight (for user A) resolving after the admin reopened
  // the dialog for user B must not close B's dialog with A's success toast.
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || passwordTooShort(password) || passwordTooLong(password)) return;
    setBusy(true);
    setError(null);
    try {
      await api.patchUser(userId, { password });
      if (!mounted.current) return; // dialog closed mid-flight: stay silent
      onDone();
    } catch (err: unknown) {
      if (!mounted.current) return;
      setError(errMsg(err));
      setBusy(false);
    }
  };

  return (
    <Modal title="Reset password" onClose={onClose} dismissable={!busy}>
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <Field label="New password">
          <input
            className="input"
            type="password"
            value={password}
            autoFocus
            autoComplete="new-password"
            onChange={(e) => setPassword(e.target.value)}
          />
        </Field>
        {password !== '' && passwordTooShort(password) && (
          <p className="dim">Password must be at least {MIN_PASSWORD_LEN} bytes.</p>
        )}
        {password !== '' && passwordTooLong(password) && (
          <p className="dim">Password must be at most {MAX_PASSWORD_BYTES} bytes (the server hash limit).</p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button
            type="submit"
            className="btn primary"
            disabled={busy || passwordTooShort(password) || passwordTooLong(password)}
          >
            {busy ? 'Saving…' : 'Set password'}
          </button>
        </div>
      </form>
    </Modal>
  );
}
