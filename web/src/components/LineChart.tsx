import { useEffect, useRef } from 'react';
import Chart from 'chart.js/auto';
import { pointRadii } from '../pointdensity';
import { chartSummary } from '../chartsummary';
import { chartAnimation, prefersReducedMotion } from '../reducedMotion';
import { hexToRgba } from '../hexrgba';

interface LineChartProps {
  labels: string[];
  /** Single-series data. Optional because multi-series mode (series) never
   *  reads it — callers of the multi-series mode no longer pass the empty
   *  placeholder (attack scan). */
  values?: number[];
  /** Single-series dataset label; multi-series mode labels each series. */
  label?: string;
  /** Formats a value for the tooltip, the y-axis ticks and the generated
   *  accessible summary — one formatter so all three read the same. */
  format: (v: number) => string;
  /**
   * Multi-series mode: when set, renders one line per series (palette
   * colors) instead of the single `values` dataset.
   */
  series?: { label: string; values: number[] }[];
  /** Show the dataset legend (use with multi-series charts). */
  legend?: boolean;
  /** Fixed y-axis maximum (e.g. concurrency_limit × 100 for utilization). */
  yMax?: number;
}

const PALETTE = [
  '#38bdf8', '#818cf8', '#34d399', '#fbbf24',
  '#fb7185', '#a78bfa', '#22d3ee', '#f472b6',
];

// The single-series line is the palette accent, and its area fill is that
// accent DERIVED rather than hand-copied (#294): SINGLE_COLOR reads
// PALETTE[0] directly, and SINGLE_FILL runs the SAME entry through
// hexToRgba at 12% alpha — so changing PALETTE[0] moves line and fill
// together BY CONSTRUCTION. The pre-#294 shape was a literal rgba() copy of
// the then-accent beside a comment claiming the palette moved both, which
// was false for the fill and desynced line from area fill on any palette
// edit. Helper + parity are pinned in lineChartFill294.test.ts.
const SINGLE_COLOR = PALETTE[0];
const SINGLE_FILL = hexToRgba(PALETTE[0], 0.12);

// API drift (#61/#141): the props are typed number[], but series values reach
// this component from parsed wire payloads nothing validated. ONE normaliser,
// shared by BOTH effects and every values read: a missing or non-array field
// becomes an empty series — the same shape the datasets are born with —
// instead of a blank/broken chart or an in-effect throw depending on which
// effect ran last (#265). chartSummary applies the identical rule, so the
// a11y summary and the canvas cannot disagree about a drifted payload.
const toValues = (v: unknown): number[] => (Array.isArray(v) ? (v as number[]) : []);

// Dataset descriptors, one definition each (ticket #41): the create and the
// update effect used to carry two hand-copied versions of the same object,
// which is how they would drift.
function multiDataset(label: string, i: number, data: number[], radius: number, hover: number) {
  return {
    label,
    data,
    borderColor: PALETTE[i % PALETTE.length],
    backgroundColor: 'transparent',
    fill: false,
    tension: 0.25,
    pointRadius: radius,
    pointHoverRadius: hover,
    borderWidth: 2,
  };
}

function singleDataset(label: string) {
  return {
    label,
    data: [] as number[],
    borderColor: SINGLE_COLOR,
    backgroundColor: SINGLE_FILL,
    fill: true,
    tension: 0.25,
    pointRadius: 2,
    pointHoverRadius: 4,
    borderWidth: 2,
  };
}

/** Thin wrapper around Chart.js (no React binding): one or more line datasets. */
export default function LineChart({ labels, values, label, format, series, legend, yMax }: LineChartProps) {
  const multi = Boolean(series && series.length > 0);
  // The accessible name (#191) is derived from these same props on every
  // render — the render block says why it is not memoized and never read back
  // out of the Chart.js instance. `multi` rides along because the summary has to
  // branch on the mode THIS line was drawn in: deciding it from the dataset count
  // gave a one-entry `series` a summed `Total` the axis never shows (#211).
  const summary = chartSummary({ labels, values, series, label, format, multi });
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  // Typed as a line chart (it always is): the generic Chart union has no
  // pointRadius on its dataset type, which the sparse rule (#61) sets.
  const chartRef = useRef<Chart<'line'> | null>(null);
  const formatRef = useRef(format);
  // Keep the ref current in an effect, not during render (#41): a
  // render-phase ref write is a side effect a discarded render could leave
  // stale. Declared BEFORE the create effect so the first draw already
  // formats with the current callback.
  useEffect(() => {
    formatRef.current = format;
  }, [format]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    // Sparse rule (#61) rides the incoming data even on the first draw: the
    // update effect refills the empty datasets in the same commit.
    // A series whose values is missing/not an array (API drift, the #61 case)
    // counts as empty here — pointRadii iterates each entry and would throw
    // from inside the effect, taking the whole chart down (#141).
    const [r0, h0] = pointRadii((series ?? []).map((s) => toValues(s.values)));
    chartRef.current = new Chart(canvas, {
      type: 'line',
      data: {
        labels: [],
        datasets: multi
          ? (series ?? []).map((s, i) => multiDataset(s.label, i, [], r0, h0))
          : [singleDataset(label ?? '')],
      },
      options: {
        // Reduced motion (#260): Chart.js animates the FIRST draw (the ~1 s
        // line-grow) unless told otherwise — the update path below already
        // passes 'none', the create path was the gap. Under the OS
        // reduce-motion query the whole animation is off; the a11y summary
        // and trailing list carry the data either way. Read per mount — the
        // disclosed staleness bound in reducedMotion.ts.
        ...chartAnimation(prefersReducedMotion()),
        responsive: true,
        maintainAspectRatio: false,
        interaction: { mode: 'index', intersect: false },
        plugins: {
          legend: { display: Boolean(legend), labels: { color: '#94a3b8' } },
          tooltip: {
            callbacks: {
              // dataset.label is kept current by the update effect, so the
              // tooltip follows metric switches without recreating the chart.
              // The NaN gap is handled centrally (#50): a formatter that
              // throws here kills the tooltip for the whole chart, and a
              // caller that later feeds a sparse series would hit it.
              label: (item) => {
                const y = Number((item.parsed as { y: number }).y);
                return ` ${item.dataset.label}: ${Number.isFinite(y) ? formatRef.current(y) : '—'}`;
              },
            },
          },
        },
        scales: {
          x: {
            ticks: { color: '#94a3b8', maxRotation: 0, autoSkip: true, maxTicksLimit: 15 },
            grid: { color: 'rgba(148, 163, 184, 0.12)' },
          },
          y: {
            beginAtZero: true,
            ticks: {
              color: '#94a3b8',
              // Same central guard: a non-finite tick renders an empty label
              // rather than "NaN" or a thrown formatter (#50).
              callback: (v) => {
                const n = Number(v);
                return Number.isFinite(n) ? formatRef.current(n) : '';
              },
            },
            grid: { color: 'rgba(148, 163, 184, 0.12)' },
          },
        },
      },
    });
    return () => {
      chartRef.current?.destroy();
      chartRef.current = null;
    };
    // `legend` deliberately NOT here (#41): it used to be, so a legend flip
    // recreated the chart with empty data while the update effect (which
    // did not list legend) never refilled it — a latent blank chart. The
    // update effect below keeps the display flag current instead.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [multi]);

  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;
    chart.data.labels = labels;
    if (multi) {
      // Rebuild datasets when the model set changes; update data in place
      // when it matches (keeps Chart.js diffing cheap).
      const src = series ?? [];
      // Sparse rule (#61): points appear while the densest series is still
      // sparse (see pointdensity.ts) — recomputed with every data refresh, so
      // a chart grows out of the point look as samples accumulate.
      // One normaliser for every values read in both effects (toValues, #265):
      // the radii below AND the dataset writes — before #265 only the radii
      // computation was guarded here and the datasets could carry the raw prop.
      const [r, h] = pointRadii(src.map((s) => toValues(s.values)));
      if (chart.data.datasets.length !== src.length) {
        chart.data.datasets = src.map((s, i) => multiDataset(s.label, i, toValues(s.values), r, h));
      } else {
        src.forEach((s, i) => {
          chart.data.datasets[i].label = s.label;
          chart.data.datasets[i].data = toValues(s.values);
          chart.data.datasets[i].pointRadius = r;
          chart.data.datasets[i].pointHoverRadius = h;
        });
      }
    } else {
      chart.data.datasets[0].label = label ?? '';
      chart.data.datasets[0].data = toValues(values);
    }
    // Legend visibility rides the update effect (#41, see create effect).
    if (chart.options.plugins?.legend) {
      chart.options.plugins.legend.display = Boolean(legend);
    }
    // Fixed axis ceiling (utilization: concurrency_limit × 100 %);
    // undefined restores Chart.js auto-scaling.
    if (chart.options.scales?.y) chart.options.scales.y.max = yMax;
    chart.update('none');
  }, [labels, values, label, multi, series, legend, yMax]);

  return (
    <div className="chart-wrap">
      {/* #191: a canvas is a bitmap, so without this the panel announces nothing
          at all, and Chart.js tooltips are pointer-only — a keyboard user
          cannot reach a data point. The name is generated HERE, in render,
          from the same `labels`/`values`/`series`/`label`/`format` props the
          update effect above hands Chart.js: no memo and no chart-state read,
          so the sentence cannot describe an older payload than the line on
          screen. It is a summary and a short trailing list — the data points
          are still not keyboard-reachable. */}
      <canvas ref={canvasRef} role="img" aria-label={summary.label} />
      {/* The trailing points as text, for a reader who wants the numbers the
          summary only totals. A sibling of the canvas, never a child:
          role="img" makes the canvas a leaf, so anything inside it is skipped.
          The list is named (#211): an unnamed one announces "list, 5 items" and
          never says what those numbers measure or that they are the tail of the
          line the canvas just described. */}
      {summary.points.length > 0 && (
        <ul className="visually-hidden" aria-label={summary.listLabel}>
          {summary.points.map((p, i) => (
            <li key={i}>{p.label === '' ? p.text : `${p.label}: ${p.text}`}</li>
          ))}
        </ul>
      )}
    </div>
  );
}
