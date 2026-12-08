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
 *    read as a measured zero — and it lists no points either, because a list
 *    of gap markers right after that sentence contradicts it (#211);
 *  - the shape of the sentence follows the plot mode the caller drew in, not
 *    how many datasets the payload happens to hold: a chart drawn from `series`
 *    is a set of lines, and summing one of them (a percent of one core, a
 *    busy-% curve) invents a figure the axis never shows (#211).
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
  /**
   * The plot mode the caller actually drew in: `true` when it renders one line
   * per `series` entry, however many there are. LineChart computes this flag to
   * pick its datasets and hands it over, because the summary must branch on the
   * SAME fact the drawing side used (#211): branching on the dataset count put a
   * one-entry `series` array on the single-series path, where its values were
   * summed into a `Total` the axis never shows. Defaults to LineChart's own rule
   * (`series` non-empty) for callers that have no chart to ask.
   */
  multi?: boolean;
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
  /** Trailing points of a single series, oldest first. Empty when the chart
   *  draws more than one line, where a per-point list would be one long column
   *  of numbers with no way to say which line each came from, and empty when
   *  nothing was plotted at all (#211). */
  points: ChartPoint[];
  /** The accessible name for that list (#211): a bare list announces only
   *  "list, N items", which says neither what the numbers measure nor that they
   *  are the tail of the line the canvas just summarized. '' when `points` is
   *  empty, so nothing names a list that is not there. */
  listLabel: string;
}

/** How many trailing points the hidden list reads out: enough to hear where
 *  the line sits now without turning the whole series into a wall of speech. */
export const RECENT_POINTS = 5;

/** A value Chart.js can actually plot. It draws a gap for anything else, so
 *  the summary must not count it. */
function plottable(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v);
}

/** The lines the chart is drawing, and the mode it is drawing them in — the
 *  same multi-series rule LineChart uses to pick its datasets, and the same
 *  non-array guard (#141): a payload that lost a `values` array (or a label)
 *  plots nothing, so it must summarize as nothing rather than throw. */
function datasetsOf(input: ChartSummaryInput): { datasets: ChartSeries[]; seriesMode: boolean } {
  const { series, values, label, multi } = input;
  if (multi !== false && Array.isArray(series) && series.length > 0) {
    return {
      seriesMode: true,
      datasets: series.map((s) => ({
        label: typeof s.label === 'string' ? s.label : '',
        values: Array.isArray(s.values) ? s.values : [],
      })),
    };
  }
  return {
    seriesMode: false,
    datasets: [
      {
        label: typeof label === 'string' ? label : '',
        values: Array.isArray(values) ? values : [],
      },
    ],
  };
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

/** The hidden list's name (#211). Both counts come from the data in front of it,
 *  so the wording cannot drift from `RECENT_POINTS` the way a hard-coded "last 5
 *  points" would, and a series shorter than the window is named as the whole
 *  series instead of promising points that were never drawn. */
function listName(head: string, shown: number, total: number): string {
  if (shown <= 0) return '';
  return shown === total
    ? `${head} — all ${shown} points`
    : `${head} — last ${shown} of ${total} points`;
}

/** What the sentence leads with (#218): the precedence in ONE place — the
 *  caller's metric name, else the lone drawn line's own legend name, else
 *  the neutral fallback. Three sites used to carry their own copies of
 *  these terms, and a wording change could drift between the shapes. */
function headFor(metric: string, seriesLabel?: string): string {
  if (metric !== '') return metric;
  const only = seriesLabel === undefined ? '' : seriesLabel.trim();
  return only !== '' ? only : 'Line chart';
}

/**
 * The sentence for a chart drawing exactly one line: the window, the peak, and
 * the trailing points. `summed` says whether a total is a figure the window
 * really holds — a count or a cost summed over the buckets is, a percent of one
 * core or a busy-% curve is not — and only the caller knows which it drew.
 * #211: the dataset count was used as if it knew, and a one-line percent chart
 * announced `Total 4,820%`.
 */
function oneLine(opts: {
  head: string;
  span: string;
  labels: string[];
  values: number[];
  format: (v: number) => string;
  summed: boolean;
}): ChartSummary {
  const { head, span, labels, values, format, summed } = opts;
  // `peak === null` IS "nothing plottable was drawn": peakOf skips exactly
  // the values `plottable` rejects, so it answers null on the same condition
  // the old kept-array's length carried. Checking it once removes a
  // full-series allocation from every render that never reads a total
  // (#218) — the array fed only that emptiness gate and the reduce below,
  // and the reduce's result is a figure the window holds only when the
  // caller drew a sum (#211).
  const peak = peakOf(values);
  if (peak === null) {
    // Nothing was drawn, so there is nothing to list either: this path used to
    // hand back up to five gap markers, so a reader heard "No data points." and
    // then a list reading "00:00: —" five times.
    return { label: `${head}${span} No data points.`, points: [], listLabel: '' };
  }
  const start = Math.max(0, values.length - RECENT_POINTS);
  const points: ChartPoint[] = values.slice(start).map((v, i) => ({
    label: labels[start + i] ?? '',
    text: plottable(v) ? format(v) : '—',
  }));
  // Only a summed chart computes a total at all (#218): a percent curve
  // discards it, so the filter-and-reduce pass is skipped rather than
  // computed and thrown away. A sum that overflowed is not a figure to read
  // out; the peak still is.
  let totalText = '';
  if (summed) {
    const total = values.filter(plottable).reduce((s, v) => s + v, 0);
    totalText = Number.isFinite(total) ? ` Total ${format(total)}.` : '';
  }
  return {
    label: `${head}${span}${totalText} Peak ${format(peak.value)}${atText(labels, peak.index)}.`,
    points,
    listLabel: listName(head, points.length, values.length),
  };
}

/**
 * `chartSummary({ labels, values, series, label, multi, format })` — the
 * sentence a screen reader gets for one chart, plus the trailing points for the
 * hidden list and that list's name. Pure: same inputs, same output, no clock,
 * and no formatting of its own beyond the `format` callback it is handed.
 */
export function chartSummary(input: ChartSummaryInput): ChartSummary {
  // The same non-array guard `values` has had since #141, for the same reason:
  // this runs in LineChart's render body, so a throw here takes the whole panel
  // down instead of degrading to an unlabelled line (#211).
  const labels = Array.isArray(input.labels) ? input.labels : [];
  const { format } = input;
  const { datasets, seriesMode } = datasetsOf(input);
  const metric = (typeof input.label === 'string' ? input.label : '').trim();
  const win = windowText(labels);
  const span = win === '' ? '.' : ` — ${win}.`;

  // --- series mode: one line per `series` entry, however many there are. The
  // mode is the branch, not the count (#211): deciding it from the count put a
  // one-entry array on the summed path, where a percent-of-one-core chart
  // announced a `Total` the axis never shows.
  if (seriesMode) {
    // Exactly one line: the sentence is the line's own — its name, its window,
    // its peak, its last few points — and never a sum of it. In series mode the
    // legend name IS the metric: the caller has no single `label` to offer
    // (Dashboard passes ''), and dropping the name the panel draws in favour of
    // "Line chart" was half of what #211 heard.
    if (datasets.length === 1) {
      const head = headFor(metric, datasets[0].label);
      return oneLine({ head, span, labels, values: datasets[0].values, format, summed: false });
    }
    // More than one line: no single line's name belongs at the front of the
    // sentence — leading with one of three would read as the chart's subject.
    // A total across lines is no more usable: summing twelve utilization curves
    // would invent a number the axis never shows. So the summary names the
    // count, the span, and the one highest point across every line.
    const head = headFor(metric);
    let best: { series: string; value: number; index: number } | null = null;
    for (const s of datasets) {
      const p = peakOf(s.values);
      if (p === null) continue;
      if (best === null || p.value > best.value) best = { series: s.label, value: p.value, index: p.index };
    }
    if (best === null) return { label: `${head}${span} No data points.`, points: [], listLabel: '' };
    const who = best.series === '' ? '' : `${best.series}, `;
    return {
      label:
        `${head}${span} ${datasets.length} series.` +
        ` Highest: ${who}${format(best.value)}${atText(labels, best.index)}.`,
      points: [],
      listLabel: '',
    };
  }

  // --- single-series mode: the caller's own `values`, one line whose sum over
  // the window is a figure the window really holds (requests, cost), which is
  // what the `Total` has always promised.
  return oneLine({
    head: headFor(metric),
    span,
    labels,
    values: datasets[0].values,
    format,
    summed: true,
  });
}
