import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { collectErrors, diffErrorFeed } from '../errorFeed';
import { api } from '../api';
import type { AdminUser, GroupBy, UsageDetail, UsageSummary } from '../api';
import { daysAgoISO, fmtDateTime, fmtInt, fmtMoney, inNewTokens } from '../format';
import { formatMetricValue, USAGE_METRICS } from '../metrics';
import type { Metric } from '../metrics';
import { useLoad } from '../useLoad';
import { clampPage, pageCount } from '../pagination';
import { dateRangeBanner, dateRangeProblem } from '../dateRange';
import { ANCHOR_NOTE, localDayWindowLabel } from '../windowlabel';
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
import { Banner, Card, Empty, Loading } from '../components/ui';
import LineChart from '../components/LineChart';

// Literal-preserving (#218): the annotation this list used to carry widened
// every value to `GroupBy`, which made the exhaustiveness check below
// vacuous — the compiler could no longer tell WHICH dimensions the list
// actually names. `satisfies` keeps the element contract (and the dropdown's
// typing) while the literal union survives for the check.
const GROUP_OPTIONS = [
  { value: 'day', label: 'Day' },
  { value: 'user', label: 'User' },
  { value: 'key', label: 'Key' },
  { value: 'model', label: 'Model' },
  { value: 'ip', label: 'Client IP' },
  { value: 'endpoint', label: 'Endpoint' },
  { value: 'session', label: 'Session' },
] as const satisfies readonly { value: GroupBy; label: string }[];

type GroupOptionValue = (typeof GROUP_OPTIONS)[number]['value'];

// Compile-time exhaustiveness (#218): GROUP_OPTIONS must name EVERY member
// of GroupBy. Add a dimension without an option here and the assignment
// stops compiling — instead of the breakdown header rendering the raw
// lowercase token the dropdown never offered. tsc IS this pin: the gate's
// `npx tsc --noEmit` is what fails. The runtime `?? g` in groupLabel stays
// as the belt. The `void` beneath is what keeps noUnusedLocals from
// rejecting the check for being unread — it is read by nothing at runtime
// on purpose.
const GROUP_OPTIONS_ARE_EXHAUSTIVE: Exclude<GroupBy, GroupOptionValue> extends never
  ? true
  : { ERROR: 'GROUP_OPTIONS is missing GroupBy members — add the dimension above' } = true;
void GROUP_OPTIONS_ARE_EXHAUSTIVE;

// The one label lookup for a grouping (#212): the breakdown table's first
// column header and the caption's `breakdownBy` read it, and its labels COME
// FROM the dropdown options — GROUP_OPTIONS is the source, not a reader of
// the lookup. A new dimension is one edit to GROUP_OPTIONS (pinned
// exhaustive above), not a second hand-maintained switch that can silently
// disagree with the first.
const groupLabel = (g: GroupBy): string => GROUP_OPTIONS.find((o) => o.value === g)?.label ?? g;

// The breakdown panel's render decision as ONE pure function (#247), so the
// ladder is testable without a DOM and the two defects this panel carried
// cannot come back quietly:
//   (a) useLoad keeps `data` across a dep change (its documented contract
//       since #41), so a grouping switch briefly holds the PREVIOUS
//       dimension's buckets while the refetch runs — and the heading and
//       column header flip with `groupBy` the instant the select moves.
//       Rendering whatever payload happens to exist under whichever label
//       is current mislabels the rows (usernames under a "by key" heading).
//   (b) the error arm had no `!data` guard (the detail panel's does), so a
//       failed REFETCH replaced a fully-populated table with a bare banner
//       — against the #50-ocr policy this same file documents for the
//       detail panel: "a failed refetch keeps the rows and says what
//       happened".
// `staleDimension` arrives precomputed because WHICH payload feeds the table
// is component knowledge (the day arm reads daySummary, whose deps never
// carry groupBy — a switch cannot stale its labels); the verdict itself is
// pure. There is no `loading` input on purpose: it adds no decision the
// hasData/error/stale triple does not already make — with nothing on screen
// there is no honest row to show, which IS the loading state (#115: an
// in-flight refetch OVER retained same-dimension data stays silent).
type BreakdownView = 'loading' | 'error' | 'empty' | 'rows';

interface BreakdownFeed {
  /** The selected feed's failure — day arm: daySummary.error, otherwise
   *  groupSummary.error — null while healthy. */
  error: string | null;
  /** A payload exists for the dimension the heading names. */
  hasData: boolean;
  /** Buckets that payload would put in the table. */
  rowCount: number;
  /** The retained payload arrived under a DIFFERENT grouping. */
  staleDimension: boolean;
}

function breakdownView(feed: BreakdownFeed): BreakdownView {
  const trust = feed.hasData && !feed.staleDimension;
  // Nothing trustworthy on screen: a failure says so (bare banner), any
  // other emptiness is the load state — never another dimension's rows.
  if (feed.error && !trust) return 'error';
  if (!trust) return 'loading';
  // Trustworthy payload: it is KEPT across a failed refetch, and the
  // component says so beside it (#50-ocr, mirrored from the detail panel);
  // zero rows stay zero.
  if (feed.rowCount === 0) return 'empty';
  return 'rows';
}

const PAGE_SIZE = 25;

export default function UsagePage({ admin }: { admin: boolean }) {
  const toast = useToast();
  const [from, setFrom] = useState(daysAgoISO(29));
  const [to, setTo] = useState(daysAgoISO(0));
  const [groupBy, setGroupBy] = useState<GroupBy>(admin ? 'user' : 'day');
  const [userId, setUserId] = useState<number | ''>('');
  const [modelFilter, setModelFilter] = useState('');
  // Key filter (#44): '' = all keys. Personal scope lists the caller's own
  // keys; the admin view cascades — options are the picked user's keys and
  // the dropdown stays disabled until a user is picked (see usageKey.ts).
  const [keyFilter, setKeyFilter] = useState('');
  const [page, setPage] = useState(1);
  // By-day chart series; Cost first in USAGE_METRICS is the default.
  const [metric, setMetric] = useState<Metric>(USAGE_METRICS[0]);

  // A filter change resets paging in the SAME commit as the filter (#50).
  // The old after-render effect let the first load fire with the new filter
  // and the OLD page — a throwaway request the generation guard then
  // discarded. React batches both setStates in one handler, so the loaders
  // only ever see a consistent (filter, page) pair. groupBy is deliberately
  // not a filter here: it re-groups the breakdown, not the paged table.
  const changeFilter = useCallback((apply: () => void) => {
    apply();
    setPage(1);
  }, []);

  // ISO dates compare lexicographically; the shared rule (dateRange.ts)
  // rejects inverted ranges AND cleared bounds — an empty bound would drop
  // out of the query, the server would default each side independently, and
  // a hidden last-30-days window (or a raw 400) would replace what the
  // filter bar shows (scan2 #71).
  const rangeProblem = dateRangeProblem(from, to);
  const rangeInvalid = rangeProblem !== null;

  const users = useLoad(
    () => (admin ? api.users().then((r) => r.users) : Promise.resolve([] as AdminUser[])),
    [admin],
  );

  // Key dropdown options (#44): own keys on the personal page, the picked
  // user's keys on the admin view (cascading, empty until a user is picked).
  // While a (re)load is in flight the previous list is stale: the dropdown
  // hides it and goes inert, and a selection the fresh list no longer
  // contains resets (ocr round — a stale pick would filter on a key the
  // new user does not own → silent zero rows).
  const keyOptions = useLoad(() => loadKeyOptions(admin, userId), [admin, userId]);

  useEffect(() => {
    if (keyOptions.stale) return;
    const next = keyFilterAfterOptions(keyFilter, keyOptions.data);
    if (next === keyFilter) return;
    // The filter changed under the user, so paging must follow it in the same
    // commit — the same rule as the manual filter changes above (#50).
    changeFilter(() => setKeyFilter(next));
  }, [keyOptions.stale, keyOptions.data, keyFilter, changeFilter]);

  // Viewer's minutes east of UTC (JS getTimezoneOffset is west-positive).
  // Sent on every request the page makes so all of them share one window:
  // day buckets split at the viewer's local midnight and the from/to bounds
  // are their local dates, so cards, chart, breakdown and detail agree.
  const tzOffset = -new Date().getTimezoneOffset();

  const baseQuery = {
    from,
    to,
    user_id: userId === '' ? undefined : userId,
    key_id: keyFilterValue(admin, userId, keyFilter),
    model: modelFilter || undefined,
    tz_offset: tzOffset,
  };

  // Dropdown options: exactly the models used in range. Always fetched WITHOUT
  // the model filter so the list stays switchable while a model is selected —
  // but WITH the key filter (ocr #44 round): listing models the selected key
  // never used would offer picks that yield an empty breakdown with no
  // explanation. A model selected under a different key stays in the list via
  // modelChoices' prepend below, so switchability is kept either way.
  const modelOptions = useLoad(
    () =>
      rangeInvalid
        ? Promise.resolve([] as string[])
        : api
            .usageSummary(admin, {
              // Same fields the rest of the page sends (#50) — hand-copying
              // them here was a drift waiting to happen; `model` is dropped
              // on purpose so the list stays switchable.
              ...baseQuery,
              model: undefined,
              group_by: 'model',
            })
            .then((r) => r.groups.map((g) => g.key)),
    [admin, from, to, userId, keyFilter, tzOffset, rangeInvalid],
  );

  const modelChoices = useMemo(() => {
    const keys = modelOptions.data ?? [];
    if (modelFilter && !keys.includes(modelFilter)) return [modelFilter, ...keys];
    return keys;
  }, [modelOptions.data, modelFilter]);

  // Day series drives the totals cards + the by-day chart.
  const daySummary = useLoad(
    () =>
      rangeInvalid
        ? Promise.resolve(null as UsageSummary | null)
        : api.usageSummary(admin, { ...baseQuery, group_by: 'day' }),
    [admin, from, to, userId, keyFilter, modelFilter, rangeInvalid, tzOffset],
  );

  // Selected grouping drives the breakdown table (skipped when it is "day").
  const groupSummary = useLoad(
    () =>
      rangeInvalid || groupBy === 'day'
        ? Promise.resolve(null as UsageSummary | null)
        : api.usageSummary(admin, { ...baseQuery, group_by: groupBy }),
    // tzOffset rides the deps (#41): the query sends it, so across a DST
    // boundary or local midnight the local day-window must re-fetch, not
    // keep serving the old-offset buckets beside the new ones.
    [admin, from, to, userId, keyFilter, groupBy, modelFilter, rangeInvalid, tzOffset],
  );

  // Which grouping the RETAINED breakdown payload arrived under (#247).
  // Stamped when a payload LANDS: the dep is the payload IDENTITY, and
  // groupBy is deliberately NOT a dep — stamping on the switch itself
  // would bless the previous dimension's rows as the new dimension's,
  // which is the defect. A switch away and BACK before the refetch lands
  // stays correct for free: the retained rows were this grouping's all
  // along. useLayoutEffect, not useEffect (#141, AdminFedPerf's stated
  // reasoning): a passive effect runs AFTER the browser paints, so the
  // frame a fresh payload lands on would paint rows still stamped with
  // the previous grouping. The omission is deliberate and carries the
  // house eslint-disable (the useLoad.ts:141 / Drawer.tsx:180 / ui.tsx:162
  // / AdminModels.tsx:359 form) so no reader has to reconstruct why.
  const [loadedBy, setLoadedBy] = useState<GroupBy | null>(null);
  useLayoutEffect(() => {
    setLoadedBy(groupBy);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [groupSummary.data]);

  const detail = useLoad(
    () =>
      rangeInvalid
        ? Promise.resolve(null as UsageDetail | null)
        : api.usageDetail(admin, { ...baseQuery, page, page_size: PAGE_SIZE }),
    [admin, from, to, userId, keyFilter, modelFilter, page, rangeInvalid, tzOffset],
  );

  const currency = daySummary.data?.currency ?? '';
  const totals = daySummary.data?.totals;
  const tableGroups = useMemo(() => {
    const src = groupBy === 'day' ? daySummary.data?.groups : groupSummary.data?.groups;
    if (!src) return [];
    const copy = [...src];
    if (groupBy === 'day') copy.sort((a, b) => a.key.localeCompare(b.key));
    else copy.sort((a, b) => b.cost_micro - a.cost_micro);
    return copy;
  }, [groupBy, daySummary.data, groupSummary.data]);

  // The dimension the breakdown table is grouped by, named once (#191): the
  // panel heading and the table's own accessible name are the same string, and
  // both come from the one `groupLabel` lookup (#212), so nothing can drift.
  const breakdownBy = groupLabel(groupBy).toLowerCase();

  // One verdict for the whole panel (#247): the day arm reads daySummary —
  // whose deps never carry groupBy — so a grouping switch cannot stale its
  // labels; every other dimension reads groupSummary, whose retained
  // payload CAN belong to the previous grouping while the refetch runs.
  const dayArm = groupBy === 'day';
  // The error input follows the ARM SELECTION (ocr round): the rows on
  // screen belong to one of the two feeds, and so must their failure. In
  // day mode groupSummary's loader short-circuits to null and useLoad
  // clears error on every dep run, so groupSummary.error is structurally
  // silent there — feeding it unconditionally rendered a failed daySummary
  // REFRESH as fresh buckets beneath the summary panel's banner (worded
  // about the SUMMARY, never the table). First-load day failures stay
  // unreachable through here: the outer gate banners them away while no
  // data is on screen.
  const breakdownError = dayArm ? daySummary.error : groupSummary.error;
  const breakdown = breakdownView({
    error: breakdownError,
    hasData: (dayArm ? daySummary.data : groupSummary.data) !== null,
    rowCount: tableGroups.length,
    staleDimension: !dayArm && loadedBy !== groupBy,
  });

  const chart = useMemo(() => {
    const groups = [...(daySummary.data?.groups ?? [])].sort((a, b) =>
      a.key.localeCompare(b.key),
    );
    return {
      labels: groups.map((g) => g.label),
      values: groups.map((g) => metric.value(g)),
    };
  }, [daySummary.data, metric]);

  const money = (micro: number) => fmtMoney(micro, currency);

  // Surface a load failure as a toast too (the inline banner already shows it),
  // once per message while it persists. The set is per-mount and resets when
  // the error clears, so a later failure toasts again. The user dropdown, the
  // key options and the model choices are loads too: their failure must not be
  // silent (an empty dropdown would read as "no users/keys/models", not as a
  // broken query).
  // Every failing load is reported, not just the first in an || chain (#50):
  // a concurrent secondary failure (the key options while the day summary
  // died) used to stay silent. Distinct messages only — a total outage makes
  // six identical strings, and one toast says that honestly.
  const loadErrors = collectErrors(
    daySummary.error,
    groupSummary.error,
    detail.error,
    users.error,
    keyOptions.error,
    modelOptions.error,
  );
  const push = toast.push;
  const seen = useRef(new Set<string>());
  // Deps are the list itself, not a joined key: a message containing the
  // separator would alias two different lists and skip the effect (#50 ocr).
  // The gate is idempotent, so re-running on a fresh array is a no-op.
  useEffect(() => {
    // The gate is a set SYNC, not a clear-on-healthy (#50 ocr): with six
    // feeds, one persistent failure used to keep a recovered-then-recurring
    // secondary error muted forever. Rule + tests live in ../errorFeed.
    const next = diffErrorFeed(seen.current, loadErrors);
    seen.current = next.seen;
    for (const e of next.fresh) push('error', e);
  }, [loadErrors, push]);

  const totalPages = detail.data ? pageCount(detail.data.total, PAGE_SIZE) : 1;

  // A fresh total can be smaller than the page being viewed (range narrowed,
  // rows deleted): clamp back into range instead of paging an empty window
  // (the shared rule lives in ../pagination, #41 ocr round).
  useEffect(() => {
    if (!detail.data) return;
    const clamped = clampPage(page, detail.data.total, PAGE_SIZE);
    if (clamped !== page) setPage(clamped);
  }, [detail.data, page]);

  return (
    <div className="page">
      <div className="page-head">
        <h2>{admin ? 'Usage — all users' : 'My usage'}</h2>
      </div>

      <div className="filter-bar">
        <label className="field">
          <span className="field-label">From</span>
          <input className="input" type="date" value={from} onChange={(e) => changeFilter(() => setFrom(e.target.value))} />
        </label>
        <label className="field">
          <span className="field-label">To</span>
          <input className="input" type="date" value={to} onChange={(e) => changeFilter(() => setTo(e.target.value))} />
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
                  setKeyFilter(keyAfterUserChange(next, userId, keyFilter));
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
            value={keyFilter}
            disabled={keyDropdownDisabled(admin, userId, keyOptions.stale)}
            onChange={(e) => changeFilter(() => setKeyFilter(e.target.value))}
          >
            <option value="">All keys</option>
            {/* Retained options keep rendering while a refresh is in flight
                (#115): they are still valid choices, and emptying them made
                the dropdown contents vanish for every poll window. Acting on
                them is what the stale flag guards — the select is disabled
                while stale (keyDropdownDisabled) and key_id only rides the
                query with the user it belongs to (keyFilterValue), so the
                submit-time validity the #41/#44 pins demand is unchanged. */}
            {(keyOptions.data ?? []).map((k) => (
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
          <span className="field-label">Group by</span>
          <select className="input" value={groupBy} onChange={(e) => setGroupBy(e.target.value as GroupBy)}>
            {GROUP_OPTIONS.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
        </label>
      </div>

      {rangeProblem && <Banner>{dateRangeBanner(rangeProblem)}</Banner>}

      {/* While the range is blocked no query runs, so the data panels are
          hidden — zero-filled cards and "No usage in this range." would
          claim an absence no query measured (scan2 ocr round). */}
      {!rangeInvalid && (
        <>
      {daySummary.loading && !daySummary.data ? (
        <Loading />
      ) : daySummary.error && !daySummary.data ? (
        <Banner>{daySummary.error}</Banner>
      ) : (
        <>
          {/* The summary keeps its numbers across a failed refetch, and says
              so (#50 ocr). An in-flight refetch shows nothing (#115): the
              cards update in place when the poll lands. */}
          {daySummary.error && (
            <Banner>Refresh failed — showing the last loaded summary. {daySummary.error}</Banner>
          )}
          {/* The interval these figures actually bound, straight off the
              payload (#154). The Usage page is anchored on the viewer's local
              calendar days; the fairness ledger is UTC-anchored by design, so
              the two pages can show different totals under one
              "last 30 days" label. Saying the window and the anchor here is
              what stops that being a mystery. */}
          {daySummary.data && (
            <p className="dim footnote">
              <b>Window:</b>{' '}
              {localDayWindowLabel(
                daySummary.data.from,
                daySummary.data.to,
                daySummary.data.tz_offset,
              )}{' '}
              — {ANCHOR_NOTE}
            </p>
          )}
          <div className="cards">
            <Card label="Requests" value={fmtInt(totals?.requests ?? 0)} />
            <Card label="In new tokens" value={fmtInt(totals ? inNewTokens(totals) : 0)} />
            <Card label="Cached tokens" value={fmtInt(totals?.cached_tokens ?? 0)} />
            <Card label="Cache-write tokens" value={fmtInt(totals?.cache_write_tokens ?? 0)} />
            <Card label="Out tokens" value={fmtInt(totals?.completion_tokens ?? 0)} />
            <Card label={`Cost${currency ? ` (${currency})` : ''}`} value={money(totals?.cost_micro ?? 0)} accent />
          </div>

          <section className="panel">
            <div className="panel-head">
              <h3>{metric.chartLabel} by day</h3>
              <label className="field">
                <select
                  className="input"
                  value={metric.id}
                  onChange={(e) => {
                    const next = USAGE_METRICS.find((m) => m.id === e.target.value);
                    if (next) setMetric(next);
                  }}
                >
                  {USAGE_METRICS.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.label}
                    </option>
                  ))}
                </select>
              </label>
            </div>
            {chart.labels.length === 0 ? (
              <Empty label="No usage in this range." />
            ) : (
              <LineChart
                labels={chart.labels}
                values={chart.values}
                label={metric.chartLabel}
                format={(v) => formatMetricValue(metric, v, currency)}
              />
            )}
          </section>

          <section className="panel">
            <h3>Breakdown by {breakdownBy}</h3>
            {/* #278: the gate reads the SAME verdict the ladder below renders
                — under loading/error the retained payload can belong to
                another grouping, and its cap fact would print beneath the
                flipped heading with no table to vouch for it. Once the gate
                passes, the payload feeding the table IS the current
                dimension's, and the flag's selector below is IDENTICAL to
                tableGroups': flag and rows can never disagree. */}
            {(breakdown === 'rows' || breakdown === 'empty') &&
              (groupBy === 'day' ? daySummary.data?.truncated : groupSummary.data?.truncated) && (
                // The server capped the bucket list (#49): the cap cuts after
                // key order, so hidden buckets can include cost-heavy ones —
                // say so instead of letting the table read complete.
                <Banner kind="info">
                  The bucket list hit the server cap — some buckets are not listed. The
                  totals above stay exact; narrow the range to see the rest.
                </Banner>
              )}
            {breakdown === 'loading' ? (
              <Loading />
            ) : breakdown === 'error' ? (
              <Banner>{breakdownError}</Banner>
            ) : breakdown === 'empty' ? (
              <>
                {/* Retained zero rows are still retained data (#50 ocr),
                    the breakdown arm of the detail panel's policy: a failed
                    REFRESH says so beside the empty state — a failed FIRST
                    load already took the banner arm above. */}
                {breakdownError && (
                  <Banner>Refresh failed — this empty result may be stale. {breakdownError}</Banner>
                )}
                <Empty label="No usage in this range." />
              </>
            ) : (
              <>
                {/* The #50-ocr policy the detail panel documents, mirrored:
                    a failed refetch keeps the rows and says what happened;
                    an in-flight refetch says nothing (#115) — the buckets
                    update in place. */}
                {breakdownError && (
                  <Banner>Refresh failed — showing the last loaded buckets. {breakdownError}</Banner>
                )}
                <div className="table-scroll">
                  <table>
                    <caption className="visually-hidden">Breakdown by {breakdownBy}</caption>
                    <thead>
                      <tr>
                        <th scope="col">{groupLabel(groupBy)}</th>
                        <th scope="col" className="num">Requests</th>
                        <th scope="col" className="num">In new</th>
                        <th scope="col" className="num">Cached</th>
                        <th scope="col" className="num">Cache write</th>
                        <th scope="col" className="num">Out</th>
                        <th scope="col" className="num">Cost</th>
                      </tr>
                    </thead>
                    <tbody>
                      {tableGroups.map((g) => (
                        <tr key={g.key || '(none)'}>
                          <td>{g.label || g.key || '(none)'}</td>
                          <td className="num">{fmtInt(g.requests)}</td>
                          <td className="num">{fmtInt(inNewTokens(g))}</td>
                          <td className="num">{fmtInt(g.cached_tokens)}</td>
                          <td className="num">{fmtInt(g.cache_write_tokens)}</td>
                          <td className="num">{fmtInt(g.completion_tokens)}</td>
                          <td className="num money">{money(g.cost_micro)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </section>
        </>
      )}

      <section className="panel">
        <div className="panel-head">
          <h3>Recent requests</h3>
          {detail.data && (
            <div className="pager">
              <button
                className="btn small"
                disabled={page <= 1}
                onClick={() => setPage((p) => Math.max(1, p - 1))}
              >
                ← Prev
              </button>
              <span className="pager-info">
                {page} / {totalPages} · {fmtInt(detail.data.total)} rows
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
        {detail.loading && !detail.data ? (
          <Loading />
        ) : detail.error && !detail.data ? (
          <Banner>{detail.error}</Banner>
        ) : !detail.data || detail.data.rows.length === 0 ? (
          <>
            {/* Retained zero rows are still retained data (#50 ocr). */}
            {detail.error && (
              <Banner>Refresh failed — this empty result may be stale. {detail.error}</Banner>
            )}
            <Empty label="No requests in this range." />
          </>
        ) : (
          <>
            {/* The panel-level half of the same fix (#50 ocr): a failed
                refetch keeps the rows and says what happened — History's
                shape, so the two tables tell the same story. An in-flight
                refetch says nothing (#115): the rows update in place. */}
            {detail.error && (
              <Banner>Refresh failed — showing the last loaded rows. {detail.error}</Banner>
            )}
            <div className="table-scroll">
            <table>
              <caption className="visually-hidden">Recent requests</caption>
              <thead>
                <tr>
                  <th scope="col">Time</th>
                  {admin && <th scope="col">User</th>}
                  <th scope="col">Key</th>
                  <th scope="col">Model</th>
                  <th scope="col">Endpoint</th>
                  <th scope="col">IP</th>
                  <th scope="col">Session</th>
                  <th scope="col" className="num">In new</th>
                  <th scope="col" className="num">Cached</th>
                  <th scope="col" className="num">Cache write</th>
                  <th scope="col" className="num">Out</th>
                  <th scope="col" className="num">Cost</th>
                  <th scope="col" className="num">Status</th>
                  <th scope="col" className="num">Latency</th>
                  <th scope="col">Flags</th>
                </tr>
              </thead>
              <tbody>
                {detail.data.rows.map((r) => (
                  <tr key={r.id}>
                    <td className="nowrap">{fmtDateTime(r.ts)}</td>
                    {admin && (
                      <td>
                        {/* Shared with History.tsx (UserCell) — one renderer,
                            one tooltip, so the two pages cannot drift. */}
                        <UserCell r={r} />
                      </td>
                    )}
                    {/* Origin keys on whether the row ever had a LOCAL key
                        (key_local), never on the username: spoke-origin rows
                        carry the stamped hub-side identity with the synthetic
                        federation key (api_key_id 0), so an empty key_name
                        there is federation traffic, not a deleted key. */}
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
                        <div className="dim" title="upstream model id the engine served (differs from the requested name when the relay maps public names to engine-specific ids)">
                          {r.model_upstream}
                        </div>
                      )}
                    </td>
                    <td>{r.endpoint}</td>
                    <td className="mono">{r.client_ip}</td>
                    <td className="mono dim" title={r.session_id ?? undefined}>
                      {r.session_id ? r.session_id.slice(0, 8) : '—'}
                    </td>
                    <td className="num">{fmtInt(inNewTokens(r))}</td>
                    <td className="num">{fmtInt(r.cached_tokens)}</td>
                    <td className="num">{fmtInt(r.cache_write_tokens)}</td>
                    <td className="num">{fmtInt(r.completion_tokens)}</td>
                    <td className="num money">{money(r.cost_micro)}</td>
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
        </>
      )}
    </div>
  );
}

