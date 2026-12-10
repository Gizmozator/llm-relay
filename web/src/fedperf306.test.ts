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
