// Ticket #306: the #261 degraded-memory caption must never become a
// reason_kind=sampler misdiagnosis again. The post-split contract: the API
// carries the fallback caption on its own `note` field (not a failure
// reason/kind), and the page renders it as an informational panel — the
// cgroup remediation stays gated on the unwired/sampler kinds alone, which
// a healthy-but-degraded sampler can no longer reach. The first test is the
// invariant guard (it passes pre-fix by design: the gate must NOT grow a
// note term); the other two are the fail-first proof that the note channel
// is absent pre-fix. Source-pinned like fedperf69 (node cannot run the JSX).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#306 the cgroupCause gate reads only failure kinds — never the note', () => {
  const line = page.match(/const cgroupCause = .*/)?.[0] ?? '';
  assert.ok(line.length > 0, 'the cgroupCause gate must exist');
  assert.match(line, /reason_kind === 'unwired'/);
  assert.match(line, /reason_kind === 'sampler'/);
  assert.doesNotMatch(line, /note/, 'the note field must never feed cgroupCause (#306)');
});

test('#306 the note rides as its own informational panel, not the warning', () => {
  assert.match(page, /\{host\.note && \(/);
  assert.match(page, /Metric note: \{host\.note\}/);
});

test('#306 the API type declares note as optional and failure-free', () => {
  assert.match(api, /note\?: string \| null/);
});

// --- fix-forward pair (#306 OCR finding F1 + reviewer finding 2) ---
// Test 4 is the fail-first proof for the empty-axis note drop: the
// early-return branch must carry the note append (RED at 282e7a52, where
// the branch returns before any note renders). Scoped slice on purpose —
// a page-wide regex would false-green on the !available append below.
// Test 5 is the reviewer finding 2 guard (GREEN pre-fix by design, like
// the invariant guard above): the !available caption's note append must
// never be deletable in silence again.
test('#306 the empty-axis caption keeps the metric note riding beside it', () => {
  const start = page.indexOf('if (labels.length === 0 && !cgroupCause)');
  const end = page.indexOf('if (!host || !host.available)', start);
  assert.ok(start >= 0 && end > start, 'the axis early-return branch must exist');
  const branch = page.slice(start, end);
  assert.match(branch, /host\?\.note/, 'the empty-axis branch must render the note (#306 F1)');
  assert.match(branch, /Metric note: \{host\.note\}/);
});

test('#306 the unavailable caption keeps its note append', () => {
  const start = page.indexOf('if (!host || !host.available)');
  const end = page.indexOf('</HostCaption>', start);
  assert.ok(start >= 0 && end > start, 'the !available caption branch must exist');
  const branch = page.slice(start, end);
  assert.match(branch, /\{host\?\.note && \(/);
  assert.match(branch, /Metric note: \{host\.note\}/);
});
