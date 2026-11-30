import { useEffect, useState } from 'react';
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
  windowLabel,
  windowToQuery,
} from '../components/ui';
import type { StatsWindow } from '../components/ui';
import { perfHeadline, latencySeries, numericSeries, chartBucketLabel, concurrencyAxisMax, nextShownWindow, linkLatencyCaption } from '../fedperf';
import type { LatencyStat } from '../fedperf';
import type { FedPerfHost } from '../api';

/**
 * Federation performance (admin, hub-side) — how much routing capacity is
 * still free. The engines' occupancy lives on the Dashboard; this page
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
 */
export default function AdminFedPerfPage() {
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
  const [shown, setShown] = useState<{ win: StatsWindow; data: FedPerfStats | null }>({
    win,
    data: null,
  });
  useEffect(() => {
    const next = nextShownWindow(shown, win, perf.data, perf.stale);
    if (next) setShown(next);
  }, [shown, win, perf.data, perf.stale]);
  const winLabel = windowLabel(shown.win);

  return (
    <div className="page">
      <div className="page-head">
        <h2>Federation performance</h2>
        <StatsWindowSelect value={win} onChange={setWin} />
      </div>

      {/* Two stale cases, kept apart (ocr #45, the Fairness/Backends
        pattern): in-flight is NOT a failure — a window switch keeps the
        previous payload on screen while the new one loads, so say
        "Refreshing…"; only an errored refresh may claim the figures are
        from the last successful load. Rendered ABOVE the figures they
        describe (attack scan: below the content, "figures below" pointed
        at nothing). */}
      {perf.stale && perf.data?.role === 'hub' && !perf.error && (
        <p className="dim">Refreshing… the figures below are from the previous load.</p>
      )}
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
    </div>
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
    // showing; it does not depend on peer traffic (only the shared time
    // axis does, hence the empty labels).
    return (
      <>
        <section className="panel">
          <Empty label={`No federation traffic in this window (${winLabel}).`} />
        </section>
        <HostHeadroom host={perf.data.host} labels={[]} winLabel={winLabel} />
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
          return (
            <Card
              key={p.peer_id}
              label={p.peer}
              accent={capSet && h.pct >= 100}
              title={
                capSet
                  ? `${fmtInt(p.requests)} requests ${winLabel} · peak ${p.peak_concurrency}/${perf.max_inflight} concurrent` +
                    ' · the cap is instantaneous, so bucketed charts read at or below it'
                  : `${fmtInt(p.requests)} requests ${winLabel} · peak ${p.peak_concurrency} concurrent · no channel cap configured`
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
                    {p.peak_concurrency} <span className="card-value-sub">peak concurrent</span>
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
            <select
              className="input"
              value={stat}
              onChange={(e) => setStat(e.target.value as LatencyStat)}
            >
              <option value="min">min</option>
              <option value="avg">avg</option>
              <option value="p95">p95</option>
              <option value="max">max</option>
            </select>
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
              <select
                className="input"
                value={linkStat}
                onChange={(e) => setLinkStat(e.target.value as LatencyStat)}
              >
                <option value="min">min</option>
                <option value="avg">avg</option>
                <option value="p95">p95</option>
                <option value="max">max</option>
              </select>
            </label>
          }
          labels={labels}
          format={fmtLatencyMs}
          series={perf.peers.map((p) => ({ label: p.peer, values: latencySeries(p.link_latency, linkStat) }))}
        />
      )}
      <p className="dim footnote">
        Link latency is the WS keepalive <b>pong round-trip</b> on each peer's live tunnel
        channel — the wire cost alone, no request work in it (the request-time view above
        includes generation and queue wait). Samples come from the hub's live ring: a gap
        means no pong landed in that bucket (link down, or history older than the ring).
      </p>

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
        {perf.max_inflight} concurrent per channel, {fmtInt(perf.req_per_min_ceiling)}/min
        sustained per peer) are policy, not physics.
      </p>
    </>
  );
}

/** The relay's own physical headroom (#54, #45 phase 2): cgroup CPU % and RAM
 *  beside the policy headroom. #69: an empty time axis is honest emptiness of
 *  the WINDOW (the axis follows fed traffic), so it captions before anything
 *  is said about the sampler. A transient sampler blip no longer drops the
 *  block — the ring's history still renders and the sampler's `reason` shows
 *  as a warning beside the charts. Only a payload with nothing to draw
 *  (unwired sampler, no samples, unparseable axis) degrades to the caption —
 *  never an error state. */
function HostHeadroom({
  host,
  labels,
  winLabel,
}: {
  host?: FedPerfHost;
  labels: string[];
  winLabel: string;
}) {
  if (labels.length === 0) {
    return (
      <section className="panel">
        <div className="panel-head">
          <h3>Physical headroom — CPU / RAM</h3>
        </div>
        <p className="dim">
          No time axis in this window (the axis follows fed traffic); widen the window to see
          the CPU/RAM headroom.
        </p>
      </section>
    );
  }
  if (!host || !host.available) {
    return (
      <section className="panel">
        <div className="panel-head">
          <h3>Physical headroom — CPU / RAM</h3>
        </div>
        <p className="dim">
          Host sampling is unavailable on this machine{host?.reason ? `: ${host.reason}` : ''}.
          The graphs need cgroup v2 (the Docker default); on other setups point{' '}
          <code>RELAY_CGROUP_PATH</code> at the cgroup directory.
        </p>
      </section>
    );
  }
  return (
    <>
      {host.reason && (
        <p className="dim footnote">
          Sampling warning: {host.reason} — the charts show the samples that did land.
        </p>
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
