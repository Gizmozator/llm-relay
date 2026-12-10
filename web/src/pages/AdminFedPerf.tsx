import { useLayoutEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { api } from '../api';
import type { FedPerfStats } from '../api';
import { useLoad } from '../useLoad';
import type { LoadState } from '../useLoad';
import { fmtBytes, fmtInt, fmtLatencyMs } from '../format';
import LineChart from '../components/LineChart';
import {
  Banner,
  Card,
  Empty,
  Loading,
  StatsWindowSelect,
  windowToQuery,
} from '../components/ui';
import type { StatsWindow } from '../components/ui';
import { utcWindowLabel } from '../windowlabel';
import { perfHeadline, latencySeries, numericSeries, chartBucketLabel, concurrencyAxisMax, nextShownWindow, linkLatencyCaption } from '../fedperf';
import type { LatencyStat } from '../fedperf';
import type { FedPerfHost } from '../api';

/**
 * Federation performance — the drawer body opened from the Federation page
 * (#88; it used to be its own /admin/fedperf route). How much routing capacity
 * is still free. The engines' occupancy lives on the Dashboard; this view
 * covers the relay's own routing layer and the fed tunnels: per-peer
 * concurrency against the per-channel MaxInflight cap, request rate against
 * the server-configured sustained ceiling, request latency (fed-served vs
 * local overlaid), true link latency (pong round-trip on the live tunnel,
 * ticket #54), an estimated bandwidth series, and the relay container's own
 * CPU/RAM headroom (#54, #45 phase 2). The usage-row series are all
 * reconstructed from existing usage rows (GET /api/admin/federation/perf),
 * so they read retroactively; the link-latency and headroom series come from
 * bounded in-memory rings (live telemetry, gaps where no sample exists).
 *
 * The headline per peer: "peak used X% of the routing ceiling (N×
 * headroom)" — the honest reading is the peak SIMULTANEOUS count (the cap
 * counts requests, not busy time). The streamed-latency caveat: latency_ms
 * for a streamed request is the full stream wall time including queue wait,
 * so the fed-vs-local p95 gap is effectively the WAN+tunnel cost — the
 * chart is named "Request latency" for exactly that reason (#54), and
 * "Link latency" beside it is the pure wire round-trip. The server
 * downsamples adaptively (minute ≤ 24 h, hour ≤ 31 d, day beyond) so a
 * year-long window ships hundreds of buckets, not tens of thousands; the
 * payload's `bucket` drives both the axis labels and the averaging copy.
 *
 * The window select lives here (not on the Federation page): these figures
 * have their own window, independent of the ledger's.
 */
export default function FedPerfContent() {
  const [win, setWin] = useState<StatsWindow>({ kind: 'days', days: 7 });
  const [stat, setStat] = useState<LatencyStat>('p95');
  const [linkStat, setLinkStat] = useState<LatencyStat>('avg');
  const perf = useLoad(() => api.fedAdminPerf(windowToQuery(win)), [win]);

  // Label the figures from the window that PRODUCED them (attack scan,
  // ocr round): useLoad keeps the previous payload on screen while a new
  // window loads, and its loading flag flips one commit AFTER the
  // selection changes — an effect keyed on the selection would flip the
  // label the instant the user switches, while the old figures are still
  // up. nextShownWindow (pure, tested) adopts {win, data} only when a
  // fresh payload LANDS, so the label flips with the figures, never ahead
  // of them; a failed refresh keeps naming the window actually on screen.
  //
  // NOTE: the label below reads the ADOPTED PAYLOAD's own since/until, not
  // shown.win — the `win` half of the pair is carried because that is
  // nextShownWindow's contract (it adopts a PAIR, and the pair is what the
  // effect flips atomically), but nothing renders it. Do not read the label
  // as depending on the selection: it depends on the figures.
  const [shown, setShown] = useState<{ win: StatsWindow; data: FedPerfStats | null }>({
    win,
    data: null,
  });
  // useLayoutEffect, not useEffect (#141): a passive effect runs AFTER the
  // browser paints, so the commit where a fresh payload lands would render
  // the new figures under the previous window's label for one paint — the
  // exact disagreement this `shown` pair exists to prevent.
  useLayoutEffect(() => {
    const next = nextShownWindow(shown, win, perf.data, perf.stale);
    if (next) setShown(next);
  }, [shown, win, perf.data, perf.stale]);
  // The label NAMES the interval the payload on screen resolved (#164): the
  // perf payload echoes the same since/until pair the stats payloads carry
  // (fedWindow, UTC-anchored, `until` exclusive), so the figures and their
  // interval can never disagree — a stale refetch keeps BOTH old, and the
  // shown pair above still decides WHEN the label flips. The client-side
  // `windowLabel` builder is gone: a browser-rebuilt "last N days" is a
  // guess at the instant the query ran at — the #154 ban, applied to the
  // third page. Empty until a hub payload has been adopted; that state is
  // never painted (the layout effect above flips the label before paint).
  const winLabel =
    shown.data && shown.data.role === 'hub'
      ? utcWindowLabel({ since: shown.data.since, until: shown.data.until })
      : '';

  return (
    <>
      <div className="perf-window">
        <StatsWindowSelect value={win} onChange={setWin} />
      </div>

      {/* Only an errored refresh may claim the figures are from the last
        successful load (ocr #45); an in-flight one — including a window
        switch keeping the previous payload on screen — says nothing (#115),
        the figures update in place when the load lands. Rendered ABOVE the
        figures they describe (attack scan: below the content, "figures
        below" pointed at nothing). */}
      {perf.stale && perf.data?.role === 'hub' && perf.error && (
        <Banner kind="info">Refresh failed — figures are from the last successful load. {perf.error}</Banner>
      )}

      <PerfPanel
        perf={perf}
        winLabel={winLabel}
        stat={stat}
        setStat={setStat}
        linkStat={linkStat}
        setLinkStat={setLinkStat}
      />
    </>
  );
}

/** Loading / error / non-hub / empty / body — early returns instead of the
 *  old four-level ternary chain (attack scan, project style rule). */
function PerfPanel({
  perf,
  winLabel,
  stat,
  setStat,
  linkStat,
  setLinkStat,
}: {
  perf: LoadState<FedPerfStats>;
  winLabel: string;
  stat: LatencyStat;
  setStat: (s: LatencyStat) => void;
  linkStat: LatencyStat;
  setLinkStat: (s: LatencyStat) => void;
}) {
  if (perf.loading && !perf.data) return <Loading />;
  if (!perf.data) return <Banner>{perf.error ?? 'Could not load federation performance.'}</Banner>;
  if (perf.data.role !== 'hub') {
    return (
      <section className="panel">
        <Empty label={`This instance is ${perf.data.role} — the performance view reads the hub's peer channels.`} />
      </section>
    );
  }
  if (perf.data.peers.length === 0) {
    // No fed traffic — but the machine's own headroom (#54) is still worth
    // showing; it does not depend on peer traffic. The labels come from the
    // payload's own axis (#ocr): the axis follows fed AND local rows
    // (store.FedPerf grows it for both), so hard-coding [] here used to
    // hide real CPU/RAM history behind a "no time axis" caption. Empty
    // labels now honestly mean the window has no axis at all.
    const bucketKind = perf.data.bucket;
    const labels = perf.data.buckets.map((b) => chartBucketLabel(bucketKind, b));
    return (
      <>
        <section className="panel">
          <Empty label={`No federation traffic in this window (${winLabel}).`} />
        </section>
        <HostHeadroom host={perf.data.host} labels={labels} winLabel={winLabel} />
      </>
    );
  }
  return (
    <Body
      perf={perf.data}
      winLabel={winLabel}
      stat={stat}
      setStat={setStat}
      linkStat={linkStat}
      setLinkStat={setLinkStat}
    />
  );
}

/** The charts + the per-peer headline cards, from one hub payload. */
/** The stat picker shared by both latency panels (#141): one option list
 *  kept in step with the LatencyStat union instead of two verbatim copies,
 *  carrying its own accessible name (the wrapping <label> holds no text). */
function LatencyStatSelect({
  value,
  onChange,
  ariaLabel,
}: {
  value: LatencyStat;
  onChange: (s: LatencyStat) => void;
  ariaLabel: string;
}) {
  return (
    <select
      className="input"
      aria-label={ariaLabel}
      value={value}
      onChange={(e) => onChange(e.target.value as LatencyStat)}
    >
      <option value="min">min</option>
      <option value="avg">avg</option>
      <option value="p95">p95</option>
      <option value="max">max</option>
    </select>
  );
}

function Body({
  perf,
  winLabel,
  stat,
  setStat,
  linkStat,
  setLinkStat,
}: {
  perf: Extract<FedPerfStats, { role: 'hub' }>;
  winLabel: string;
  stat: LatencyStat;
  setStat: (s: LatencyStat) => void;
  linkStat: LatencyStat;
  setLinkStat: (s: LatencyStat) => void;
}) {
  // Date-aware labels (ocr #45): hour/day axes repeat HH:MM daily otherwise.
  const labels = perf.buckets.map((b) => chartBucketLabel(perf.bucket, b));
  // The reconstructed count includes queue wait, so an over-cap excursion is
  // possible and IS the signal — the cap floors the axis, never clips it.
  // Guarded (attack scan): a zero cap with no peaks would collapse the axis
  // to 0, a non-numeric peak would make it NaN.
  const concYMax = concurrencyAxisMax(perf.max_inflight, perf.peers.map((p) => p.peak_concurrency));
  // max_inflight <= 0 means NO cap is configured — that must not render as
  // "0% of ceiling / ∞× headroom" (attack scan): the truth is "no cap".
  const capSet = Number.isFinite(perf.max_inflight) && perf.max_inflight > 0;
  // #61: tunnel live but the ring still empty (fresh restart) — caption the
  // link-latency chart instead of drawing an invisible empty plot, mirroring
  // the host chart's `reason` degrade-to-caption. Gated on the payload's
  // window reaching the present: a past window's empty ring is the ring's
  // reach, not a restart (linkLatencyCaption returns null there).
  const linkCaption = linkLatencyCaption(perf.peers, perf.until);
  return (
    <>
      <div className="cards">
        {perf.peers.map((p) => {
          const h = perfHeadline(p.peak_concurrency, perf.max_inflight);
          // The no-cap branch must degrade a drifted (non-finite/negative)
          // peak the same way perfHeadline does for the capped one — a raw
          // print would render "NaN peak concurrent" on exactly the payload
          // shape the helper was written to survive (#141).
          const peakOk = Number.isFinite(p.peak_concurrency) && p.peak_concurrency >= 0;
          const peakText = peakOk ? fmtInt(p.peak_concurrency) : '—';
          return (
            <Card
              key={p.peer_id}
              label={p.peer}
              accent={capSet && h.pct >= 100}
              title={
                capSet
                  ? `${fmtInt(p.requests)} requests ${winLabel} · peak ${p.peak_concurrency}/${perf.max_inflight} concurrent` +
                    ' · the cap is instantaneous, so bucketed charts read at or below it'
                  : `${fmtInt(p.requests)} requests ${winLabel} · peak ${peakText} concurrent · no channel cap configured`
              }
              value={
                capSet ? (
                  <>
                    {h.pct}% <span className="card-value-sub">of ceiling</span>
                    <div className="card-value-sub">
                      {h.headroom === null ? '∞×' : `${h.headroom}×`} headroom
                    </div>
                  </>
                ) : (
                  <>
                    {peakText} <span className="card-value-sub">peak concurrent</span>
                    <div className="card-value-sub">no cap configured</div>
                  </>
                )
              }
            />
          );
        })}
      </div>

      <PerfChartPanel
        title={`Concurrency vs the channel cap (${winLabel})`}
        note={
          <span className="dim">
            simultaneous in-flight requests per peer · channel cap{' '}
            {capSet ? perf.max_inflight : 'not configured'}
            {capSet &&
              concYMax > perf.max_inflight &&
              ` · axis raised to ${concYMax}: a reconstructed count may exceed the cap (queue wait included) — the excursion is the signal`}
          </span>
        }
        labels={labels}
        format={(v) => fmtInt(v)}
        series={perf.peers.map((p) => ({ label: p.peer, values: p.concurrency }))}
        yMax={concYMax}
      />

      <PerfChartPanel
        title={`Request rate (${winLabel})`}
        note={
          <span className="dim">
            requests/min per peer · sustained ceiling {fmtInt(perf.req_per_min_ceiling)}/min (
            {Number.isFinite(perf.req_per_min_ceiling)
              ? (perf.req_per_min_ceiling / 60).toFixed(1)
              : '—'}
            /s, as configured server-side)
            {perf.bucket !== 'minute' && ` · ${perf.bucket} buckets show the ${perf.bucket}’s average`}
          </span>
        }
        labels={labels}
        format={(v) => fmtInt(v)}
        series={perf.peers.map((p) => ({ label: p.peer, values: p.req_per_min }))}
      />

      <PerfChartPanel
        title={`Request latency — fed-served vs local (${winLabel})`}
        note={
          <label className="field">
            <LatencyStatSelect value={stat} onChange={setStat} ariaLabel="Latency statistic" />
          </label>
        }
        labels={labels}
        format={fmtLatencyMs}
        series={[
          ...perf.peers.map((p) => ({ label: `${p.peer} (fed)`, values: latencySeries(p.latency, stat) })),
          { label: 'local', values: latencySeries(perf.local_latency, stat) },
        ]}
      />

      {linkCaption ? (
        <section className="panel">
          <div className="panel-head">
            <h3>{`Link latency (ms) (${winLabel})`}</h3>
          </div>
          <p className="dim">{linkCaption}</p>
        </section>
      ) : (
        <PerfChartPanel
          title={`Link latency (ms) (${winLabel})`}
          note={
            <label className="field">
              <LatencyStatSelect
                value={linkStat}
                onChange={setLinkStat}
                ariaLabel="Link latency statistic"
              />
            </label>
          }
          labels={labels}
          format={fmtLatencyMs}
          series={perf.peers.map((p) => ({ label: p.peer, values: latencySeries(p.link_latency, linkStat) }))}
        />
      )}
      {/* The footnote describes the pong chart, so it renders only when that
        chart IS the panel (#255): in the #61 restart state linkCaption
        REPLACED the chart with a caption, and prose about a chart that is
        not on screen describes nothing that is shown. One state gates both,
        so they cannot disagree. */}
      {!linkCaption && (
        <p className="dim footnote">
          Link latency is the WS keepalive <b>pong round-trip</b> on each peer's live tunnel
          channel — the wire cost alone, no request work in it (the request-time view above
          includes generation and queue wait). Samples come from the hub's live ring: a gap
          means no pong landed in that bucket (link down, or history older than the ring).
        </p>
      )}

      <PerfChartPanel
        title={`Estimated tunnel bandwidth (${winLabel})`}
        note={<span className="dim">tokens × ~4 B plus base64 overhead — an estimate, not a wire counter</span>}
        labels={labels}
        format={fmtBytes}
        series={perf.peers.map((p) => ({ label: p.peer, values: p.bandwidth_bytes }))}
      />

      <HostHeadroom host={perf.host} labels={labels} winLabel={winLabel} />

      <p className="dim footnote">
        Latency caveat: for <b>streamed</b> requests latency_ms is the full stream wall time{' '}
        <b>including queue wait</b>, so the fed-vs-local {stat} gap is effectively the WAN + tunnel
        cost, not tunnel overhead alone. Concurrency reconstructs each request’s busy window
        [ts − latency, ts] and counts simultaneous overlaps per bucket; the ceilings (
        {/* The cards above say "no cap configured" when none is set — the
            footnote must not then state a ceiling of 0 (#141). */}
        {capSet
          ? `${perf.max_inflight} concurrent per channel, ${fmtInt(perf.req_per_min_ceiling)}/min sustained per peer`
          : `${fmtInt(perf.req_per_min_ceiling)}/min sustained per peer, no channel cap configured`}
        ) are policy, not physics.
      </p>
    </>
  );
}

/** One caption panel for the headroom block (#ocr): the degrade paths kept
 *  repeating the skeleton verbatim — heading spelled once here, copy varies. */
function HostCaption({ children }: { children: ReactNode }) {
  return (
    <section className="panel">
      <div className="panel-head">
        <h3>Physical headroom — CPU / RAM</h3>
      </div>
      <p className="dim">{children}</p>
    </section>
  );
}

/** The relay's own physical headroom (#54, #45 phase 2): cgroup CPU % and RAM
 *  beside the policy headroom. #69 + ocr round: the states are distinct and
 *  each gets its own honest copy —
 *    · unwired sampler / unreadable cgroup: a machine problem, and ONLY
 *      these (or an older server omitting `host`, whose sole failure mode
 *      was the cgroup) get the cgroup-v2 remediation — reason_kind says
 *      which cause it is;
 *    · no time axis in the window: widening is the fix (both call sites
 *      derive labels from the payload, so empty labels really mean an
 *      empty axis — but a machine-side cause outranks this advice,
 *      widening cannot fix it; a metric note, if any, still rides the
 *      caption as an append — #306 fix-forward);
 *    · axis unparseable / first sample pending / ring holds nothing inside
 *      THIS window: the backend reason says which, no cgroup lecture;
 *    · data with a sampler warning: the charts render and the warning
 *      rides along in its own panel directly above them;
 *    · a metric note (#261/#306): the RAM series fell back to raw
 *      memory.current — informational copy beside the charts AND appended
 *      to the !available and empty-axis captions, NEVER a cgroup cause (a
 *      definition fallback is not a failure; the failure kinds above are
 *      the only ones that earn the lecture).
 *  Never an error state. */
function HostHeadroom({
  host,
  labels,
  winLabel,
}: {
  host?: FedPerfHost;
  labels: string[];
  winLabel: string;
}) {
  const cgroupCause = !host || host.reason_kind === 'unwired' || host.reason_kind === 'sampler';
  if (labels.length === 0 && !cgroupCause) {
    return (
      <HostCaption>
        No time axis in this window (the axis follows fed and local traffic); widen the window
        to see the CPU/RAM headroom.
        {host?.note && (
          <>
            {' '}Metric note: {host.note}
          </>
        )}
      </HostCaption>
    );
  }
  if (!host || !host.available) {
    return (
      <HostCaption>
        {host?.reason ?? 'Host sampling is unavailable on this machine.'}
        {cgroupCause && (
          <>
            {' '}The graphs need cgroup v2 (the Docker default); on other setups point{' '}
            <code>RELAY_CGROUP_PATH</code> at the cgroup directory.
          </>
        )}
        {host?.note && (
          <>
            {' '}Metric note: {host.note}
          </>
        )}
      </HostCaption>
    );
  }
  return (
    <>
      {host.reason && (
        <section className="panel">
          <p className="dim">
            Sampling warning: {host.reason} — the charts show the samples that did land.
          </p>
        </section>
      )}
      {host.note && (
        <section className="panel">
          <p className="dim">Metric note: {host.note}</p>
        </section>
      )}
      <PerfChartPanel
        title={`CPU headroom (${winLabel})`}
        note={
          <span className="dim">
            peak per bucket · percent of one core (&gt;100% = several cores busy) · measures the
            relay container/process only, not the host machine
          </span>
        }
        labels={labels}
        format={(v) => `${v.toFixed(0)}%`}
        series={[{ label: 'CPU %', values: numericSeries(host.cpu_pct) }]}
      />
      <PerfChartPanel
        title={`RAM headroom (${winLabel})`}
        note={
          <span className="dim">
            peak per bucket · {host.mem_limit_bytes
              ? `container limit ${fmtBytes(host.mem_limit_bytes)}`
              : 'no container memory limit set'}{' '}
            · measures the relay container/process only, not the host machine
          </span>
        }
        labels={labels}
        format={fmtBytes}
        series={[{ label: 'RAM', values: numericSeries(host.mem_bytes) }]}
      />
    </>
  );
}

/** One chart panel: head (title + note) over a multi-series LineChart. The
 *  four panels used to repeat this skeleton verbatim (attack scan). */
function PerfChartPanel({
  title,
  note,
  labels,
  format,
  series,
  yMax,
}: {
  title: string;
  note: ReactNode;
  labels: string[];
  format: (v: number) => string;
  series: { label: string; values: number[] }[];
  yMax?: number;
}) {
  return (
    <section className="panel">
      <div className="panel-head">
        <h3>{title}</h3>
        {note}
      </div>
      <LineChart labels={labels} format={format} series={series} legend yMax={yMax} />
    </section>
  );
}
