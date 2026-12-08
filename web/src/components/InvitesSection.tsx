import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg } from '../api';
import type { Invite } from '../api';
import { DISPLAY_NAME_MAX_BYTES, fmtDateTime, utf8ByteLen } from '../format';
import { useLoad } from '../useLoad';
import { useToast } from './Toast';
import { Banner, ConfirmButton, CopyField, Empty, Field, Loading, Modal } from './ui';
import { confirmKey } from './confirm';

/** Status → badge class (same visual language as the Users page: ok =
 *  live, err = dead-by-hand, warn = dead-by-clock; used is a plain chip —
 *  a spent code is history, not a problem). */
const STATUS_CLASS: Record<Invite['status'], string> = {
  unused: 'badge ok',
  used: 'badge',
  revoked: 'badge err',
  expired: 'badge warn',
};

/**
 * The Invites drawer body of the Users page. It used to be its own
 * /admin/invites page; #88 folded it into the Users page as a section below
 * the users table, and #100 moved that section into a wide drawer opened from
 * the page head — the same shape the Federation page gave Peering in #90,
 * which is why this file lives in components/ next to PeeringSection rather
 * than under pages/: it is drawer content now, not a routed page, and the
 * default export is what lazyPage needs. Signup is invite-only, so minting a
 * code belongs beside the accounts it creates: the panel, its fetch, table
 * and create/revoke flows are the old page's — only its own heading is gone,
 * the drawer head titles the body now.
 */
export default function InvitesSection() {
  const toast = useToast();
  const invites = useLoad(() => api.invites().then((r) => r.invites), []);
  const [creating, setCreating] = useState(false);
  // In-flight bookkeeping feeds only ConfirmButton's disabled prop (the
  // two-step arm/confirm lives inside ConfirmButton — no hand-rolled label).
  const [revoking, setRevoking] = useState<Record<number, boolean>>({});

  const revoke = async (inv: Invite) => {
    setRevoking((r) => ({ ...r, [inv.id]: true }));
    try {
      await api.revokeInvite(inv.id);
      toast.push('success', 'Invite revoked.');
      invites.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setRevoking((r) => {
        const { [inv.id]: _drop, ...rest } = r;
        return rest;
      });
    }
  };

  return (
    <section className="panel">
      {/* No heading here on purpose: the Drawer head already renders the
          "Invites" title (and labels the dialog with it) — a second one in
          the body would be a duplicated title, twice for AT inside one
          dialog. The panel-head stays for the mint button's layout. */}
      <div className="panel-head">
        <button className="btn primary" onClick={() => setCreating(true)}>
          New invite code
        </button>
      </div>
      <p className="dim">
        Signup is invite-only: mint a code, hand it over, and your friend creates their own
        account on the sign-in page. Every code works exactly once.
      </p>

      {invites.loading && !invites.data ? (
        <Loading />
      ) : !invites.data || invites.data.length === 0 ? (
        invites.error ? (
          <Banner>{invites.error}</Banner>
        ) : (
          <Empty label="No invite codes yet." />
        )
      ) : (
        <>
          {invites.error && (
            <Banner>Refresh failed — showing the last loaded values. {invites.error}</Banner>
          )}
          <div className="table-scroll">
            <table>
              <caption className="visually-hidden">Invite codes</caption>
              <thead>
                <tr>
                  <th scope="col">ID</th>
                  <th scope="col">Label</th>
                  <th scope="col">Created</th>
                  <th scope="col">Expires</th>
                  <th scope="col">Status</th>
                  <th scope="col">Used by</th>
                  {/* #211: this cell held the row's only button and announced
                      nothing before it. Hidden name, so the column stays as
                      narrow as the button it holds. */}
                  <th scope="col"><span className="visually-hidden">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {invites.data.map((inv) => (
                  <tr key={inv.id}>
                    <td className="num">{inv.id}</td>
                    <td>{inv.label || <span className="dim">—</span>}</td>
                    <td className="nowrap">{fmtDateTime(inv.created_at)}</td>
                    <td className="nowrap">
                      {inv.expires_at ? fmtDateTime(inv.expires_at) : <span className="dim">never</span>}
                    </td>
                    <td>
                      <span className={STATUS_CLASS[inv.status]}>{inv.status}</span>
                    </td>
                    <td>{inv.used_by_name || <span className="dim">—</span>}</td>
                    <td className="actions">
                      {inv.status === 'unused' && (
                        <ConfirmButton
                          identity={confirmKey('revoke', revoking[inv.id] ? 'busy' : undefined)}
                          label="Revoke"
                          disabled={Boolean(revoking[inv.id])}
                          onConfirm={() => revoke(inv)}
                        />
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}

      {creating && (
        <CreateInviteModal onClose={() => setCreating(false)} onListChanged={() => invites.reload()} />
      )}
    </section>
  );
}

function CreateInviteModal({
  onClose,
  onListChanged,
}: {
  onClose: () => void;
  /** Re-reads the invite table: after a successful mint, and after a failed
   *  one whose POST may still have landed server-side (#140). */
  onListChanged: () => void;
}) {
  const toast = useToast();
  const [label, setLabel] = useState('');
  const [expiry, setExpiry] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The minted code lives only in this state: the server never returns it
  // again, so closing the dialog is the point of no return. It is held
  // INSIDE this dialog — the reveal switches the body of the same mounted
  // Modal instead of unmounting this one and mounting a second: the swap
  // commit would capture the second dialog's opener as the submit button
  // of the dialog being unmounted, and Done would restore focus to a
  // detached node, dumping it on <body> (#140). One dialog, one opener:
  // the still-mounted "New invite code" button.
  const [shown, setShown] = useState<{ code: string; label: string } | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    // The server caps the label at 64 UTF-8 BYTES (invites.go) — the same
    // byte-vs-character trap scan2 #9 closed for display names: a 22-char
    // CJK label is 66 bytes, maxLength-clean, and would die on the POST
    // with a raw server error after the code was already minted.
    if (utf8ByteLen(label.trim()) > DISPLAY_NAME_MAX_BYTES) {
      setError(`Label must fit in ${DISPLAY_NAME_MAX_BYTES} bytes — CJK and emoji take up to 4 bytes each.`);
      setBusy(false);
      return;
    }
    // datetime-local gives local wall-clock time; the API wants RFC3339.
    let iso: string | undefined;
    if (expiry) {
      const d = new Date(expiry);
      if (Number.isNaN(d.getTime())) {
        setError('Expiry is not a valid date.');
        setBusy(false);
        return;
      }
      iso = d.toISOString();
    }
    try {
      const r = await api.createInvite(label.trim() || undefined, iso);
      toast.push('success', 'Invite code created.');
      setShown({ code: r.code, label: r.invite.label });
      onListChanged();
    } catch (err: unknown) {
      // A POST that reached the server but lost its reply (network drop,
      // proxy 502, non-JSON body) already minted a code whose plaintext
      // exists only in the lost response. Treating every failure as
      // "nothing happened" hid that; re-read the list so the orphan row is
      // at least visible for revoke (#140).
      setError(
        `${errMsg(err)} — if the code was created before the reply was lost it is in the list but can never be shown again; revoke it and mint a new one.`,
      );
      setBusy(false);
      onListChanged();
    }
  };

  if (shown) {
    return (
      // Not dismissable: this code is shown exactly once and cannot be
      // recovered. An overlay click or a stray Escape on the way to Copy
      // used to destroy it permanently (scan2 #53) — Done is the only
      // exit. autoFocus on Done: the form branch (and the focused submit
      // button) is gone with this swap, so focus needs a new home inside
      // the dialog.
      <Modal title={shown.label ? `Invite — ${shown.label}` : 'Invite code'} onClose={onClose} dismissable={false}>
        <div className="form-stack">
          <Banner kind="info">
            Copy this code now — it is shown exactly once and cannot be recovered. If it is lost,
            revoke the row and mint a new one.
          </Banner>
          {/* hint renders only when value is empty — the code is always here,
              so pass "" (same as the shown-once token on AdminFederation). */}
          <CopyField label="Invite code" value={shown.code} hint="" />
          <div className="modal-actions">
            <button className="btn primary" autoFocus onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title="New invite code" onClose={onClose} dismissable={!busy}>
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <Field label="Label (optional)">
          <input
            className="input"
            value={label}
            // The shared constant, not a literal that drifts when the server
            // cap moves (#141).
            maxLength={DISPLAY_NAME_MAX_BYTES}
            placeholder="who is it for"
            autoFocus
            onChange={(e) => setLabel(e.target.value)}
          />
        </Field>
        <Field label="Expires (optional)">
          <input
            className="input"
            type="datetime-local"
            value={expiry}
            onChange={(e) => setExpiry(e.target.value)}
          />
        </Field>
        <p className="dim">
          One-time code, shown once. Leave the expiry empty for a code that never expires.
        </p>
        <div className="modal-actions">
          {/* disabled while minting: cancelling mid-request would abandon a
              code the server already created (it would pop up later over a
              closed dialog) and swallow the failure on an unmounted form. */}
          <button type="button" className="btn" disabled={busy} onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy}>
            {busy ? 'Minting…' : 'Create code'}
          </button>
        </div>
      </form>
    </Modal>
  );
}
