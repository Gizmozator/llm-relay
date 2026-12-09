import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, NOTICE_BODY_MAX, NOTICE_CAP, NOTICE_TITLE_MAX } from '../api';
import type { Notice } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import type { LoadState } from '../useLoad';
import { expirySubmitValue, expiryUnreadable } from '../notices';
import { useToast, staleRefresh } from '../components/Toast';
import { Banner, ConfirmButton, Empty, Field, Loading, Modal } from '../components/ui';
import { confirmKey } from '../components/confirm';

const SEVERITY_CLASS: Record<Notice['severity'], string> = {
  info: 'badge',
  warn: 'badge warn',
  error: 'badge err',
};

/** datetime-local wants local wall-clock "YYYY-MM-DDTHH:mm"; RFC3339 UTC
 *  → that, or "" for unset. An UNPARSEABLE non-null stamp also collapses to
 *  "" here — the modal surfaces that (expiryUnreadable) and only clears the
 *  stored value through the explicit remove action (expirySubmitValue),
 *  so the collapse can never silently delete an expiry. */
function toLocalInput(iso: string | null): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export default function AdminNoticesPage() {
  const toast = useToast();
  const notices = useLoad(() => api.adminNotices().then((r) => r.notices), []);
  const [editing, setEditing] = useState<Notice | 'new' | null>(null);
  const [deleting, setDeleting] = useState<Record<number, boolean>>({});

  const remove = async (n: Notice) => {
    setDeleting((d) => ({ ...d, [n.id]: true }));
    try {
      await api.deleteNotice(n.id);
      // Await the refresh before toasting success: the fire-and-forget
      // reload used to say "Notice deleted." even when the refetch failed
      // and the row sat on screen (the Settings.tsx staleRefresh pattern).
      try {
        await notices.reloadAsync();
        toast.push('success', 'Notice deleted.');
      } catch (e: unknown) {
        staleRefresh(toast, 'Notice deleted', e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setDeleting((d) => {
        const { [n.id]: _drop, ...rest } = d;
        return rest;
      });
    }
  };

  // The modal's save, on remove()'s contract (#248): the write landed, so the
  // success toast waits for the re-read and a FAILED re-read is a stale table
  // said out loud through the shared helper. The old inline handler fired the
  // nonce-bump refetch and forgot it: it claimed "Notice updated." over rows
  // the server had already moved past, and a failed refresh vanished with no
  // note at all. The trailing period is trimmed for the helper's sentence
  // ("Notice updated, but the view could not refresh…").
  const save = async (msg: string) => {
    setEditing(null);
    try {
      await notices.reloadAsync();
      toast.push('success', msg);
    } catch (e: unknown) {
      staleRefresh(toast, msg.replace(/\.$/, ''), e);
    }
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>Notices</h2>
        <button className="btn primary" onClick={() => setEditing('new')}>
          New notice
        </button>
      </div>
      <p className="dim">
        Announcements every user sees as dashboard banners: maintenance windows, incidents, model
        changes. Active until deleted or expired; at most {NOTICE_CAP} stay active — posting one
        more retires the oldest. On a hub these reach every spoke's users; on a spoke they are for
        this server's users only. Notices posted by a hub are managed at the hub and are not listed
        here.
      </p>

      <section className="panel">
        <NoticePanel state={notices} deleting={deleting} onEdit={setEditing} onDelete={remove} />
      </section>

      {editing && (
        <NoticeModal
          // Keyed on the target: a direct A→B switch (no null in between) must
          // remount with B's values, never reuse A's mounted form state — the
          // Users.tsx ResetPasswordModal rule (#50).
          key={editing === 'new' ? 'new' : editing.id}
          initial={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={save}
        />
      )}
    </div>
  );
}

/** The list panel with FLAT early returns (nested ternary chains are
 *  prohibited here): loading / failed-with-nothing / empty / table. The
 *  table branch is silent while a refetch is in flight (#115) and says so
 *  when one fails over retained rows (the #41 honesty rule). */
function NoticePanel({
  state,
  deleting,
  onEdit,
  onDelete,
}: {
  state: LoadState<Notice[]>;
  deleting: Record<number, boolean>;
  onEdit: (n: Notice) => void;
  onDelete: (n: Notice) => void;
}) {
  if (state.loading && !state.data) return <Loading />;
  if (!state.data || state.data.length === 0) {
    if (state.error) return <Banner>{state.error}</Banner>;
    return <Empty label="No active notices." />;
  }
  return (
    <>
      {/* An in-flight refetch says nothing (#115): the rows update in place.
          A failing one keeps the rows and says so — the banner naming the
          error is the single message. */}
      {state.error && (
        <Banner>Refresh failed — showing the last loaded values. {state.error}</Banner>
      )}
      <div className="table-scroll">
        <table>
          <caption className="visually-hidden">Active notices</caption>
          <thead>
            <tr>
              <th scope="col">Title</th>
              <th scope="col">Severity</th>
              <th scope="col">Created</th>
              <th scope="col">Expires</th>
              <th scope="col"><span className="visually-hidden">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {state.data.map((n) => (
              <tr key={n.id}>
                <td>{n.title}</td>
                <td>
                  <span className={SEVERITY_CLASS[n.severity]}>{n.severity}</span>
                </td>
                <td className="nowrap">{fmtDateTime(n.created_at)}</td>
                <td className="nowrap">
                  {n.expires_at ? fmtDateTime(n.expires_at) : <span className="dim">never</span>}
                </td>
                <td className="actions">
                  <button className="btn small" onClick={() => onEdit(n)}>
                    Edit
                  </button>
                  <ConfirmButton
                    identity={confirmKey('delete', deleting[n.id] ? 'busy' : undefined)}
                    label="Delete"
                    disabled={Boolean(deleting[n.id])}
                    onConfirm={() => onDelete(n)}
                  />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

function NoticeModal({
  initial,
  onClose,
  onSaved,
}: {
  initial: Notice | null;
  onClose: () => void;
  onSaved: (msg: string) => void;
}) {
  const [title, setTitle] = useState(initial?.title ?? '');
  const [body, setBody] = useState(initial?.body ?? '');
  const [severity, setSeverity] = useState<Notice['severity']>(initial?.severity ?? 'info');
  // The ORIGINAL pre-fill: submit's change test compares against this, so
  // an untouched field never re-sends the stored stamp truncated to the
  // minute (toLocalInput drops seconds — a silent ≤59 s shift, and <60 s
  // from expiry it truncates into the past → server 400).
  const expirySeed = toLocalInput(initial?.expires_at ?? null);
  const [expiry, setExpiry] = useState(expirySeed);
  // The ONLY way a stored expiry gets cleared: the explicit button below.
  // Field emptiness is never an intent to clear — an already-empty
  // datetime-local cannot fire change (an emptiness heuristic would
  // deadlock an unrelated title fix), and a partially-filled one reports
  // '' while still firing change (a stray keystroke would otherwise
  // silently delete the expiry). Both accidents are impossible this way.
  const [expiryRemoved, setExpiryRemoved] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const storedExpiry = initial?.expires_at ?? null;
  const unreadable = expiryUnreadable(storedExpiry);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    // datetime-local gives local wall-clock time; the API wants RFC3339.
    let iso: string | undefined;
    if (expiry) {
      const d = new Date(expiry);
      if (Number.isNaN(d.getTime())) {
        setError('Expiry is not a valid date.');
        return;
      }
      iso = d.toISOString();
    }
    setBusy(true);
    try {
      if (initial) {
        await api.patchNotice(initial.id, {
          title: title.trim(),
          body,
          severity,
          // undefined (field untouched or empty, no explicit remove) omits
          // the field: the stored expiry — readable or not — is left
          // exactly as stored, seconds included.
          expires_at: expirySubmitValue(iso, expiry !== expirySeed, expiryRemoved),
        });
        onSaved('Notice updated.');
        return;
      }
      const r = await api.createNotice({
        title: title.trim(),
        body,
        severity,
        expires_at: iso,
      });
      onSaved(
        r.retired
          ? `Notice posted — retired the oldest notice "${r.retired.title}" to stay under the ${NOTICE_CAP}-active cap.`
          : 'Notice posted.',
      );
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      // Not just the catch: the success path relied on the parent unmounting
      // via onSaved, and any caller that keeps the modal open (or an onSaved
      // that throws) would strand the form on "Saving…" with no recovery.
      setBusy(false);
    }
  };

  return (
    <Modal title={initial ? 'Edit notice' : 'New notice'} onClose={onClose} dismissable={!busy}>
      <form onSubmit={submit} className="form-stack">
        {error && <Banner>{error}</Banner>}
        <Field label="Title">
          <input
            className="input"
            value={title}
            maxLength={NOTICE_TITLE_MAX}
            placeholder="Maintenance window Friday"
            autoFocus
            onChange={(e) => setTitle(e.target.value)}
          />
        </Field>
        <Field label="Body (plain text, shown under the title)">
          <textarea
            className="input"
            value={body}
            maxLength={NOTICE_BODY_MAX}
            rows={4}
            onChange={(e) => setBody(e.target.value)}
          />
        </Field>
        <Field label="Severity">
          <select
            className="input"
            value={severity}
            onChange={(e) => setSeverity(e.target.value as Notice['severity'])}
          >
            <option value="info">info</option>
            <option value="warn">warn</option>
            <option value="error">error</option>
          </select>
        </Field>
        {/* Banner is a block div and Field renders a <label> — nesting one in
            the other is invalid HTML with double activation (the
            CheckboxField rule, #41), so these all sit as siblings ABOVE the
            Field, never inside its label. */}
        {unreadable && !expiryRemoved && (
          <Banner>
            The stored expiry "{storedExpiry}" is not a readable date, so the field cannot show
            it. It stays as stored unless you pick a new date or remove it.
          </Banner>
        )}
        {initial && storedExpiry !== null && !expiryRemoved && (
          <div>
            <button
              type="button"
              className="btn small"
              onClick={() => {
                setExpiryRemoved(true);
                // Clear the field too: with a READABLE stored expiry it is
                // pre-filled, and submit would compute iso from it and
                // re-send the date the banner just promised to remove.
                setExpiry('');
              }}
            >
              Remove stored expiry
            </button>
          </div>
        )}
        {expiryRemoved && (
          <Banner>
            The stored expiry will be removed when you save.{' '}
            <button type="button" className="btn small" onClick={() => setExpiryRemoved(false)}>
              Undo
            </button>
          </Banner>
        )}
        <Field label="Expires (pick a date to set or change — empty keeps the stored expiry)">
          <input
            className="input"
            type="datetime-local"
            value={expiry}
            onChange={(e) => {
              setExpiry(e.target.value);
              // Picking a date supersedes a pending remove.
              if (e.target.value) setExpiryRemoved(false);
            }}
          />
        </Field>
        <div className="form-actions">
          <button className="btn" type="button" disabled={busy} onClick={onClose}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy || !title.trim()}>
            {busy ? 'Saving…' : initial ? 'Save' : 'Post'}
          </button>
        </div>
      </form>
    </Modal>
  );
}
