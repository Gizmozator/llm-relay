// #258 pins: four web UI gaps merged from the v0.5.2 whole-repo OCR scan
// (filing 36-ui-gaps.md). Every anchor was verified present on live main
// @ 49d0af0b BEFORE pinning, and none is covered by the #191/#211 a11y
// passes (see NON-COVERAGE below):
//
// - C.3  pages/AdminModels.tsx — the price-gate notice prefills its
//   title/body state ONCE (useState initialisers) and re-prefilled it
//   through an effect keyed ONLY on `proposalKey`, while
//   `defaults = priceNoticeDefaults(m, currency)` recomputes EVERY render.
//   A currency switch — or any birth<->change transition the four-value
//   pending-price key does not see — left the OLD announcement text
//   standing next to NEW recomputed defaults: a stale banner quoting old
//   amounts/units. LIVE :1124-1133 (scan-era :1124-1132; undrifted within
//   one line).
// - C.14 styles.css — `.notice-dismiss` / `.notice-more` (NoticeStack's
//   two border/background-stripped native <button>s) were the only custom
//   controls in the file with NO :focus-visible ring: nine sibling rules
//   give every other one an explicit accent outline (the WCAG 2.4.7
//   stance since #140; .toast-x carries the "same visible focus ring as
//   every other custom button" precedent). The filing's "11 focus-visible
//   rules" counts grep hits INCLUDING two prose mentions — nine are rules.
//   Verified and corrected here. LIVE :1278-1302 (scan-era :1278-1290;
//   .notice-more extends past the cited range, mechanism identical).
// - C.75 pages/Keys.tsx — `showServers = isHub || (peers.data?.length ?? 0) > 0`
//   gated the WHOLE token panel INCLUDING its `peers.error` Banner
//   arm, so a spoke-only relay whose FIRST myPeers() failed rendered
//   nothing: the failure UI was unreachable exactly when there was a
//   failure to show. The gate's intent is hiding the EMPTY list, never
//   the error. LIVE: gate :49 (poll consumer :67), panel + error arm
//   :463-488 (scan-era cited :452-462 — drifted ~11 lines since the scan;
//   the mechanism is exactly as filed).
// - C.168 pages/Models.tsx — `<tr key={m.name}>` keyed the flat catalog
//   list (group rows AND model rows in ONE array, discriminated by
//   `kind`) on name alone; a group display name equal to a model name
//   yields DUPLICATE keys, and React mis-reconciles across the 10 s poll.
//   LIVE :217 (undrifted, exactly one `<tr key=` site in the file).
//   REACHABILITY, verified in the server before pinning: the SHIPPED
//   payload cannot actually collide — store.ListPublicCatalog (groups.go
//   :1150-1158) skips any model row whose name equals an advertised group
//   name or another model row's (models are only UNIQUE(backend_id,name),
//   0010:37, so this dedup is load-bearing), and model_groups.name is
//   globally UNIQUE (0010:76) with the app layer refusing cross-namespace
//   name clashes (ErrExists family, #233). So every name in one
//   /api/models payload is unique today: the defect arm below is a
//   HARDENING pin — the client key must not LEAN on a remote invariant
//   this endpoint never documents as a guarantee — not a reachable-bug
//   reproduction. The fix stands on that honest scope.
//
// NON-COVERAGE, verified not assumed: chartA11y191 reads styles.css ONLY
// for .visually-hidden; chartA11y211/chartsummary191/211 read LineChart/
// chartsummary.ts; tableA11y191/211/214 scan <th> cells (no edit in this
// ticket touches a header cell); drawerFocus104 pins the .drawer ring
// ONLY; usePoll188:550 pins the POLL-side `showServers ? [peers.reloadAsync()]
// : []` ternary at Keys.tsx:67 — the C.75 fix edits the gate DEFINITION at
// :49 and leaves that line byte-identical. No test anywhere mentions
// proposalKey, priceNoticeDefaults, the notice buttons' rings, or the row
// key expression (greps recorded in the ticket report).
//
// PIN SHAPES, adjudicated per finding (ticket law: a real node:test pin
// where an existing testable seam exists; a sanctioned source-shape pin
// where the defect is structural — dependency array, CSS rule, JSX key
// expression; NO production refactor merely for testability, NO invented
// infrastructure):
// - C.3 SOURCE-SHAPE (lineChartDrift265 / chartA11y idiom): the defect is
//   a React hook dependency array, executable only with a DOM harness the
//   repo deliberately lacks (package.json carries no React test tooling).
//   The pin locks the shipped effect verbatim: it writes defaults.title /
//   defaults.body and keys on THOSE strings — so a currency switch, a
//   birth<->change flip, a rename, or a newer proposal all re-prefill,
//   while equal text never clobbers an admin's edit. AdminModels.tsx
//   carries '//' inside a string literal (:305 'peer://'), so the blunt
//   comment-strip is NOT used on this file; the needle is the full
//   multi-line code shape, which prose cannot fake.
// - C.14 SOURCE-SHAPE (chartA11y191's rule() idiom, brace-matched): a CSS
//   rule presence + idiom check per selector, comments stripped.
// - C.75 EXTRACT-AND-RUN (chatDropJoin279 / refreshDiscipline248
//   discipline): the gate's right-hand side is a pure boolean over
//   (isHub, peers) — the single-line assignment is uniqueness-asserted,
//   annotation-guarded, extracted and EXECUTED as a decision table. The
//   defect arm reproduces the ticket's exact scenario (spoke-only relay,
//   first myPeers() failed) and dies PRE-FIX on the verdict itself, not
//   on formatting; the controls (hub, tokens present, clean-empty spoke,
//   failed refresh over retained rows) are green pre-fix BY DESIGN.
// - C.168 EXTRACT-AND-RUN: the row-key EXPRESSION is balanced-brace
//   extracted from the file's single `<tr key={` site (quotes and
//   backticks skipped, `${…}` interiors ignored) and EXECUTED against
//   fixture rows; the collision arm (a group and a model sharing one
//   display name) dies PRE-FIX on notEqual of two identical keys.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - Nothing here executes React. C.3's pin proves the dep-array SHAPE,
//   not a rendered re-prefill; C.168's proves key SEPARATION, not diffing
//   (reconciliation given unique keys is upstream's contract). C.14
//   proves the rule ships with the file's ring idiom, not painted pixels
//   — a later cascade override could neutralise it (none exists today:
//   no other rule touches these classes' outline).
// - C.75 pins the gate VERDICT only; the JSX branch order INSIDE the
//   panel (which arm renders when the gate is true) is read, not run. The
//   poll consumer at :67 rides usePoll188's own pin.
// - C.168's separator assumes uniqueness WITHIN a kind (the server
//   catalog's names are unique per kind); same-kind duplicates would
//   still collide — out of this finding's scope, whose mechanism is the
//   CROSS-kind namespace.
// - Extraction anchors fail CLOSED (missing / unbalanced / duplicated ->
//   loud assertion, never a vacuous pass), but they freeze the shipped
//   spelling: an equivalent rewrite must re-pin deliberately. An
//   alternative-but-correct C.3 dep array (e.g. [proposalKey, currency,
//   birth]) would fail the source pin by design — the pin locks THE
//   chosen shape, and the ticket's fix shape is the honest one: key on
//   the text being prefilled, not on an enumeration of its inputs.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---- C.14 helpers: one focus-ring rule, brace-matched (chartA11y191 idiom)

/** Body of `<selector>:focus-visible { … }` with comments stripped; '' when
 *  the rule is absent — callers assert, so absence dies loudly instead of
 *  passing vacuously. */
function focusRule(css: string, selector: string): string {
  const code = css.replace(/\/\*[\s\S]*?\*\//g, '');
  const header = `${selector}:focus-visible {`;
  const at = code.indexOf(header);
  if (at === -1) return '';
  let depth = 0;
  for (let i = at + header.length - 1; i < code.length; i++) {
    if (code[i] === '{') depth += 1;
    else if (code[i] === '}') {
      depth -= 1;
      if (depth === 0) return code.slice(at + header.length, i);
    }
  }
  assert.fail(`the ${header} rule is not brace-balanced`);
  return '';
}

function assertHouseRing(body: string, selector: string): void {
  assert.notEqual(
    body,
    '',
    `styles.css carries no ${selector}:focus-visible rule — the stripped notice buttons must not be the file's focus-ring outliers (#258 C.14)`,
  );
  assert.ok(
    body.includes('outline: 2px solid var(--accent);'),
    `${selector}'s focus ring must use the file's accent-outline idiom (.btn/.toast-x) (#258 C.14)`,
  );
  assert.ok(
    body.includes('outline-offset: 2px;'),
    `${selector}'s focus ring must carry the button idiom's 2px offset (#258 C.14)`,
  );
}

// ---- C.75 helper: the shipped gate, extracted and executed

interface PeersLike {
  data: unknown[] | null;
  error: string | null;
}

/** The `const showServers = …;` right-hand side out of Keys.tsx, executed
 *  as a pure decision over (isHub, peers). Uniqueness-asserted and
 *  annotation-guarded: a moved, duplicated or type-annotated gate fails
 *  the harness closed instead of quietly testing a reconstruction. */
function shippedShowServers(): (isHub: boolean, peers: PeersLike) => boolean {
  const keys = src('./pages/Keys.tsx');
  const sites = keys.match(/^\s*const showServers = .*;$/gm) ?? [];
  assert.equal(
    sites.length,
    1,
    `Keys.tsx must carry exactly one single-line \`const showServers = …;\` gate, found ${sites.length} — the #258 anchor moved (fail closed)`,
  );
  const expr = /^\s*const showServers = (.+);$/m.exec(sites[0])![1];
  assert.ok(
    !/:\s*(string|number|boolean|void|unknown)\b/.test(expr),
    'the gate grew a TS annotation the harness does not strip — update this harness',
  );
  const fn = new Function('isHub', 'peers', `"use strict";\nreturn (${expr});`) as (
    isHub: boolean,
    peers: PeersLike,
  ) => boolean;
  return fn;
}

// ---- C.168 helper: the shipped row key, extracted and executed

/** The expression of the file's single `<tr key={…}>`, balanced-brace
 *  extracted (quote/backtick interiors skipped, so a `${…}` template
 *  survives) and executed over fixture rows. The chatDropJoin279
 *  brace-match discipline: unbalanced or ambiguous anchors fail loudly. */
function shippedRowKey(): (m: { kind: string; name: string }) => string {
  const models = src('./pages/Models.tsx');
  const sites = models.match(/<tr key=\{/g) ?? [];
  assert.equal(
    sites.length,
    1,
    `expected exactly one <tr key={…} row in Models.tsx, found ${sites.length} — re-pin deliberately`,
  );
  const anchor = '<tr key={';
  const open = models.indexOf(anchor) + anchor.length - 1; // at the '{'
  let depth = 0;
  let quote: string | null = null;
  let end = -1;
  for (let i = open; i < models.length; i++) {
    const ch = models[i];
    if (quote) {
      if (ch === '\\') i += 1;
      else if (ch === quote) quote = null;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      quote = ch;
      continue;
    }
    if (ch === '{') depth += 1;
    else if (ch === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > open, 'the <tr key={…} expression is not brace-balanced — fail closed');
  const expr = models.slice(open + 1, end);
  assert.ok(
    !/:\s*(string|number|boolean|void|unknown)\b/.test(expr),
    'the key expression grew a TS annotation the harness does not strip — update this harness',
  );
  const fn = new Function('m', `"use strict";\nreturn (${expr});`) as (m: {
    kind: string;
    name: string;
  }) => string;
  return fn;
}

// ---- C.3: the prefill effect keys on the recomputed TEXT -------------------

test('#258 C.3 the price-gate notice re-prefills when the DEFAULT TEXT changes, not only on a new proposal key', () => {
  const am = src('./pages/AdminModels.tsx');
  // The shipped effect, verbatim: it writes the recomputed strings and
  // keys on THEM. No comment-strip (this file carries '//' inside a
  // string literal at :305); the needle is the full multi-line code
  // shape, which prose cannot fake. Pre-fix the dep array was
  // [proposalKey] — a currency switch or a birth<->change flip left the
  // stale announcement body standing next to recomputed defaults.
  assert.match(
    am,
    /useEffect\(\(\) => \{\n\s*setTitle\(defaults\.title\);\n\s*setBody\(defaults\.body\);\n\s*\}, \[defaults\.title, defaults\.body\]\);/,
    'PriceGateSection must re-prefill keyed on defaults.title/defaults.body — a proposalKey-only dep leaves a stale announcement body beside recomputed defaults (#258 C.3)',
  );
});

// ---- C.14: the two stripped notice buttons carry the house ring ----------

test("#258 C.14 .notice-dismiss carries the file's focus ring", () => {
  assertHouseRing(focusRule(src('./styles.css'), '.notice-dismiss'), '.notice-dismiss');
});

test("#258 C.14 .notice-more carries the file's focus ring", () => {
  assertHouseRing(focusRule(src('./styles.css'), '.notice-more'), '.notice-more');
});

// ---- C.75: the gate hides the EMPTY list, never the FAILURE -------------

test('#258 C.75 a spoke whose FIRST myPeers() failed still shows the panel — the error arm must be reachable', () => {
  const showServers = shippedShowServers();
  // The LoadState shape at first-failure (useLoad.ts): data null, error
  // set. Pre-fix this verdict is false — the whole panel, error Banner
  // included, sat behind the closed gate on a spoke-only relay.
  assert.equal(
    showServers(false, { data: null, error: 'failed to load peers' }),
    true,
    'a failed first fetch on a spoke-only relay rendered NOTHING — the gate must not hide the failure UI (#258 C.75)',
  );
});

test('#258 C.75 controls: hub, tokens, and the clean-empty spoke keep their verdicts', () => {
  const showServers = shippedShowServers();
  assert.equal(showServers(true, { data: null, error: null }), true, 'a hub always shows the panel');
  assert.equal(
    showServers(false, { data: [{ id: 1 }], error: null }),
    true,
    'tokens present show the panel',
  );
  assert.equal(
    showServers(false, { data: [], error: null }),
    false,
    'the gate still hides a CLEAN empty list on a spoke — that is its intent (#258)',
  );
  assert.equal(
    showServers(false, { data: null, error: null }),
    false,
    'mid-first-load (no data, no error yet) stays hidden, as before the fix',
  );
  assert.equal(
    showServers(false, { data: [{ id: 1 }], error: 'boom' }),
    true,
    'a failed REFRESH over retained rows keeps the panel (unchanged arm)',
  );
});

// ---- C.168: the row key separates the two namespaces ----------------------

test('#258 C.168 a group and a model sharing one display name get DIFFERENT row keys', () => {
  const rowKey = shippedRowKey();
  const group = { kind: 'group', name: 'shared-pool' };
  const model = { kind: 'model', name: 'shared-pool' };
  assert.notEqual(
    rowKey(group),
    rowKey(model),
    'pre-fix both rows keyed "shared-pool" — duplicate keys across the 10 s poll mis-reconcile the group and model rows (#258 C.168)',
  );
});

test('#258 C.168 controls: distinct names stay distinct and the key is stable per row', () => {
  const rowKey = shippedRowKey();
  const a = { kind: 'model', name: 'atlas-7b' };
  const b = { kind: 'model', name: 'bravo-13b' };
  assert.notEqual(rowKey(a), rowKey(b), 'two distinct models never share a key');
  assert.equal(typeof rowKey(a), 'string', 'the key is a string');
  assert.equal(
    rowKey(a),
    rowKey({ kind: 'model', name: 'atlas-7b' }),
    'the same row maps to the same key across polls — stable identity, churn-free reconciliation',
  );
});
