import { api } from '../api';
import type { MemberRange, PublicModel } from '../api';
import { fmtDateTime, fmtInt, fmtMoney } from '../format';
import { groupSpeedLabel, spanLabel } from '../groupSpeed';
import { useLoad } from '../useLoad';
import { HEALTH_POLL_MS, usePoll } from '../usePoll';
import { useSort } from '../useSort';
import type { SortColumn } from '../useSort';
import { Banner, Empty, Loading } from '../components/ui';
import { SortHeader } from '../components/SortHeader';
// The same list the shared cells use: a fifth price column is added once
// (#50 ocr — this page used to hand-copy it). The status badges are shared
// with the dashboard for the same reason (#112) — one badge, one semantics.
import { PRICE_FIELDS, ModelStatusBadges, PoolStatusCell } from '../components/ModelCells';

/** The number a sort column reads — the number the CELL prints, so the order
 *  matches what the operator is looking at instead of a hidden field: a group
 *  row sorts by the low end of the range the server folds over its healthy
 *  members (nothing counted, or nothing benchmarked → no value; a
 *  half-benchmarked pool sorts at the `≤ max` figure it shows), and a model
 *  row's unset 0 for context/speeds/streams is the em dash the cell shows,
 *  not a cheap/fast/zero value. Prices are the exception: 0 is a real price
 *  (free), so it sorts as 0. */
function sortNum(
  m: PublicModel,
  flat: number,
  range: MemberRange | undefined,
  zeroIsValue = false,
): number | null {
  if (m.kind === 'group') {
    if (!range || m.ranges?.count === 0 || (!zeroIsValue && range.max === 0)) return null;
    // The `min === 0 → max` fallback is for the SPEED columns only: there a 0
    // low end means "some members unbenchmarked" (no figure recorded), so the
    // low end is not a real number and the row sorts at the `≤ max` it shows.
    // For prices 0 IS a real price (free), so the low end is the sort value —
    // a 0–500 000 range sorts at 0, not at 500 000 behind a uniform 0.40 pool.
    if (!zeroIsValue && range.min === 0) return range.max;
    return range.min;
  }
  if (zeroIsValue) return flat;
  return flat ? flat : null;
}

// The sortable columns (#189). Module-level so the array identity is stable
// across renders and across poll ticks. The price columns read `p.key` straight
// off PRICE_FIELDS: its `as const satisfies` already narrows each key to the
// price keys of both the row and its ranges, so no cast is needed — and a fifth
// entry whose key is not a price/range key would fail to compile here instead of
// silently sorting every row as missing (#212).
const MODEL_COLUMNS: SortColumn<PublicModel>[] = [
  { key: 'name', type: 'text', value: (m) => m.name },
  ...PRICE_FIELDS.map((p) => ({
    key: p.key as string,
    type: 'number' as const,
    value: (m: PublicModel) => sortNum(m, m[p.key], m.ranges?.[p.key], true),
  })),
  { key: 'context', type: 'number', value: (m) => sortNum(m, m.context_length, undefined) },
  {
    key: 'tg',
    type: 'number',
    value: (m) => sortNum(m, m.bench_tok_per_s, m.ranges?.bench_tok_per_s),
  },
  {
    key: 'pp',
    type: 'number',
    value: (m) => sortNum(m, m.bench_pp_tok_per_s, m.ranges?.bench_pp_tok_per_s),
  },
  { key: 'parallel', type: 'number', value: (m) => sortNum(m, m.concurrency_limit, undefined) },
];

// Module-level like the column list, so the hook's memo has stable inputs and
// only re-sorts when the feed or the order actually changed.
const byName = (m: PublicModel): string => m.name;

// ModalityBadges (#119): the small chips beside a model name. A chip per
// NON-text declared modality, prefixed by direction (in:image, out:audio);
// text is every model's baseline here, so a text chip would be noise. An
// all-text pair renders nothing. Absent arrays (old server bundle skew)
// render nothing too — absence is unknown, not a claim.
function ModalityBadges({ input, output }: { input?: string[]; output?: string[] }) {
  const chips: { key: string; label: string }[] = [];
  for (const mod of input ?? []) {
    if (mod !== 'text') chips.push({ key: `in-${mod}`, label: `in:${mod}` });
  }
  for (const mod of output ?? []) {
    if (mod !== 'text') chips.push({ key: `out-${mod}`, label: `out:${mod}` });
  }
  if (chips.length === 0) return null;
  const title = `declared modalities — in: ${(input ?? []).join(', ')} · out: ${(output ?? []).join(', ')}`;
  return (
    <>
      {chips.map((c) => (
        <span key={c.key} className="badge modality" title={title}>
          {c.label}
        </span>
      ))}
    </>
  );
}

export default function ModelsPage() {
  const models = useLoad(() => api.getModels().then((r) => r.models), []);
  const info = useLoad(() => api.info(), []);
  const currency = info.data?.currency ?? '';

  // The status badges read the server's LAST-KNOWN health (StatusCached
  // never probes) — the polling pages are what keep that cache warm, and
  // without a poll of its own this page showed a one-shot snapshot from
  // mount, "online"/"offline" frozen for as long as the tab stayed open
  // (#140, the Backends/MyServers pattern; the shared health cache caps
  // real probes at one per backend per minute, so this poll is cheap).
  // `reloadAsync` gives the hook a promise to hold the in-flight guard on
  // (#188); the rejection it rethrows is swallowed there, after useLoad has
  // already recorded the error this page's banner shows.
  usePoll(() => models.reloadAsync(), HEALTH_POLL_MS);

  // The operator's chosen order (#189), applied to the feed the page renders.
  // It lives in state, so the 10 s poll that replaces `models.data` wholesale
  // re-sorts the fresh rows instead of resetting the table to server order.
  const sort = useSort(models.data ?? [], 'name', MODEL_COLUMNS, byName);

  return (
    <div className="page">
      <div className="page-head">
        <h2>Models</h2>
      </div>

      {/* The currency suffix on every price comes from /api/info; when that
          load fails the prices would silently lose it — degrade honestly
          instead (ticket #41). The in-flight window gets the same honesty
          (#41 ocr round): models and info are independent loads, so the
          table can render while the currency is still on its way. */}
      {info.error && !info.data ? (
        <Banner kind="info">
          Could not load the display currency ({info.error}) — prices below are shown without a
          currency suffix.
        </Banner>
      ) : null}
      {!info.data && info.loading ? <p className="dim">Loading display currency…</p> : null}

      <section className="panel">
        {models.loading && !models.data ? (
          <Loading />
        ) : models.error && (!models.data || models.data.length === 0) ? (
          <Banner>{models.error}</Banner>
        ) : !models.data || models.data.length === 0 ? (
          <Empty label="No models available yet." />
        ) : (
          <>
            {/* A failed poll rides as a note above the retained rows
                (#140, the two-case pattern): useLoad keeps `data` across
                a failed reload, so the table stays; only the no-data
                case above replaces the panel with the bare banner. */}
            {models.error && (
              <Banner>Refresh failed — showing the last loaded catalog: {models.error}</Banner>
            )}
            <div className="table-scroll">
            <table>
              <caption className="visually-hidden">Model catalog</caption>
              <thead>
                <tr>
                  <SortHeader sort={sort} colKey="name" label="Model" />
                  <th scope="col">Status</th>
                  {PRICE_FIELDS.map((p) => (
                    <SortHeader
                      key={p.key}
                      sort={sort}
                      colKey={p.key}
                      label={p.label}
                      className="num"
                    >
                      <div className="th-sub">per 1M tokens</div>
                    </SortHeader>
                  ))}
                  <SortHeader sort={sort} colKey="context" label="Context" className="num" />
                  <SortHeader
                    sort={sort}
                    colKey="tg"
                    label="TG"
                    className="num"
                    title="Token generation speed"
                  />
                  <SortHeader
                    sort={sort}
                    colKey="pp"
                    label="PP"
                    className="num"
                    title="Prompt-processing speed"
                  />
                  <SortHeader sort={sort} colKey="parallel" label="Parallel" className="num" />
                </tr>
              </thead>
              <tbody>
                {sort.rows.map((m) => {
                  // A group row pools several machines under one name; it
                  // carries no single price/speed of its own — billing and
                  // speed follow the member that serves the session. The
                  // server sends `ranges` (min–max over the members routing
                  // can use right now), so the row shows the span instead
                  // of a dash (ticket #31). One number when all agree.
                  const isGroup = m.kind === 'group';
                  // Dash only when NOTHING was counted (count 0): a free
                  // pool (count > 0, all prices 0) renders 0.00, not a
                  // dash (ticket #31 review).
                  // Same dash + min–max rule as the speed cells (shared
                  // spanLabel), only without the "0 means unbenchmarked"
                  // arm — 0 is a real price (ticket #31 review).
                  const range = (r: MemberRange | undefined, fmt: (n: number) => string) =>
                    spanLabel(r, m.ranges?.count, fmt);
                  // One place for the "no value" rule: unset values on model
                  // rows render an em dash, so a future column cannot forget
                  // the guard.
                  const num = (v: number, fmt: (n: number) => string) =>
                    !isGroup && v ? fmt(v) : '—';
                  const r = m.ranges;
                  // The row key is namespaced by kind: groups and models
                  // arrive as ONE flat list and their names come from
                  // separate namespaces — a group displayed under a model's
                  // name would duplicate the bare m.name key and React
                  // mis-reconciles the two rows across the 10 s poll (#258).
                  return (
                    <tr key={`${m.kind}:${m.name}`}>
                      <td className="mono">
                        {m.name}
                        {isGroup && (
                          <span
                            className="badge group"
                            title="Model group: one name backed by several machines; each conversation stays pinned to one of them. Prices and speeds are the range across its members."
                          >
                            group
                          </span>
                        )}
                        {/* #119: modality chips beside the name so users see
                            what they are picking. Only NON-text modalities
                            get a chip (every model here speaks text — a text
                            chip on every row is noise); the tooltip carries
                            the full declared pair. Group rows show the pool
                            union the server folds over eligible members. */}
                        <ModalityBadges
                          input={m.input_modalities}
                          output={m.output_modalities}
                        />
                      </td>
                      {/* Health badge (#112): the server folds the dashboard's exact
                          verdict (shared health cache, and the provider's stamp for
                          borrowed rows) — no live-endpoint join here. Model rows
                          always carry the fields (the API ships in this binary);
                          group rows carry neither, and the pool dash is their
                          honest cell. */}
                      <td>
                        {isGroup ? (
                          <PoolStatusCell />
                        ) : m.online === undefined ? (
                          /* ocr #112: a row WITHOUT the field (bundle/server
                             version skew) must not claim offline — absence is
                             unknown, and unknown dashes like the pool cell. */
                          <span className="dim">—</span>
                        ) : (
                          <ModelStatusBadges online={m.online} draining={m.draining === true} />
                        )}
                      </td>
                      {PRICE_FIELDS.map((p) => (
                        <td className="num money" key={p.key}>
                          {/* 0 is a real price (free) — model rows use the
                              flat field, group rows the range. */}
                          {isGroup
                            ? range(r?.[p.key], (v) => fmtMoney(v, currency))
                            : fmtMoney(m[p.key], currency)}
                        </td>
                      ))}
                      <td className="num">{num(m.context_length, (v) => `${fmtInt(v)} tokens`)}</td>
                      <td className="num" title={m.bench_at ? fmtDateTime(m.bench_at) : undefined}>
                        {isGroup
                          ? groupSpeedLabel(r?.bench_tok_per_s, r?.count, (v) => `${v.toFixed(1)} tok/s`)
                          : num(m.bench_tok_per_s, (v) => `${v.toFixed(1)} tok/s`)}
                      </td>
                      <td className="num" title={m.bench_at ? fmtDateTime(m.bench_at) : undefined}>
                        {isGroup
                          ? groupSpeedLabel(r?.bench_pp_tok_per_s, r?.count, (v) => `${v.toFixed(0)} tok/s`)
                          : num(m.bench_pp_tok_per_s, (v) => `${v.toFixed(0)} tok/s`)}
                      </td>
                      <td className="num">{num(m.concurrency_limit, fmtInt)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            </div>
          </>
        )}
      </section>
    </div>
  );
}
