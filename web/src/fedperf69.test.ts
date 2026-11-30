// Ticket #69 pins (+ ocr fix round): the host headroom block renders the
// ring's history through a transient sampler blip — the sampler's `reason`
// is a warning BESIDE the charts, not a veto that hides days of valid data
// (the sampler's own contract is "the ring keeps its honest gaps") — and
// the degrade states stay distinct: window-scoped availability, a typed
// reason_kind so only machine-side causes earn the cgroup remediation, and
// one caption skeleton. The JSX wiring the node runner cannot execute is
// source-pinned (same pattern as fedperf54/61).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#69 a sampler warning renders beside the charts, not instead of them', () => {
  // The warning line exists and is gated on the reason alone — it rides the
  // chart branch (the caption branch interpolates `host?.reason` instead).
  assert.match(page, /\{host\.reason && \(/);
  assert.match(page, /Sampling warning: \{host\.reason\}/);
  assert.match(page, /the charts show the samples that did land/);
});

test('#69 the empty-window caption precedes the sampler verdict', () => {
  // An empty time axis is honest emptiness of the WINDOW (the axis follows
  // fed AND local rows) — it must caption before anything is claimed about
  // the sampler, so a no-traffic window never reads as "sampling broken".
  const noAxis = page.indexOf('No time axis in this window');
  const unavailable = page.indexOf('Host sampling is unavailable');
  assert.ok(noAxis >= 0 && unavailable >= 0, 'both caption branches must exist');
  assert.ok(noAxis < unavailable, 'the no-axis caption must be checked before availability');
});

test('#69 the API type documents the warning-beside-data contract', () => {
  assert.match(api, /`reason` is a warning/);
  assert.match(api, /available` means there is something to draw/);
  // Window-scoped honesty (ocr): availability is about THIS window, not
  // the ring's mere existence.
  assert.match(api, /INSIDE this window's axis/);
});

// ---- ocr fix round: distinct states, typed cause, honest call sites ----

test('#ocr the cgroup remediation is gated on the machine-side reason kinds', () => {
  // "first sample pending" / "axis could not be parsed" / "nothing inside
  // this window" must NOT be answered with a cgroup-v2 lecture; only an
  // unwired sampler or an unreadable cgroup is a machine cause (and an
  // older server omitting `host` entirely).
  assert.match(page, /!host \|\| host\.reason_kind === 'unwired' \|\| host\.reason_kind === 'sampler'/);
  assert.match(api, /reason_kind\?: string \| null/);
});

test('#ocr the no-peers call site derives labels from the payload axis', () => {
  // The axis follows fed AND local rows — hard-coding labels={[]} there
  // hid real CPU/RAM history behind a "no time axis" caption.
  assert.match(page, /perf\.data\.buckets\.map\(/);
  assert.doesNotMatch(page, /labels=\{\[\]\}/);
  assert.match(page, /fed and local traffic/);
});

test('#ocr one caption skeleton, heading spelled exactly once', () => {
  assert.match(page, /function HostCaption/);
  assert.equal(
    (page.match(/Physical headroom — CPU \/ RAM/g) || []).length,
    1,
    'the heading must live only in HostCaption',
  );
});

test('#ocr the warning rides in a panel, not a bare under-panel footnote', () => {
  // .footnote is an under-panel style — as a bare sibling between panels
  // it read as a dangling footnote of the chart ABOVE it.
  assert.doesNotMatch(page, /className="dim footnote">\s*Sampling warning/);
  assert.match(page, /<section className="panel">\s*<p className="dim">\s*Sampling warning/);
});
