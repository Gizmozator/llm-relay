import { useState } from 'react';
import { api } from '../api';
import type { FedPerfStats } from '../api';
import { useLoad } from '../useLoad';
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
import { perfHeadline, latencySeries, chartBucketLabel } from '../fedperf';
import type { LatencyStat } from '../fedperf';

/**
 * Federation performance (admin, hub-side) — how much routing capacity is
 * still free. The engines' occupancy lives on the Dashboard; this page
 * covers the relay's own routing layer and the fed tunnels: per-peer
 * concurrency against the per-channel MaxInflight cap, request rate against
 * the server-configured sustained ceiling, latency (fed-served vs local overlaid) and
 * an estimated bandwidth series. Everything is reconstructed from existing
 * usage rows (GET /api/admin/federation/perf), so it reads retroactively.
 *
 * The headline per peer: "peak used X% of the routing ceiling (N×
 * headroom)" — the honest reading is the peak SIMULTANEOUS count (the cap
 * counts requests, not busy time). The streamed-latency caveat: latency_ms
 * for a streamed request is the full stream wall time including queue wait,
 * so the fed-vs-local p95 gap is effectively the WAN+tunnel cost. The server
 * downsamples adaptively (minute ≤ 24 h, hour ≤ 31 d, day beyond) so a
 * year-long window ships hundreds of buckets, not tens of thousands; the
 * payload's `bucket` drives both the axis labels and the averaging copy.
 */
export default function AdminFedPerfPage() {
  const [win, setWin] = useState<StatsWindow>({ kind: 'days', days: 7 });
  const [stat, setStat] = useState<LatencyStat>('p95');
  const perf = useLoad(() => api.fedAdminPerf(windowToQuery(win)), [win]);
  const winLabel = windowLabel(win);

  return (
    <div className="page">
      <div className="page-head">
        <h2>Federation performance</h2>
        <StatsWindowSelect value={win} onChange={setWin} />
      </div>

      {perf.loading && !perf.data ? (
        <Loading />
      ) : !perf.data ? (
        <Banner>{perf.error ?? 'Could not load federation performance.'}</Banner>
      ) : perf.data.role !== 'hub' ? (
        <section className="panel">
          <Empty label={`This instance is ${perf.data.role} — the performance view reads the hub's peer channels.`} />
        </section>
      ) : perf.data.peers.length === 0 ? (
        <section className="panel">
          <Empty label={`No federation traffic in this window (${winLabel}).`} />
        </section>
      ) : (
        <Body perf={perf.data} winLabel={winLabel} stat={stat} setStat={setStat} />
      )}

      {/* Two stale cases, kept apart (ocr #45, the Fairness/Backends pattern):
          in-flight is NOT a failure — a window switch keeps the previous
          payload on screen while the new one loads, so say "Refreshing…";
          only an errored refresh may claim the figures are from the last
          successful load. */}
      {perf.stale && perf.data?.role === 'hub' && !perf.error && (
        <p className="dim">Refreshing… figures below are from the previous load.</p>
      )}
      {perf.stale && perf.data?.role === 'hub' && perf.error && (
        <Banner kind="info">Refresh failed — figures are from the last successful load. {perf.error}</Banner>
      )}
    </div>
  );
}

/** The four charts + the per-peer headline cards, from one hub payload. */
function Body({
  perf,
  winLabel,
  stat,
  setStat,
}: {
  perf: Extract<FedPerfStats, { role: 'hub' }>;
  winLabel: string;
  stat: LatencyStat;
  setStat: (s: LatencyStat) => void;
}) {
  // Date-aware labels (ocr #45): hour/day axes repeat HH:MM daily otherwise.
  const labels = perf.buckets.map((b) => chartBucketLabel(perf.bucket, b));
  // The reconstructed count includes queue wait, so an over-cap excursion is
  // possible and IS the signal — the cap floors the axis, never clips it.
  const concYMax = Math.max(perf.max_inflight, ...perf.peers.map((p) => p.peak_concurrency));
  return (
    <>
      <div className="cards">
        {perf.peers.map((p) => {
          const h = perfHeadline(p.peak_concurrency, perf.max_inflight);
          return (
            <Card
              key={p.peer_id}
              label={p.peer}
              accent={h.pct >= 100}
              title={`${fmtInt(p.requests)} requests ${winLabel} · peak ${p.peak_concurrency}/${perf.max_inflight} concurrent`
                + ' · the cap is instantaneous, so bucketed charts read at or below it'}
              value={
                <>
                  {h.pct}% <span className="card-value-sub">of ceiling</span>
                  <div className="card-value-sub">
                    {h.headroom === null ? '∞×' : `${h.headroom}×`} headroom
                  </div>
                </>
              }
            />
          );
        })}
      </div>

      <section className="panel">
        <div className="panel-head">
          <h3>Concurrency vs the channel cap ({winLabel})</h3>
          <span className="dim">
            simultaneous in-flight requests per peer · channel cap {perf.max_inflight}
            {concYMax > perf.max_inflight &&
              ` · axis raised to ${concYMax}: a reconstructed count may exceed the cap (queue wait included) — the excursion is the signal`}
          </span>
        </div>
        <LineChart
          labels={labels}
          values={[]}
          label=""
          format={(v) => fmtInt(v)}
          series={perf.peers.map((p) => ({ label: p.peer, values: p.concurrency }))}
          legend
          yMax={concYMax}
        />
      </section>

      <section className="panel">
        <div className="panel-head">
          <h3>Request rate ({winLabel})</h3>
          <span className="dim">
            requests/min per peer · sustained ceiling {fmtInt(perf.req_per_min_ceiling)}/min
            ({fmtInt(perf.req_per_min_ceiling / 60)}/s, as configured server-side)
            {perf.bucket !== 'minute' && ` · ${perf.bucket} buckets show the ${perf.bucket}’s average`}
          </span>
        </div>
        <LineChart
          labels={labels}
          values={[]}
          label=""
          format={(v) => fmtInt(v)}
          series={perf.peers.map((p) => ({ label: p.peer, values: p.req_per_min }))}
          legend
        />
      </section>

      <section className="panel">
        <div className="panel-head">
          <h3>Latency — fed-served vs local ({winLabel})</h3>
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
        </div>
        <LineChart
          labels={labels}
          values={[]}
          label=""
          format={fmtLatencyMs}
          series={[
            ...perf.peers.map((p) => ({ label: `${p.peer} (fed)`, values: latencySeries(p.latency, stat) })),
            { label: 'local', values: latencySeries(perf.local_latency, stat) },
          ]}
          legend
        />
      </section>

      <section className="panel">
        <div className="panel-head">
          <h3>Estimated tunnel bandwidth ({winLabel})</h3>
          <span className="dim">tokens × ~4 B plus base64 overhead — an estimate, not a wire counter</span>
        </div>
        <LineChart
          labels={labels}
          values={[]}
          label=""
          format={fmtBytes}
          series={perf.peers.map((p) => ({ label: p.peer, values: p.bandwidth_bytes }))}
          legend
        />
      </section>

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
