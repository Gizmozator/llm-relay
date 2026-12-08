/**
 * The accessible name for a line chart (#191).
 *
 * A `<canvas>` is a bitmap: Chart.js paints the series into it and nothing
 * else is in the document, so a screen reader announces an empty element — and
 * Chart.js tooltips are pointer-driven, so a keyboard user cannot reach a
 * single data point. The fix is a sentence generated from the SAME arrays the
 * chart is about to draw.
 *
 * Truthfulness is the whole contract, because the reader cannot check the
 * picture:
 *  - the window is the first and last label of the series that is plotted, not
 *    a window the caller recomputed from its own `days=` select;
 *  - the total is the sum of the plotted values, and a value Chart.js cannot
 *    plot (NaN/Infinity — it draws a gap there) is left out of the total and
 *    can never be the peak;
 *  - the peak is a real point of a real series, and it is only given a label
 *    when that index HAS one;
 *  - an empty series says "no data points" instead of "total 0", which would
 *    read as a measured zero.
 * A summary that disagrees with the visible axis is worse than none: it is a
 * confident false statement about a chart the reader cannot see.
 *
 * Deliberately a summary and a short trailing list, not a data table: this does
 * NOT make the chart keyboard-navigable, and nothing here should be described
 * as if it did.
 */

/** One plotted line: its legend label and its values, index-aligned with the
 *  chart's `labels`. */
export interface ChartSeries {
  label: string;
  values: number[];
}

export interface ChartSummaryInput {
  /** The x-axis labels, in the order the chart plots them. */
  labels: string[];
  /** Single-series mode: the plotted values. */
  values?: number[];
  /** Multi-series mode: when non-empty it replaces `values`. */
  series?: ChartSeries[];
  /** Single-series dataset label — the metric name the summary leads with. */
  label?: string;
  /** The chart's own value formatter, so the spoken figures read exactly like
   *  the y-axis ticks and the tooltips. */
  format: (v: number) => string;
}

/** One entry of the visually-hidden trailing list. */
export interface ChartPoint {
  /** The point's x label; '' when the series has no label at that index. */
  label: string;
  /** The formatted value; '—' for a value the chart cannot plot (the same gap
   *  marker the tooltip uses). */
  text: string;
}

export interface ChartSummary {
  /** The generated `aria-label` for the canvas. */
  label: string;
  /** Trailing points of a single series, oldest first. Empty in multi-series
   *  mode, where a per-point list would be one long column of numbers with no
   *  way to say which line each came from. */
  points: ChartPoint[];
}

/** How many trailing points the hidden list reads out: enough to hear where
 *  the line sits now without turning the whole series into a wall of speech. */
export const RECENT_POINTS = 5;

/** A value Chart.js can actually plot. It draws a gap for anything else, so
 *  the summary must not count it. */
function plottable(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v);
}

/** The same multi-series rule LineChart uses to pick its datasets, and the
 *  same non-array guard (#141): a payload that lost a `values` array plots
 *  nothing, so it must summarize as nothing rather than throw. */
function datasetsOf(input: ChartSummaryInput): ChartSeries[] {
  const { series, values, label } = input;
  if (series && series.length > 0) {
    return series.map((s) => ({ label: s.label, values: Array.isArray(s.values) ? s.values : [] }));
  }
  return [{ label: label ?? '', values: Array.isArray(values) ? values : [] }];
}

function filled(s: string | undefined): s is string {
  return typeof s === 'string' && s !== '';
}

/** "14:00 to 14:55" — the span the plotted labels actually cover. Empty when
 *  either end has no label: a window with an invented end is the false
 *  statement this file exists to prevent. */
function windowText(labels: string[]): string {
  const first = labels[0];
  const last = labels[labels.length - 1];
  if (!filled(first) || !filled(last)) return '';
  return labels.length === 1 ? first : `${first} to ${last}`;
}

/** The highest plottable point of one series; a tie resolves to the earliest
 *  point, so the answer is deterministic rather than "whichever came first". */
function peakOf(values: number[]): { value: number; index: number } | null {
  let best: { value: number; index: number } | null = null;
  values.forEach((v, i) => {
    if (!plottable(v)) return;
    if (best === null || v > best.value) best = { value: v, index: i };
  });
  return best;
}

/** " at 14:32" when the index has a label, '' when it does not: guessing an x
 *  value the series never had is exactly the false statement this file exists
 *  to avoid. */
function atText(labels: string[], index: number): string {
  const l = labels[index];
  return l === undefined || l === '' ? '' : ` at ${l}`;
}

/**
 * `chartSummary({ labels, values, series, label, format })` — the sentence a
 * screen reader gets for one chart, plus the trailing points for the hidden
 * list. Pure: same inputs, same output, no clock, and no formatting of its own
 * beyond the `format` callback it is handed.
 */
export function chartSummary(input: ChartSummaryInput): ChartSummary {
  const { labels, format } = input;
  const datasets = datasetsOf(input);
  const metric = (input.label ?? '').trim();
  const head = metric === '' ? 'Line chart' : metric;
  const win = windowText(labels);
  const span = win === '' ? '.' : ` — ${win}.`;

  // --- single series: metric, window, total, peak, and the last few points.
  if (datasets.length === 1) {
    const values = datasets[0].values;
    const start = Math.max(0, values.length - RECENT_POINTS);
    const points: ChartPoint[] = values.slice(start).map((v, i) => ({
      label: labels[start + i] ?? '',
      text: plottable(v) ? format(v) : '—',
    }));
    const kept = values.filter(plottable);
    const peak = peakOf(values);
    if (kept.length === 0 || peak === null) return { label: `${head}${span} No data points.`, points };
    // A sum that overflowed is not a figure to read out; the peak still is.
    const total = kept.reduce((s, v) => s + v, 0);
    const totalText = Number.isFinite(total) ? ` Total ${format(total)}.` : '';
    return {
      label: `${head}${span}${totalText} Peak ${format(peak.value)}${atText(labels, peak.index)}.`,
      points,
    };
  }

  // --- multi series: a total across lines is not a figure anyone can use
  // (summing twelve utilization curves would invent a number the axis never
  // shows), so the summary names the count, the span, and the one highest
  // point across every line.
  let best: { series: string; value: number; index: number } | null = null;
  for (const s of datasets) {
    const p = peakOf(s.values);
    if (p === null) continue;
    if (best === null || p.value > best.value) best = { series: s.label, value: p.value, index: p.index };
  }
  if (best === null) return { label: `${head}${span} No data points.`, points: [] };
  const who = best.series === '' ? '' : `${best.series}, `;
  return {
    label:
      `${head}${span} ${datasets.length} series.` +
      ` Highest: ${who}${format(best.value)}${atText(labels, best.index)}.`,
    points: [],
  };
}
