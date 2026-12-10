import { useEffect, useRef, useState } from 'react';
import { api } from '../api';
import type { AuditEntry } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import { debounce } from '../debounce';
import type { Debounced } from '../debounce';
import { clampPage, pageCount } from '../pagination';
import { Banner, Empty, Loading } from '../components/ui';

const PAGE_SIZE = 50;

// Text filters fire on a typing pause, not per keystroke (ticket #41):
// every keystroke used to be a server query.
const FILTER_DEBOUNCE_MS = 300;

// Category filters mirror the action prefixes the server writes
// (plan 2026-11-25-audit-log-v1): "<category>.<verb>". The list must stay
// EQUAL to the server's emit-site family census (#262): every family gets
// its FULL token — "peer" cannot stand in for "peering", because the
// server's category filter matches exact-or-"<category>." boundary and
// never a truncated prefix. auditCatalog262.test.ts re-derives the census
// from the Go writers and reddens on drift.
const CATEGORIES = [
  { value: '', label: 'Everything' },
  { value: 'user', label: 'User accounts' },
  { value: 'settings', label: 'Settings' },
  { value: 'federation', label: 'Federation config' },
  { value: 'backend', label: 'Backends' },
  { value: 'model', label: 'Models' },
  { value: 'group', label: 'Model groups' },
  { value: 'peer', label: 'Peer servers' },
  { value: 'peering', label: 'Peering links' },
  { value: 'tls', label: 'TLS certificate' },
  { value: 'fed', label: 'Federation channels' },
  { value: 'hubconn', label: 'Hub connections' },
  { value: 'remote', label: 'Remote backends' },
  { value: 'invite', label: 'Invites' },
  { value: 'notice', label: 'Notices' },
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
  //
  // The instances live in refs, not useMemo (#141): React may drop memoized
  // values, and a dropped instance silently loses the pending timer — a ref
  // holding the instance is the stable-callback idiom. Each commit also
  // remembers the last value it committed: a commit whose value equals the
  // current filter (type "ab", backspace back to "") must not snap the view
  // to page 1 and discard a Next/Prev click that raced the timer.
  const actorCommitted = useRef('');
  const qCommitted = useRef('');
  const commitActorRef = useRef<Debounced<[string]> | null>(null);
  const commitQRef = useRef<Debounced<[string]> | null>(null);
  if (commitActorRef.current === null) {
    commitActorRef.current = debounce((v: string) => {
      if (v === actorCommitted.current) return;
      actorCommitted.current = v;
      setActor(v);
      setPage(1);
    }, FILTER_DEBOUNCE_MS);
  }
  if (commitQRef.current === null) {
    commitQRef.current = debounce((v: string) => {
      if (v === qCommitted.current) return;
      qCommitted.current = v;
      setQ(v);
      setPage(1);
    }, FILTER_DEBOUNCE_MS);
  }
  const commitActor = commitActorRef.current;
  const commitQ = commitQRef.current;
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
  // other (scan2 ocr round). It is also the page's ONLY failure message:
  // the in-flight blink line is gone (#115) and a shared note on top of
  // this banner would double-message the same condition (#115 ocr round).
  const refreshFailed = data.error ? (
    <Banner>Refresh failed — showing the last loaded page. {data.error}</Banner>
  ) : null;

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
            // Placeholder is not a reliable accessible name (it vanishes on
            // input) — the select next door already has an aria-label (#141).
            aria-label="Actor (username)"
            value={actorInput}
            onChange={(e) => {
              setActorInput(e.target.value);
              commitActor(e.target.value);
            }}
          />
          <input
            className="input"
            placeholder="Search target / detail…"
            aria-label="Search target or detail"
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
            <Empty label="Nothing matches — the log only grows; every account, settings, backend, model or connection change lands here." />
          </>
        ) : (
          <>
            {refreshFailed}
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Audit log entries</caption>
                <thead>
                  <tr>
                    <th scope="col">Time</th>
                    <th scope="col">Actor</th>
                    <th scope="col">Action</th>
                    <th scope="col">Target</th>
                    <th scope="col">Detail</th>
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
