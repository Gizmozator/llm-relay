// Source-level pins for ticket #54 (fed perf link latency + physical
// headroom): the chart wiring lives in JSX the node test runner cannot
// execute, so these read the page source and fail when an invariant
// disappears (same pattern as hardening.test.ts). The pure siblings
// (numericSeries, latencySeries gap math) are unit-tested in fedperf.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#54 the old latency chart is relabeled "Request latency" (neither chart lies)', () => {
  assert.match(page, /Request latency — fed-served vs local/);
  // The bare "Latency — fed-served vs local" title (which claimed to be
  // link latency while plotting request time) must be gone.
  assert.doesNotMatch(page, /title=\{`Latency — fed-served/);
});

test('#54 a Link latency (ms) chart exists, fed by the per-peer link_latency series', () => {
  assert.match(page, /Link latency \(ms\)/);
  assert.match(page, /latencySeries\(p\.link_latency/);
});

test('#54 CPU and RAM headroom charts exist and caption their scope', () => {
  assert.match(page, /CPU headroom/);
  assert.match(page, /RAM headroom/);
  // The caption must say what is measured: the container/process, not the host.
  assert.match(page, /relay container\/process only/);
  assert.match(page, /numericSeries\(host\.cpu_pct\)/);
  assert.match(page, /numericSeries\(host\.mem_bytes\)/);
});

test('#54 headroom degrades to a caption when the sampler cannot read the cgroup', () => {
  // Unavailable (or an older server that omits `host` entirely) renders an
  // explanation, not a chart and not an error state.
  assert.match(page, /!host \|\| !host\.available/);
  assert.match(page, /Host sampling is unavailable/);
  assert.match(page, /RELAY_CGROUP_PATH/);
  // Empty time axis (no fed traffic in the window) is also a caption path.
  assert.match(page, /No time axis in this window/);
});

test('#54 the API types carry the new payload fields', () => {
  assert.match(api, /link_latency: \(FedPerfLatency \| null\)\[\]/);
  assert.match(api, /interface FedPerfHost/);
  assert.match(api, /cpu_pct: \(number \| null\)\[\]/);
  assert.match(api, /mem_bytes: \(number \| null\)\[\]/);
  // Optional on the hub payload: an older server omitting it must typecheck.
  assert.match(api, /host\?: FedPerfHost/);
});
