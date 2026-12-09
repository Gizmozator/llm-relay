// #255 message-hygiene cluster, C.104: the link-latency footnote described
// the pong round-trip chart UNCONDITIONALLY — including the #61 restart
// state where linkCaption REPLACED the chart panel with a caption, leaving
// prose describing a chart that is not on screen. The fix gates the
// footnote on the SAME state that swaps the panel (linkCaption, computed
// once in Body), so the two can never disagree.
//
// PIN SHAPE — source shape by necessity, disclosed: pages carry no DOM
// harness here (chartA11y211's no-import rule binds .tsx components), and
// the gate condition IS component state — extracting a pure predicate would
// mean touching the #286-normalised fedperf.ts seam, which is off-limits
// for this ticket. The needle freezes the shipped spelling; a deliberate
// restructure must re-pin. Blind spot stated like #286's: no arm EXECUTES
// React — the render equivalence rides review, and the behavioural truth
// (caption state shows the caption panel instead) is fedperf.ts's own
// already-tested linkLatencyCaption contract.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./pages/AdminFedPerf.tsx', import.meta.url), 'utf8');

test('the link-latency footnote renders only when its chart does (#255)', () => {
  // Fail-closed anchors first: the panel swap and the footnote prose must
  // both exist, or the gate assertion below would pass vacuously.
  assert.match(src, /linkCaption \? \(/, 'the linkCaption panel swap must exist');
  assert.ok(src.includes('pong round-trip'), 'the link-latency footnote prose must exist');

  // The gate: the footnote paragraph opens inside a {!linkCaption && ( … )}
  // — the same state that replaces the chart with the restart caption.
  const guarded = /\{!linkCaption && \(\s*<p className="dim footnote">\s*Link latency is the WS keepalive/.test(src);
  assert.ok(guarded, 'the link-latency footnote must sit inside the !linkCaption gate — it describes a chart that the #61 restart state replaces with a caption (#255)');

  // Exactly two footnote paragraphs live on the page (link + caveat); the
  // count refuses a duplicate-instead-of-gate "fix". The caveat footnote
  // stays ungated: it describes the request-latency chart, always shown.
  const starts = src.split('<p className="dim footnote">').length - 1;
  assert.equal(starts, 2, 'the page carries exactly two footnotes — gating must not duplicate or drop one (#255)');
});
