// Node's built-in test runner over the pure Active-connections split
// (Node ≥ 23.6 strips the types natively): run with `node --test
// "web/src/**/*.test.ts"`. Kept out of the vite bundle and the tsc pass (no
// @types/node here); the logic it pins is exactly what Dashboard.tsx renders
// (ticket #38: one row per running stream, finished rows folded per session).
import test from 'node:test';
import assert from 'node:assert/strict';
import { splitConnections } from './dashboardConnections.ts';
import type { LiveConnection } from '../api';

const conn = (over: Partial<LiveConnection> = {}): LiveConnection => ({
  id: 0,
  user: 'alice',
  key: 'cli',
  model: 'test-model',
  endpoint: 'chat',
  session: 'sess-1',
  ip: '10.0.0.5',
  streaming: true,
  running: true,
  started_at: '2026-11-27T10:00:00Z',
  seconds: 10,
  ...over,
});

test('running streams are never folded: 3 parallel subagents → 3 rows', () => {
  // Same user/key/model/endpoint/session/IP AND same started_at — the
  // exact opencode-with-2-subagents case the old session fold collapsed
  // into one `×3` row.
  const rows = splitConnections([conn({ id: 1 }), conn({ id: 2 }), conn({ id: 3 })]);
  assert.equal(rows.length, 3);
  assert.ok(rows.every((r) => r.kind === 'running'));
  // Keys are the stream ids — distinct even though every other field is
  // identical (started_at is second-precision and cannot key these).
  assert.deepEqual(
    [...new Set(rows.map((r) => r.key))].sort(),
    ['r:1', 'r:2', 'r:3'],
  );
});

test('running rows sort newest start first; same-second ties break by id', () => {
  const rows = splitConnections([
    conn({ id: 1, started_at: '2026-11-27T10:00:00Z' }),
    conn({ id: 2, started_at: '2026-11-27T10:00:30Z' }),
    conn({ id: 3, started_at: '2026-11-27T10:00:00Z' }),
  ]);
  assert.deepEqual(rows.map((r) => r.key), ['r:2', 'r:3', 'r:1']);
});

test('finished streams of one session fold into one ×N row', () => {
  // The plan 2026-11-21 constraint, kept: a busy session's finished turns
  // stay ONE dimmed row (the panel must not re-spam per-request rows).
  const rows = splitConnections([
    conn({ id: 1, running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 2, running: false, ended_at: '2026-11-27T10:00:12Z' }),
    conn({ id: 3, running: false, ended_at: '2026-11-27T10:00:09Z' }),
  ]);
  assert.equal(rows.length, 1);
  const row = rows[0];
  if (row.kind !== 'folded') assert.fail('expected a folded row');
  assert.equal(row.count, 3);
  assert.equal(row.endedAt, '2026-11-27T10:00:12Z'); // latest end drives "done Xs ago"
});

test('finished rows of different sessions (or IPs) stay separate rows', () => {
  const rows = splitConnections([
    conn({ id: 1, session: 'sess-1', running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 2, session: 'sess-2', running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 3, session: 'sess-1', ip: '10.0.0.6', running: false, ended_at: '2026-11-27T10:00:05Z' }),
  ]);
  assert.equal(rows.length, 3);
});

test('fold key parts cannot alias across fields', () => {
  // A '|' join would merge these two different sessions; the NUL join must
  // not (the old groupConnections guard, preserved by the split).
  const rows = splitConnections([
    conn({ id: 1, user: 'a|b', session: 'c', running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 2, user: 'a', session: 'b|c', running: false, ended_at: '2026-11-27T10:00:05Z' }),
  ]);
  assert.equal(rows.length, 2);
});

test('mixed payload: running rows first, folded rows after (newest last-seen first)', () => {
  // Payload order is the server's: oldest start first.
  const rows = splitConnections([
    conn({ id: 1, running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 2, started_at: '2026-11-27T10:00:01Z' }),
    conn({ id: 3, running: false, ended_at: '2026-11-27T10:00:07Z' }),
    conn({ id: 4, started_at: '2026-11-27T10:00:02Z' }),
    conn({ id: 5, session: 'sess-2', running: false, ended_at: '2026-11-27T10:00:09Z' }),
  ]);
  assert.equal(rows.length, 4); // 2 running + 2 folded (ids 1+3 one session, id 5 another)
  assert.deepEqual(rows.map((r) => [r.kind, r.key]).slice(0, 2), [
    ['running', 'r:4'],
    ['running', 'r:2'],
  ]);
  const f1 = rows[2];
  const f2 = rows[3];
  if (f1.kind !== 'folded' || f2.kind !== 'folded') assert.fail('expected the folded rows last');
  assert.equal(f1.count, 1); // sess-2: newest last-seen (10:00:09) heads the finished block
  assert.equal(f2.count, 2); // sess-1 (latest end 10:00:07) follows
});

test('folded rows order newest last-seen first (a finishing row stays near the top)', () => {
  // Ordering continuity: a stream that just finished must land at the TOP of
  // the finished block — adjacent to where its running row was — not jump
  // to the table bottom (payload insertion order would do exactly that).
  // The fold sorts by its LATEST activity, not its first-seen row.
  const rows = splitConnections([
    conn({ id: 1, session: 'sess-a', running: false, ended_at: '2026-11-27T10:00:01Z' }),
    conn({ id: 2, session: 'sess-b', running: false, ended_at: '2026-11-27T10:00:09Z' }),
    conn({ id: 3, session: 'sess-c', running: false, ended_at: '2026-11-27T10:00:05Z' }),
    conn({ id: 4, session: 'sess-a', running: false, ended_at: '2026-11-27T10:00:12Z' }),
  ]);
  assert.equal(rows.length, 3);
  assert.deepEqual(rows.map((r) => (r.kind === 'folded' ? r.first.session : '?')), [
    'sess-a', // its latest end (10:00:12) is the newest activity
    'sess-b',
    'sess-c',
  ]);
});
