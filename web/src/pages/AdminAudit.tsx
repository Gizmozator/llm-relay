import { useEffect, useMemo, useState } from 'react';
import { api } from '../api';
import type { AuditEntry } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { debounce } from '../debounce';
import { clampPage, pageCount } from '../pagination';
import { Banner, Empty, Loading, StaleNote } from '../components/ui';

const PAGE_SIZE = 50;

// Text filters fire on a typing pause, not per keystroke (ticket #41):
// every keystroke used to be a server query.
const FILTER_DEBOUNCE_MS = 300;

// Category filters mirror the action prefixes the server writes
// (plan 2026-11-25-audit-log-v1): "<category>.<verb>".
const CATEGORIES = [
  { value: '', label: 'Everything' },
  { value: 'user', label: 'User accounts' },
  { value: 'settings', label: 'Settings' },
  { value: 'federation', label: 'Federation config' },
  { value: 'backend', label: 'Backends' },
  { value: 'model', label: 'Models' },
  { value: 'group', label: 'Model groups' },
  { value: 'peer', label: 'Peer servers' },
  { value: 'tls', label: 'TLS certificate' },
  { value: 'fed', label: 'Federation channels' },
  { value: 'remote', label: 'Remote backends' },
];

/**
 * The audit log: who changed what, when. Append-only by design — the API
 * has no modify or delete route, and the actor is a username snapshot, so
 * a later rename or account deletion cannot rewrite history. Newest first,
 * paged, filterable by category / actor / free text.
 */
export default function AdminAuditPage() {
  const [category, setCategory] = useState('');
  // Raw box text is input state; only the debounced value enters the query
  // (ticket #41: one request per keystroke was hammering the endpoint).
  const [actorInput, setActorInput] = useState('');
  const [actor, setActor] = useState('');
  const [qInput, setQInput] = useState('');
  const [q, setQ] = useState('');
  const [page, setPage] = useState(1);

  // A filter change resets to the first page in the SAME batched update
  // (ticket #41): the old setPage(1) effect ran after the render, so a
  // filter change at page>1 first fired one throwaway request for the new
  // filter at the old page.
  const commitActor = useMemo(
    () => debounce((v: string) => { setActor(v); setPage(1); }, FILTER_DEBOUNCE_MS),
    [],
  );
  const commitQ = useMemo(
    () => debounce((v: string) => { setQ(v); setPage(1); }, FILTER_DEBOUNCE_MS),
    [],
  );
  useEffect(
    () => () => {
      commitActor.cancel();
      commitQ.cancel();
    },
    [commitActor, commitQ],
  );

  const data = useLoad(
    () =>
      api.audit({
        category: category || undefined,
        actor: actor.trim() || undefined,
        q: q.trim() || undefined,
        page,
        page_size: PAGE_SIZE,
      }),
    [category, actor, q, page],
  );
  const totalPages = data.data ? pageCount(data.data.total, PAGE_SIZE) : 1;
  // Data-driven clamp: a page beyond the (possibly shrunk) result set snaps
  // back into range; the pure rule lives in pagination.ts (#41).
  useEffect(() => {
    if (!data.data) return;
    const clamped = clampPage(page, data.data.total, PAGE_SIZE);
    if (clamped !== page) setPage(clamped);
  }, [data.data, page]);

  // One copy of the failed-refresh banner, rendered in both the empty and
  // the table branch — a wording change must not fix one and miss the
  // other (scan2 ocr round).
  const refreshFailed = data.error ? (
    <Banner>Refresh failed — showing the last loaded page. {data.error}</Banner>
  ) : null;
  // The in-flight blink is gone (#115 — it jumped the table down for a
  // blink every 10 s and hid exactly when the refresh failed). The honesty
  // is now the persistent shared note: retained rows + a failing refresh
  // say so once and stay until recovery. One copy, rendered in both the
  // empty and the table branch like the banner above it.
  const staleNote = <StaleNote stale={data.stale} error={data.error} />;

  return (
    <div className="page">
      <div className="page-head">
        <h2>Audit log</h2>
        <button className="btn small" onClick={() => data.reload()}>
          Refresh
        </button>
      </div>

      <section className="panel">
        <div className="form-row">
          <select
            className="input"
            value={category}
            onChange={(e) => {
              // Batched with the filter change: one render, one request (#41).
              setCategory(e.target.value);
              setPage(1);
            }}
            aria-label="Category"
          >
            {CATEGORIES.map((c) => (
              <option key={c.value} value={c.value}>
                {c.label}
              </option>
            ))}
          </select>
          <input
            className="input"
            placeholder="Actor (username)"
            value={actorInput}
            onChange={(e) => {
              setActorInput(e.target.value);
              commitActor(e.target.value);
            }}
          />
          <input
            className="input"
            placeholder="Search target / detail…"
            value={qInput}
            onChange={(e) => {
              setQInput(e.target.value);
              commitQ(e.target.value);
            }}
          />
        </div>

        {data.loading && !data.data ? (
          <Loading />
        ) : data.error && !data.data ? (
          <Banner>{data.error}</Banner>
        ) : !data.data || data.data.entries.length === 0 ? (
          <>
            {/* A failed refresh that kept an empty last page must not read as
                "Nothing matches" while the endpoint is down (scan2 #37): the
                error banner lives here too, not only in the table branch. */}
            {refreshFailed}
            {staleNote}
            <Empty label="Nothing matches — the log only grows; every account, settings, backend, model or connection change lands here." />
          </>
        ) : (
          <>
            {refreshFailed}
            {staleNote}
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Time</th>
                    <th>Actor</th>
                    <th>Action</th>
                    <th>Target</th>
                    <th>Detail</th>
                  </tr>
                </thead>
                <tbody>
                  {data.data.entries.map((e: AuditEntry) => (
                    <tr key={e.id}>
                      <td className="nowrap">{fmtDateTime(e.ts)}</td>
                      <td>{e.actor}</td>
                      <td className="mono">{e.action}</td>
                      <td>{e.target}</td>
                      <td className="dim">{e.detail}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="pager">
              <button className="btn small" disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>
                ← Prev
              </button>
              <span className="pager-info">
                page {data.data.page} / {totalPages} · {data.data.total} entries
              </span>
              <button
                className="btn small"
                disabled={page >= totalPages}
                onClick={() => setPage((p) => p + 1)}
              >
                Next →
              </button>
            </div>
          </>
        )}
        <p className="dim">
          Append-only: entries are never edited or removed, and the actor name is a snapshot taken
          at the time of the act — renaming or deleting an account cannot rewrite history.
        </p>
      </section>
    </div>
  );
}
