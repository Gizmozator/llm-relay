import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, NOTICE_CAP } from '../api';
import type { Notice } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { useToast } from '../components/Toast';
import { Banner, ConfirmButton, Empty, Field, Loading, Modal } from '../components/ui';

const SEVERITY_CLASS: Record<Notice['severity'], string> = {
  info: 'badge',
  warn: 'badge warn',
  error: 'badge err',
};

/** datetime-local wants local wall-clock "YYYY-MM-DDTHH:mm"; RFC3339 UTC
 *  → that, or "" for unset. */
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
      toast.push('success', 'Notice deleted.');
      notices.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setDeleting((d) => {
        const { [n.id]: _drop, ...rest } = d;
        return rest;
      });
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
        {notices.loading && !notices.data ? (
          <Loading />
        ) : !notices.data || notices.data.length === 0 ? (
          notices.error ? (
            <Banner>{notices.error}</Banner>
          ) : (
            <Empty label="No active notices." />
          )
        ) : (
          <>
            {notices.error && (
              <Banner>Refresh failed — showing the last loaded values. {notices.error}</Banner>
            )}
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Title</th>
                    <th>Severity</th>
                    <th>Created</th>
                    <th>Expires</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {notices.data.map((n) => (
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
                        <button className="btn small" onClick={() => setEditing(n)}>
                          Edit
                        </button>
                        <ConfirmButton
                          label="Delete"
                          disabled={Boolean(deleting[n.id])}
                          onConfirm={() => remove(n)}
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

      {editing && (
        <NoticeModal
          initial={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={(msg) => {
            setEditing(null);
            toast.push('success', msg);
            notices.reload();
          }}
        />
      )}
    </div>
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
  const [expiry, setExpiry] = useState(toLocalInput(initial?.expires_at ?? null));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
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
      if (initial) {
        await api.patchNotice(initial.id, {
          title: title.trim(),
          body,
          severity,
          expires_at: iso ?? null,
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
            maxLength={200}
            placeholder="Maintenance window Friday"
            autoFocus
            onChange={(e) => setTitle(e.target.value)}
          />
        </Field>
        <Field label="Body (plain text, shown under the title)">
          <textarea
            className="input"
            value={body}
            maxLength={4000}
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
        <Field label="Expires (optional — empty = stays until deleted)">
          <input
            className="input"
            type="datetime-local"
            value={expiry}
            onChange={(e) => setExpiry(e.target.value)}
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
