import type { LiveConnection } from '../api';

type RunningRow = {
  kind: 'running';
  /** React key: the stream id (see splitConnections). */
  key: string;
  stream: LiveConnection;
};

type FoldedRow = {
  kind: 'folded';
  /** React key: the session fold key (unique per folded row by construction). */
  key: string;
  /** Representative row for the who/what/where cells. */
  first: LiveConnection;
  /** How many finished streams this row folds. */
  count: number;
  /** Latest ended_at among the folded streams ("done Xs ago"). */
  endedAt?: string;
};

/** One rendered row of the Active connections panel (ticket #38). */
export type ConnRow = RunningRow | FoldedRow;

/** Fold key for finished rows: user|key|model|endpoint|session|IP — the
 *  grouping key of plan 2026-11-21. NUL separator (see keyTwin in
 *  Dashboard.tsx): these fields are free text, and a '|' join could alias
 *  across fields ("a|b"+"c" vs "a"+"b|c") and merge two different sessions
 *  into one row. */
const foldKey = (c: LiveConnection) =>
  [c.user, c.key, c.model, c.endpoint, c.session ?? '', c.ip ?? ''].join('\u0000');

/**
 * Split the raw per-request connection rows into rendered rows (ticket #38):
 *
 * - Running streams are NEVER folded: one row per live stream, each with its
 *   own elapsed timer. A stream can only run once, so the row count equals
 *   real concurrency — three parallel subagents on one session render as
 *   three rows (the old group-by-session fold collapsed them into one).
 *   Running rows sort newest start first.
 * - Finished streams (60 s memory) keep the fold by session key — one dimmed
 *   `done Xs ago ×N` row per session, exactly as before: it keeps a busy
 *   session visible across tool-call gaps without re-spamming the panel
 *   with one row per turn (the complaint plan 2026-11-21 fixed). Folded
 *   rows follow the running rows, newest last-seen first: a stream that
 *   just finished lands at the TOP of the finished block, adjacent to where
 *   its running row was, instead of jumping from the top of the table to
 *   its bottom (which reads as disappearing and re-inserting far away).
 *
 * React keys come from `key`: running rows are keyed by the stream id,
 * because started_at is second-precision and parallel subagents can start
 * within the same second — it cannot key rows (the old key carried a list
 * index that made it unique; the split must not regress to that).
 */
export function splitConnections(rows: LiveConnection[]): ConnRow[] {
  const running: RunningRow[] = [];
  const folds = new Map<string, FoldedRow>();
  for (const c of rows) {
    if (c.running) {
      running.push({ kind: 'running', key: `r:${c.id}`, stream: c });
      continue;
    }
    const k = foldKey(c);
    const g = folds.get(k);
    if (g) {
      g.count += 1;
      if ((c.ended_at ?? '') > (g.endedAt ?? '')) g.endedAt = c.ended_at;
    } else {
      folds.set(k, { kind: 'folded', key: `f:${k}`, first: c, count: 1, endedAt: c.ended_at });
    }
  }
  // Newest start first. RFC3339 UTC strings compare chronologically; ties
  // (same-second starts — the parallel-subagent case) fall back to the
  // stream id, which the server assigns in increasing start order.
  running.sort((a, b) => {
    const x = a.stream;
    const y = b.stream;
    if (x.started_at !== y.started_at) return x.started_at < y.started_at ? 1 : -1;
    return y.id - x.id;
  });
  // Folded rows: newest last-seen (latest ended_at) first, so a finishing
  // stream's row lands at the top of the finished block — adjacent to where
  // its running row was. RFC3339 UTC strings compare chronologically; ties
  // keep insertion order (Array#sort is stable).
  const folded = [...folds.values()];
  folded.sort((a, b) => {
    const x = a.endedAt ?? '';
    const y = b.endedAt ?? '';
    if (x !== y) return x < y ? 1 : -1;
    return 0;
  });
  return [...running, ...folded];
}
