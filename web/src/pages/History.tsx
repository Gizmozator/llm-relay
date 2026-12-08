// Per-request History page (ticket #27): every individual request the
// caller may see — user rows on /history, all rows on /admin/history —
// with filters, paging and a CSV export. Times render in the viewer's
// local clock (the wire carries UTC RFC3339; fmtDateTime parses and
// localizes, same pattern as the rest of the dashboard).
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { collectErrors, diffErrorFeed } from '../errorFeed';
import { api, downloadUsageRequestsCsv, errMsg } from '../api';
import type { AdminUser, UsageDetail, UsageRequestQuery, UsageRow } from '../api';
import { daysAgoISO, fmtDateTime, fmtInt, fmtMoney, inNewTokens } from '../format';
import { useLoad } from '../useLoad';
import { useSort } from '../useSort';
import type { SortColumn } from '../useSort';
import { debounce } from '../debounce';
import { clampPage, pageCount } from '../pagination';
import { dateRangeBanner, dateRangeProblem } from '../dateRange';
import {
  keyAfterUserChange,
  keyDropdownDisabled,
  keyFilterAfterOptions,
  keyFilterValue,
  keyOrigin,
} from './usageKey';
import { UserCell } from './usageCell';
import { loadKeyOptions } from './keyOptions';
import { useToast } from '../components/Toast';
import { Banner, Empty, Loading } from '../components/ui';
import { SortHeader } from '../components/SortHeader';

const PAGE_SIZE = 100;

// The sortable columns (#189). History is paged by the server (100 rows per
// page, newest first), so a sort reorders the rows ON SCREEN — the note under
// the panel head says so instead of letting "sorted by latency" read as
// "slowest request in the whole range". `ts` starts reversed so the untouched
// table keeps the newest-first order the server sends.
const HISTORY_COLUMNS: SortColumn<UsageRow>[] = [
  { key: 'ts', type: 'number', defaultDir: 'desc', value: (r) => Date.parse(r.ts) },
  { key: 'model', type: 'text', value: (r) => r.model_requested },
  { key: 'key', type: 'text', value: (r) => r.key_name },
  { key: 'in_new', type: 'number', value: (r) => inNewTokens(r) },
  { key: 'cached', type: 'number', value: (r) => r.cached_tokens },
  { key: 'cache_write', type: 'number', value: (r) => r.cache_write_tokens },
  { key: 'out', type: 'number', value: (r) => r.completion_tokens },
  { key: 'cost', type: 'number', value: (r) => r.cost_micro },
  { key: 'status', type: 'number', value: (r) => r.status_code },
  { key: 'latency', type: 'number', value: (r) => r.latency_ms },
];

// Module-level like the column list, so the sort hook's memo has stable inputs
// and re-sorts only when the page or the order actually changed.
const byRowId = (r: UsageRow): number => r.id;

/** Typing pause after which the free-text Session box commits its filter
 *  (same rule AdminAudit set in #41: one request per keystroke hammers the
 *  endpoint; the generation guard discards the losers but does not avoid
 *  sending them). */
const FILTER_DEBOUNCE_MS = 300;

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
  // Session box (#140): raw box text is input state; only the debounced
  // value enters the query, so typing a long opaque session id no longer
  // fires one paged request per keystroke (AdminAudit's pattern).
  const [sessionInput, setSessionInput] = useState('');
  const [sessionFilter, setSessionFilter] = useState('');
  const [page, setPage] = useState(1);
  const [exporting, setExporting] = useState(false);
  const [exportNote, setExportNote] = useState<string | null>(null);

  // A filter change resets paging in the SAME commit as the filter (#50 ocr,
  // matching Usage.tsx): an after-render effect let the first load fire with
  // the new filter and the OLD page — a throwaway request the generation guard
  // then discarded. React batches both setStates in one handler, so the loader
  // only ever sees a consistent (filter, page) pair. The export note goes too:
  // it would otherwise keep describing a query that was never re-run.
  const changeFilter = useCallback((apply: () => void) => {
    apply();
    setPage(1);
    setExportNote(null);
  }, []);

  // The Session box commits through a trailing debounce (#140); changeFilter
  // keeps the same-commit page reset (#50) on the debounced commit too.
  const commitSession = useMemo(
    () => debounce((v: string) => changeFilter(() => setSessionFilter(v)), FILTER_DEBOUNCE_MS),
    [changeFilter],
  );
  useEffect(
    () => () => {
      commitSession.cancel();
    },
    [commitSession],
  );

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
    const next = keyFilterAfterOptions(keyId, keys.data);
    if (next === keyId) return;
    // The filter changed under the user, so paging follows in the same commit.
    changeFilter(() => setKeyId(next));
  }, [keys.stale, keys.data, keyId, changeFilter]);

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
  // Every failing auxiliary feed is reported, not just the first of an ||
  // chain, and the seen-set syncs to the current list (#50 ocr) — the same
  // gate the Usage page uses; rule + tests live in ../errorFeed.
  const auxErrors = collectErrors(users.error, keys.error, modelSummary.error);
  const push = toast.push;
  const seen = useRef(new Set<string>());
  // Deps are the list itself, not a joined key (a message containing the
  // separator would alias two lists); the gate is idempotent.
  useEffect(() => {
    const next = diffErrorFeed(seen.current, auxErrors);
    seen.current = next.seen;
    for (const e of next.fresh) push('error', e);
  }, [auxErrors, push]);

  const totalPages = rows.data ? pageCount(rows.data.total, PAGE_SIZE) : 1;
  // The operator's order over the rows of THIS page (#189). The choice lives
  // in state, so a refetch of the same page re-sorts it instead of snapping
  // back to newest-first under the operator's hands.
  const sort = useSort(rows.data?.rows ?? [], 'ts', HISTORY_COLUMNS, byRowId);
  // Honest only while it is not the newest-first default the server sends:
  // then the client sort changed nothing visible and says nothing.
  const sortNote = sort.key !== 'ts' || sort.dir !== 'desc';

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

  const clearSessionFilter = sessionInput !== '';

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
          <input
            className="input"
            type="date"
            value={from}
            onChange={(e) => changeFilter(() => setFrom(e.target.value))}
          />
        </label>
        <label className="field">
          <span className="field-label">To</span>
          <input
            className="input"
            type="date"
            value={to}
            onChange={(e) => changeFilter(() => setTo(e.target.value))}
          />
        </label>
        {admin && (
          <label className="field">
            <span className="field-label">User</span>
            <select
              className="input"
              value={userId === '' ? '' : String(userId)}
              onChange={(e) => {
                const next = e.target.value === '' ? '' : Number(e.target.value);
                changeFilter(() => {
                  setUserId(next);
                  // Cascading (#44): the key list is the picked user's keys,
                  // so a user change resets the key pick.
                  setKeyId(keyAfterUserChange(next, userId, keyId));
                });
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
            onChange={(e) => changeFilter(() => setKeyId(e.target.value))}
          >
            <option value="">All keys</option>
            {/* Retained options keep rendering while a refresh is in flight
                (#115): they are still valid choices, and emptying them made
                the dropdown contents vanish for every poll window. Acting on
                them is what the stale flag guards — the select is disabled
                while stale (keyDropdownDisabled) and key_id only rides the
                query with the user it belongs to (keyFilterValue), so the
                submit-time validity the #41/#44 pins demand is unchanged. */}
            {(keys.data ?? []).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
                {k.revoked_at ? ' (revoked)' : ''}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="field-label">Model</span>
          <select
            className="input"
            value={modelFilter}
            onChange={(e) => changeFilter(() => setModelFilter(e.target.value))}
          >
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
            value={sessionInput}
            onChange={(e) => {
              setSessionInput(e.target.value);
              commitSession(e.target.value);
            }}
          />
        </label>
        {clearSessionFilter && (
          <button
            className="btn small"
            onClick={() => {
              // Cancel first: a pending debounced commit of the old text
              // would otherwise re-arm the filter right after the clear.
              commitSession.cancel();
              setSessionInput('');
              changeFilter(() => setSessionFilter(''));
            }}
            title="clear the session filter"
          >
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
        {sortNote && !!rows.data && rows.data.rows.length > 0 && (
          <p className="dim history-sort-note" role="status">
            Sorted on this page — the server pages newest-first, so this orders the rows shown,
            not every row in the range.
          </p>
        )}
        {rows.loading && !rows.data ? (
          <Loading />
        ) : rows.error && !rows.data ? (
          <Banner>{rows.error}</Banner>
        ) : !rows.data || rows.data.rows.length === 0 ? (
          <>
            {/* Retained ZERO rows are still retained data (#50 ocr): a failed
                refetch over an empty page must not read as an authoritative
                "no requests in this range". */}
            {rows.error && (
              <Banner>Refresh failed — this empty result may be stale. {rows.error}</Banner>
            )}
            <Empty label="No requests in this range." />
          </>
        ) : (
          <>
            {/* A failed refetch keeps the rows and says what happened (#50):
                the rows are the last known truth, not a fresh page. An
                in-flight refetch says nothing (#115): the rows update in
                place when the poll lands. */}
            {rows.error && (
              <Banner>Refresh failed — showing the last loaded rows. {rows.error}</Banner>
            )}
            <div className="table-scroll">
            <table>
              <caption className="visually-hidden">Request history</caption>
              <thead>
                <tr>
                  <SortHeader sort={sort} colKey="ts" label="Time" />
                  {admin && <th scope="col">User</th>}
                  <SortHeader sort={sort} colKey="key" label="Key" />
                  <SortHeader sort={sort} colKey="model" label="Model" />
                  <th scope="col">Endpoint</th>
                  <th scope="col">IP</th>
                  <th scope="col">Session</th>
                  <SortHeader sort={sort} colKey="in_new" label="In new" className="num" />
                  <SortHeader sort={sort} colKey="cached" label="Cached" className="num" />
                  <SortHeader sort={sort} colKey="cache_write" label="Cache write" className="num" />
                  <SortHeader sort={sort} colKey="out" label="Out" className="num" />
                  <SortHeader
                    sort={sort}
                    colKey="cost"
                    label={`Cost${modelSummary.error && !currency ? ' (unit unknown)' : ''}`}
                    className="num"
                    // The currency rides the model-summary feed, which can
                    // fail while the rows feed succeeds — then fmtMoney drops
                    // the unit and the column is unlabeled numbers; say why
                    // beside the header (#141).
                    title={modelSummary.error ? `Currency unknown — model summary failed: ${modelSummary.error}` : undefined}
                  />
                  <SortHeader sort={sort} colKey="status" label="Status" className="num" />
                  <SortHeader sort={sort} colKey="latency" label="Latency" className="num" />
                  <th scope="col">Flags</th>
                </tr>
              </thead>
              <tbody>
                {sort.rows.map((r) => (
                  <tr key={r.id}>
                    <td className="nowrap">{fmtDateTime(r.ts)}</td>
                    {admin && (
                      <td>
                        {/* Shared with Usage.tsx (UserCell): the server already
                            resolved the label — a local account is plain text,
                            a federation/peering identity gets the badge. Keyed
                            on user_id, never on the text. */}
                        <UserCell r={r} />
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
                          onClick={() => changeFilter(() => setSessionFilter(r.session_id ?? ''))}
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
