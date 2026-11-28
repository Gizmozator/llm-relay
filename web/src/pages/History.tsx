// Per-request History page (ticket #27): every individual request the
// caller may see — user rows on /history, all rows on /admin/history —
// with filters, paging and a CSV export. Times render in the viewer's
// local clock (the wire carries UTC RFC3339; fmtDateTime parses and
// localizes, same pattern as the rest of the dashboard).
import { useEffect, useMemo, useRef, useState } from 'react';
import { api, downloadUsageRequestsCsv, errMsg } from '../api';
import type { AdminUser, UsageDetail, UsageRequestQuery } from '../api';
import { daysAgoISO, fmtDateTime, fmtInt, fmtMoney, inNewTokens } from '../format';
import { useLoad } from '../useLoad';
import { clampPage, pageCount } from '../pagination';
import { dateRangeBanner, dateRangeProblem } from '../dateRange';
import {
  keyAfterUserChange,
  keyDropdownDisabled,
  keyFilterAfterOptions,
  keyFilterValue,
  keyOrigin,
} from './usageKey';
import { loadKeyOptions } from './keyOptions';
import { useToast } from '../components/Toast';
import { Banner, Empty, Loading } from '../components/ui';

const PAGE_SIZE = 100;

export default function HistoryPage({ admin }: { admin: boolean }) {
  const toast = useToast();
  const [from, setFrom] = useState(daysAgoISO(29));
  const [to, setTo] = useState(daysAgoISO(0));
  const [userId, setUserId] = useState<number | ''>('');
  // Key filter (#44): personal scope lists the caller's own keys; the admin
  // view cascades — options are the picked user's keys (GET /api/admin/keys)
  // and the dropdown stays disabled until a user is picked. This replaces
  // the old typed key-id box: the per-user endpoint made a real dropdown
  // possible on the admin view too.
  const [keyId, setKeyId] = useState('');
  const [modelFilter, setModelFilter] = useState('');
  const [sessionFilter, setSessionFilter] = useState('');
  const [page, setPage] = useState(1);
  const [exporting, setExporting] = useState(false);
  const [exportNote, setExportNote] = useState<string | null>(null);

  // Any filter change resets the page and drops an export note that would
  // otherwise keep describing a query that was never re-run.
  useEffect(() => {
    setPage(1);
    setExportNote(null);
  }, [from, to, userId, keyId, modelFilter, sessionFilter]);

  // ISO dates compare lexicographically; the shared rule (dateRange.ts)
  // rejects inverted ranges AND cleared bounds — an empty bound would drop
  // out of the query and the server's hidden last-30-days default would
  // replace what the filter bar shows (scan2 #50).
  const rangeProblem = dateRangeProblem(from, to);
  const rangeInvalid = rangeProblem !== null;

  // Viewer's minutes east of UTC (west-positive in JS), so the from/to day
  // bounds follow the viewer's clock like the Usage page does.
  const tzOffset = -new Date().getTimezoneOffset();

  const users = useLoad(
    () => (admin ? api.users().then((r) => r.users) : Promise.resolve([] as AdminUser[])),
    [admin],
  );
  // Key options (#44): personal scope = the caller's own keys; admin scope =
  // the picked user's keys (cascading), empty until a user is picked. While a
  // (re)load is in flight the previous list is stale — hidden and inert, and a
  // selection the fresh list no longer contains resets (ocr #44 round).
  const keys = useLoad(() => loadKeyOptions(admin, userId), [admin, userId]);

  useEffect(() => {
    if (keys.stale) return;
    setKeyId((cur) => keyFilterAfterOptions(cur, keys.data));
  }, [keys.stale, keys.data]);

  // (the query object moved into the useMemo below with #41; the old typed
  // key-id box and its commit helper are gone — see the Key dropdown.)

  // Model dropdown: exactly the models used in range (fetched WITHOUT the
  // model filter so the list stays switchable, same as the Usage page — but
  // WITH the key filter, ocr #44 round: models the selected key never used
  // would only yield an empty feed). The same response carries the
  // configured currency for the Cost column.
  const modelSummary = useLoad(
    () =>
      rangeInvalid
        ? Promise.resolve(null)
        : api.usageSummary(admin, {
            from,
            to,
            user_id: admin && userId !== '' ? userId : undefined,
            key_id: keyFilterValue(admin, userId, keyId),
            tz_offset: tzOffset,
            group_by: 'model',
          }),
    [admin, from, to, userId, keyId, tzOffset, rangeInvalid],
  );
  const modelChoices = useMemo(() => {
    const list = (modelSummary.data?.groups ?? []).map((g) => g.key);
    if (modelFilter && !list.includes(modelFilter)) return [modelFilter, ...list];
    return list;
  }, [modelSummary.data, modelFilter]);

  // The request query is memoised on the primitives it is built from —
  // tzOffset included (#41: an eslint-disable had been hiding its absence
  // from the loader deps, so a DST/midnight offset change kept serving
  // windows cut at the old offset). The memo gives the loader a dep that
  // IS the query, so no disable comment is needed.
  const query = useMemo<UsageRequestQuery>(
    () => ({
      from,
      to,
      user_id: admin && userId !== '' ? userId : undefined,
      key_id: keyFilterValue(admin, userId, keyId),
      model: modelFilter || undefined,
      session: sessionFilter || undefined,
      tz_offset: tzOffset,
    }),
    [from, to, admin, userId, keyId, modelFilter, sessionFilter, tzOffset],
  );
  // The query as of the latest render, so an async export can tell whether
  // the filters moved underneath it (#50).
  const queryRef = useRef(query);
  useEffect(() => {
    queryRef.current = query;
  });

  const rows = useLoad(
    () =>
      rangeInvalid
        ? Promise.resolve(null as UsageDetail | null)
        : api.usageRequests(admin, { ...query, page, page_size: PAGE_SIZE }),
    [admin, query, page, rangeInvalid],
  );

  const currency = modelSummary.data?.currency ?? '';
  // Auxiliary loads (users/keys/model list) failing must not hide behind a
  // successful row feed — mirror the Usage page: toast each distinct error
  // once (seen-set); the row feed keeps its own inline banner in the panel.
  const auxError = users.error || keys.error || modelSummary.error;
  const push = toast.push;
  const seen = useRef(new Set<string>());
  useEffect(() => {
    if (!auxError) {
      // Recovered: forget what was reported, or the same failure coming
      // back later would be muted forever (Usage.tsx already did this) (#50).
      seen.current.clear();
      return;
    }
    if (seen.current.has(auxError)) return;
    seen.current.add(auxError);
    push('error', auxError);
  }, [auxError, push]);

  const totalPages = rows.data ? pageCount(rows.data.total, PAGE_SIZE) : 1;
  // Shared clamp rule (../pagination, #41 ocr round): no per-page drift.
  useEffect(() => {
    if (!rows.data) return;
    const clamped = clampPage(page, rows.data.total, PAGE_SIZE);
    if (clamped !== page) setPage(clamped);
  }, [rows.data, page]);

  async function onExport() {
    if (exporting || rangeInvalid) return;
    setExporting(true);
    setExportNote(null);
    // The query this export answers. If the filters move while the file is
    // being fetched, a note about the old query would describe a search the
    // filter bar no longer shows — the file is still correct, the note is
    // not, so it is dropped (#50).
    const askedFor = JSON.stringify(query);
    try {
      const r = await downloadUsageRequestsCsv(admin, query);
      if (JSON.stringify(queryRef.current) !== askedFor) return;
      if (r.incomplete) {
        setExportNote(
          'Export incomplete — the file stopped early; its last line says why. Try again or narrow the filters.',
        );
      } else if (r.truncated) {
        // No cap number here on purpose: the note line inside the file
        // carries the real cap; the UI must not keep a second copy.
        setExportNote(
          `Export truncated — only the newest rows were written (${fmtInt(r.total)} matched the filters); narrow the filters to export the rest.`,
        );
      } else {
        toast.push('success', `Export started — ${fmtInt(r.total)} rows matched the filters.`);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setExporting(false);
    }
  }

  const clearSessionFilter = sessionFilter !== '';

  return (
    <div className="page">
      <div className="page-head">
        <h2>{admin ? 'Request history — all users' : 'My request history'}</h2>
        <button className="btn" disabled={exporting || rangeInvalid} onClick={onExport}>
          {exporting ? 'Exporting…' : 'Export CSV'}
        </button>
      </div>

      <p className="dim">
        Every individual request, newest first. History lives in the same table as the usage
        aggregates, so it follows the usage retention window: rows the retention pass has already
        purged are gone from this list too.
      </p>

      <div className="filter-bar">
        <label className="field">
          <span className="field-label">From</span>
          <input className="input" type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
        </label>
        <label className="field">
          <span className="field-label">To</span>
          <input className="input" type="date" value={to} onChange={(e) => setTo(e.target.value)} />
        </label>
        {admin && (
          <label className="field">
            <span className="field-label">User</span>
            <select
              className="input"
              value={userId === '' ? '' : String(userId)}
              onChange={(e) => {
                const next = e.target.value === '' ? '' : Number(e.target.value);
                setUserId(next);
                // Cascading (#44): the key list is the picked user's keys,
                // so a user change resets the key pick.
                setKeyId(keyAfterUserChange(next, userId, keyId));
              }}
            >
              <option value="">All users</option>
              {(users.data ?? []).map((u) => (
                <option key={u.id} value={u.id}>
                  {u.username}
                  {u.disabled ? ' (disabled)' : ''}
                </option>
              ))}
            </select>
          </label>
        )}
        <label
          className="field"
          // Hint on the (non-disabled) wrapper: a disabled select gets no
          // pointer events, so a title on it would never show (ocr #44).
          title={admin && userId === '' ? 'Pick a user first' : undefined}
        >
          <span className="field-label">Key</span>
          <select
            className="input"
            value={keyId}
            disabled={keyDropdownDisabled(admin, userId, keys.stale)}
            onChange={(e) => setKeyId(e.target.value)}
          >
            <option value="">All keys</option>
            {(keys.stale ? [] : (keys.data ?? [])).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
                {k.revoked_at ? ' (revoked)' : ''}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="field-label">Model</span>
          <select className="input" value={modelFilter} onChange={(e) => setModelFilter(e.target.value)}>
            <option value="">All models</option>
            {modelChoices.map((m) => (
              <option key={m} value={m}>
                {m}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="field-label">Session</span>
          <input
            className="input"
            placeholder="exact session id"
            value={sessionFilter}
            onChange={(e) => setSessionFilter(e.target.value)}
          />
        </label>
        {clearSessionFilter && (
          <button className="btn small" onClick={() => setSessionFilter('')} title="clear the session filter">
            Clear session
          </button>
        )}
      </div>

      {rangeProblem && <Banner>{dateRangeBanner(rangeProblem)}</Banner>}
      {exportNote && <Banner kind="info">{exportNote}</Banner>}

      {/* While the range is blocked no query runs, so the panel is hidden
          rather than showing "No requests in this range." — copy that
          claims a query measured an absence it never measured (scan2 ocr
          round). The banner above says what to fix. */}
      {!rangeInvalid && (
      <section className="panel">
        <div className="panel-head">
          <h3>Requests</h3>
          {rows.data && (
            <div className="pager">
              <button
                className="btn small"
                disabled={page <= 1}
                onClick={() => setPage((p) => Math.max(1, p - 1))}
              >
                ← Prev
              </button>
              <span className="pager-info">
                {page} / {totalPages} · {fmtInt(rows.data.total)} rows
              </span>
              <button
                className="btn small"
                disabled={page >= totalPages}
                onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
              >
                Next →
              </button>
            </div>
          )}
        </div>
        {rows.loading && !rows.data ? (
          <Loading />
        ) : rows.error && !rows.data ? (
          <Banner>{rows.error}</Banner>
        ) : !rows.data || rows.data.rows.length === 0 ? (
          <Empty label="No requests in this range." />
        ) : (
          <>
            {/* A failed refetch keeps the rows and says what happened, and an
                in-flight refetch marks them as not-current (#50): the rows
                are the last known truth, not a fresh page. */}
            {rows.error && (
              <Banner>Refresh failed — showing the last loaded rows. {rows.error}</Banner>
            )}
            {rows.stale && !rows.error && <p className="dim">Refreshing…</p>}
            <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>Time</th>
                  {admin && <th>User</th>}
                  <th>Key</th>
                  <th>Model</th>
                  <th>Endpoint</th>
                  <th>IP</th>
                  <th>Session</th>
                  <th className="num">In new</th>
                  <th className="num">Cached</th>
                  <th className="num">Cache write</th>
                  <th className="num">Out</th>
                  <th className="num">Cost</th>
                  <th className="num">Status</th>
                  <th className="num">Latency</th>
                  <th>Flags</th>
                </tr>
              </thead>
              <tbody>
                {rows.data.rows.map((r) => (
                  <tr key={r.id}>
                    <td className="nowrap">{fmtDateTime(r.ts)}</td>
                    {admin && (
                      <td>
                        {r.username || (
                          // Same badge as Usage.tsx renders (fed_peer suffix
                          // included). A shared row renderer between the two
                          // pages is the right seam, but out of scope here.
                          <span className="badge fed" title="Served to a hub user — this box’s own federation row">
                            federation{r.fed_peer ? ` · ${r.fed_peer}` : ''}
                          </span>
                        )}
                      </td>
                    )}
                    <td>
                      {r.key_name ||
                        (keyOrigin(r) === 'deleted' ? (
                          <span className="dim">deleted key</span>
                        ) : (
                          <span className="badge fed" title="Served through the federation — this row carries the synthetic federation key, not a deleted one">
                            federation{r.fed_peer ? ` · ${r.fed_peer}` : ''}
                          </span>
                        ))}
                    </td>
                    <td className="mono">
                      {r.model_requested}
                      {admin && r.model_upstream && r.model_upstream !== r.model_requested && (
                        <div className="dim" title="upstream model id the engine served">
                          {r.model_upstream}
                        </div>
                      )}
                    </td>
                    <td>{r.endpoint}</td>
                    <td className="mono">{r.client_ip}</td>
                    <td className="mono dim" title={r.session_id ?? undefined}>
                      {r.session_id ? (
                        <button
                          className="link-btn"
                          title={`${r.session_id} — click to filter by this session`}
                          onClick={() => setSessionFilter(r.session_id ?? '')}
                        >
                          {r.session_id.slice(0, 8)}
                        </button>
                      ) : (
                        '—'
                      )}
                    </td>
                    <td className="num">{fmtInt(inNewTokens(r))}</td>
                    <td className="num">{fmtInt(r.cached_tokens)}</td>
                    <td className="num">{fmtInt(r.cache_write_tokens)}</td>
                    <td className="num">{fmtInt(r.completion_tokens)}</td>
                    <td className="num money">{fmtMoney(r.cost_micro, currency)}</td>
                    <td className={`num ${r.status_code >= 400 ? 'text-red' : ''}`}>{r.status_code}</td>
                    <td className="num">{fmtInt(r.latency_ms)} ms</td>
                    <td className="flags">
                      {r.streamed && <span className="tag">stream</span>}
                      {r.usage_estimated && <span className="tag warn" title="Usage estimated, not reported by upstream">est.</span>}
                      {r.error && (
                        <span className="tag err" title={r.error}>
                          error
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
      </section>
      )}
    </div>
  );
}
