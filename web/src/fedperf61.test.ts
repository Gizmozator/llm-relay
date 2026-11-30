// Ticket #61 pins: sparse-series visibility + the link-latency "collecting
// history" caption. The pure rules live in pointdensity.ts and fedperf.ts and
// are unit-tested here; the JSX wiring the node runner cannot execute is
// source-pinned (same pattern as fedperf54.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { pointRadii, SPARSE_MAX_POINTS } from './pointdensity.ts';
import { linkLatencyCaption, windowIncludesPresent } from './fedperf.ts';
import type { FedPerfLatency } from './api.ts';

const bucket: FedPerfLatency = { min: 1, avg: 2, p95: 3, max: 4, n: 1 };
const gaps = (n: number) => Array<FedPerfLatency | null>(n).fill(null);

// ---- sparse-series visibility (pointdensity.ts) ----

test('#61 sparse series get visible points (sparse → points on)', () => {
  // A fresh-restart ring: one sample in a 168-bucket week axis.
  const fresh = Array(168).fill(NaN);
  fresh[167] = 42;
  assert.deepEqual(pointRadii([fresh]), [2.5, 4]);
  // A few samples, NaN gaps between them: still sparse — gaps do not count.
  assert.deepEqual(pointRadii([[1, NaN, 2, NaN, 3]]), [2.5, 4]);
  // Several series: the DENSEST decides — one dense series keeps the
  // line-only look for the whole chart.
  assert.deepEqual(pointRadii([Array(5).fill(1), Array(100).fill(1)]), [0, 3]);
});

test('#61 dense series keep the line-only look (dense → points off)', () => {
  const dense = Array(SPARSE_MAX_POINTS).fill(1);
  assert.deepEqual(pointRadii([dense]), [0, 3]); // exactly at the threshold
  assert.deepEqual(pointRadii([Array(1000).fill(1)]), [0, 3]);
  // One below the threshold is sparse (the boundary is "< 30").
  assert.deepEqual(pointRadii([Array(SPARSE_MAX_POINTS - 1).fill(1)]), [2.5, 4]);
});

test('#61 an all-gap or empty chart keeps the line-only radii (nothing to draw)', () => {
  assert.deepEqual(pointRadii([]), [0, 3]);
  assert.deepEqual(pointRadii([[], Array(50).fill(NaN)]), [0, 3]);
});

test('#61 review: pointRadii survives non-array input (API drift → dense look, no throw)', () => {
  const dense: [number, number] = [0, 3];
  assert.deepEqual(pointRadii(undefined as unknown as number[][]), dense);
  assert.deepEqual(pointRadii(null as unknown as number[][]), dense);
  assert.deepEqual(pointRadii('nope' as unknown as number[][]), dense);
});

// ---- link-latency collecting caption (fedperf.ts) ----

test('#61 caption appears when tunnels are live but no samples exist yet', () => {
  const peers = [
    { link_live: true, link_latency: gaps(168) },
    { link_live: false, link_latency: gaps(168) },
  ];
  // Rolling window (days=…, all=1): the server reports an empty `until`.
  const caption = linkLatencyCaption(peers, '');
  assert.ok(caption, 'expected a caption string');
  assert.match(caption, /restart/);
  assert.match(caption, /sampled every 20 s/);
  // Honest cadence copy (#61 review): the page does not poll, so it must
  // not promise samples "arrive" — it says reload updates the view.
  assert.match(caption, /reload to update/);
});

test('#61 review: caption only for present-inclusive windows', () => {
  const live = [{ link_live: true, link_latency: gaps(168) }];
  const now = Date.parse('2026-11-30T12:00:00Z');
  // Past calendar month (ends before now): the ring simply does not reach
  // that far back — claiming "history begins after the last restart" lies.
  assert.equal(linkLatencyCaption(live, '2026-10-31T23:59:59Z', now), null);
  // Past ISO week: same.
  assert.equal(linkLatencyCaption(live, '2026-11-22T00:00:00Z', now), null);
  // Current month/week end in the future → present-inclusive → caption.
  assert.ok(linkLatencyCaption(live, '2026-12-01T00:00:00Z', now));
  // Missing or unparseable `until` (API drift): never claim what we cannot
  // prove — no caption.
  assert.equal(linkLatencyCaption(live, undefined, now), null);
  assert.equal(linkLatencyCaption(live, 'not-a-date', now), null);
  // windowIncludesPresent is the gate on its own (mutation-check target).
  assert.equal(windowIncludesPresent('', now), true);
  assert.equal(windowIncludesPresent('2026-10-31T23:59:59Z', now), false);
  assert.equal(windowIncludesPresent('2026-12-01T00:00:00Z', now), true);
  assert.equal(windowIncludesPresent(undefined, now), false);
  assert.equal(windowIncludesPresent('garbage', now), false);
});

test('#61 no caption once a sample lands, or when no tunnel is live', () => {
  // First pong arrives → the chart (with its sparse points) takes over.
  assert.equal(linkLatencyCaption([{ link_live: true, link_latency: [...gaps(3), bucket] }], ''), null);
  // No live tunnel: the existing gap footnote is the honest explanation.
  assert.equal(linkLatencyCaption([{ link_live: false, link_latency: gaps(5) }], ''), null);
  // Older server omitting link_live (API drift): caption never fires.
  assert.equal(linkLatencyCaption([{ link_latency: gaps(5) }], ''), null);
  // No peers at all (the page shows the no-traffic banner instead).
  assert.equal(linkLatencyCaption([], ''), null);
  // A present-but-null series (API drift) counts as no samples: the
  // collecting caption, not a crash.
  assert.ok(linkLatencyCaption([{ link_live: true, link_latency: null }], ''));
});

// ---- JSX wiring (source pins) ----

const lineChart = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');
const page = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#61 LineChart applies the sparse rule to multi-series datasets', () => {
  assert.match(lineChart, /from '\.\.\/pointdensity'/);
  assert.match(lineChart, /pointRadii\(/);
  // The radii ride the dataset definition — no hardcoded pointRadius: 0 left.
  assert.match(lineChart, /pointRadius: radius/);
  assert.doesNotMatch(lineChart, /pointRadius: 0,/);
  // The in-place update path refreshes them with the data.
  assert.match(lineChart, /datasets\[i\]\.pointRadius = r/);
});

test('#61 the page degrades the link-latency chart to the caption', () => {
  // The gate rides the payload's own window (present-inclusive only).
  assert.match(page, /linkLatencyCaption\(perf\.peers, perf\.until\)/);
  assert.match(page, /\{linkCaption \?/);
  assert.match(page, /\{linkCaption\}/);
});

test('#61 the API type carries link_live (optional for drift)', () => {
  assert.match(api, /link_live\?: boolean/);
});
