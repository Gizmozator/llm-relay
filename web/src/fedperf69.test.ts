// Ticket #69 pins: the host headroom block renders the ring's history
// through a transient sampler blip — the sampler's `reason` is a warning
// BESIDE the charts, not a veto that hides days of valid data (the sampler's
// own contract is "the ring keeps its honest gaps"). The JSX wiring the node
// runner cannot execute is source-pinned (same pattern as fedperf54/61).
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
  // fed traffic) — it must caption before anything is claimed about the
  // sampler, so a no-traffic window never reads as "sampling broken".
  const noAxis = page.indexOf('No time axis in this window');
  const unavailable = page.indexOf('Host sampling is unavailable');
  assert.ok(noAxis >= 0 && unavailable >= 0, 'both caption branches must exist');
  assert.ok(noAxis < unavailable, 'the no-axis caption must be checked before availability');
});

test('#69 the API type documents the warning-beside-data contract', () => {
  assert.match(api, /`reason` is a warning/);
  assert.match(api, /available` means there is something to draw/);
});
