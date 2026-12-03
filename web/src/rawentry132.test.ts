// Pins for #132 — "Report wrong detection": the pure rules behind the dialog
// (raw-entry formatting, the prefilled issue, the tracker link), the source
// wiring the node runner cannot execute (same idiom as updatecheck.test.ts /
// modalities119.test.ts), and the #97 rule extended to the issues page: the
// repo path lives in ONE Go constant, and no web source may name it.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { formatRawEntry, modalityLabel, detectionIssue, issuesHref } from './rawentry.ts';
import type { CatalogModel } from './api.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// A row as /api/admin/models serves it; only the fields the dialog reads are
// filled, the rest are irrelevant to these rules.
function model(over: Partial<CatalogModel> = {}): CatalogModel {
  return {
    id: 7,
    name: 'llava-vl',
    backend_id: 2,
    backend_name: 'gpu1',
    upstream_model: 'llava-vl-upstream',
    input_modalities: ['image', 'text'],
    output_modalities: ['text'],
    modalities_source: 'auto',
    ...over,
  } as CatalogModel;
}

// ---- pure rules (rawentry.ts) ----

test('#132 a real JSON entry is formatted; anything else is shown verbatim', () => {
  assert.equal(formatRawEntry('{"id":"m","v":1}'), '{\n  "id": "m",\n  "v": 1\n}');
  // A truncated stored copy is NOT valid JSON — the operator still needs the
  // bytes, so a failed parse is the display path, not an error.
  const cut = '{"id":"m","card":"xxx…[truncated';
  assert.equal(formatRawEntry(cut), cut);
  assert.equal(formatRawEntry(''), '');
});

test('#132 the detected pair line names in, out and source', () => {
  assert.equal(modalityLabel(model()), 'in image, text · out text · source detected');
  assert.equal(
    modalityLabel(model({ modalities_source: 'manual' })),
    'in image, text · out text · source manual',
  );
  // An empty direction reads as a dash, never as an empty clause.
  assert.match(modalityLabel(model({ input_modalities: [] })), /in —/);
});

test('#132 the prefilled issue names the model and the guess, not the raw entry', () => {
  const d = detectionIssue(model());
  assert.match(d.title, /^Wrong modality detection: llava-vl/);
  assert.match(d.title, /in image, text · out text/);
  assert.match(d.body, /`llava-vl`/);
  assert.match(d.body, /llava-vl-upstream/);
  assert.match(d.body, /gpu1/);
  // The JSON rides the Copy button, never the URL: the body only asks for it.
  assert.match(d.body, /paste the raw entry here/);
  assert.ok(d.body.length < 600, `body must stay short enough for a URL, got ${d.body.length}`);
  // A pathological model name cannot balloon the title.
  const long = detectionIssue(model({ name: 'x'.repeat(500) }));
  assert.ok(long.title.length <= 180, `title length ${long.title.length}`);
});

test('#132 the tracker link is the served page plus an encoded draft', () => {
  const href = issuesHref('https://tracker.example/issues', detectionIssue(model()));
  assert.ok(href !== null);
  assert.ok(href!.startsWith('https://tracker.example/issues/new?'));
  const q = new URL(href!).searchParams;
  assert.equal(q.get('title'), 'Wrong modality detection: llava-vl (in image, text · out text · source detected)');
  assert.match(q.get('body') ?? '', /`llava-vl`/);
});

test('#132 an unusable tracker address is no link at all', () => {
  // Same hardening as the version banner's link (#97): runtime data reaches
  // an href only as an absolute https URL.
  for (const bad of [null, undefined, '', 'javascript:alert(1)', 'http://x.example/issues', '//x.example/issues']) {
    assert.equal(issuesHref(bad as string | null, detectionIssue(model())), null);
  }
});

// ---- the URL has exactly one source (#97 rule, extended to #132) ----

test('#132 no web source names the repo — the issues URL rides /api/version', () => {
  // Sweeps EVERY shipped source (tests are not bundled, so they may name the
  // repo when pinning it). A fork changes one Go constant in
  // internal/updatecheck and the rebuilt bundle follows.
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const ent of readdirSync(new URL(dir, import.meta.url), { withFileTypes: true })) {
      const rel = `${dir}${ent.name}`;
      if (ent.isDirectory()) walk(`${rel}/`);
      else if (/\.(ts|tsx)$/.test(ent.name) && !/\.test\.tsx?$/.test(ent.name)) files.push(rel);
    }
  };
  walk('./');
  assert.ok(files.length > 30, `the sweep found only ${files.length} sources — the walk is broken`);
  for (const rel of files) {
    const text = src(rel);
    assert.ok(!text.includes('Gizmozator'), `${rel} must not name the repo — it comes from /api/version issues_url (#132)`);
    assert.ok(!text.includes('github.com'), `${rel} must not hardcode a repo URL — it comes from /api/version (#97/#132)`);
  }
});

test('#132 the module that builds the link carries no URL of its own', () => {
  const raw = src('./rawentry.ts');
  assert.doesNotMatch(raw, /https?:\/\//);
  // The https guard is the ONE implementation the banner already uses.
  assert.match(raw, /import \{ safeHttpsUrl \} from '\.\/updatecheck\.ts';/);
  assert.match(src('./updatecheck.ts'), /export function safeHttpsUrl/);
});

// ---- the API surface ----

test('#132 the api surface carries the entry, the flag and the issues URL', () => {
  const api = src('./api.ts');
  assert.match(api, /modelRawEntry: \(id: number\) => request<ModelRawEntry>\('GET', `\/api\/admin\/models\/\$\{id\}\/raw-entry`\)/);
  assert.match(api, /export interface ModelRawEntry \{/);
  assert.match(api, /stored: boolean;/);
  assert.match(api, /truncated: boolean;/);
  // The row advertises that an entry exists (the drawer's gate) without
  // carrying the entry itself.
  assert.match(api, /has_raw_entry: boolean;/);
  // And the tracker address is an optional field on the polled version shape.
  assert.match(api, /issues_url\?: string \| null;/);
});

// ---- the dialog + drawer wiring (source pins) ----

const modal = src('./components/RawEntryModal.tsx');
const page = src('./pages/AdminModels.tsx');

test('#132 the dialog shows the stored entry, formats it and copies it', () => {
  assert.match(modal, /api\.modelRawEntry\(m\.id\)/);
  assert.match(modal, /formatRawEntry\(data\.raw\)/);
  assert.match(modal, /<pre className="raw-entry-json"/);
  assert.match(modal, /copyToClipboard\(data\.raw\)/);
  // The detected pair + source are on screen next to the evidence.
  assert.match(modal, /\{modalityLabel\(m\)\}/);
});

test('#132 the dialog links out to the tracker with the draft prefilled', () => {
  // The address is read from /api/version — never retyped here.
  assert.match(modal, /api\.version\(\)/);
  assert.match(modal, /issuesHref\(version\.data\?\.issues_url, detectionIssue\(m\)\)/);
  assert.match(modal, /href=\{href\}/);
  assert.match(modal, /target="_blank"/);
  assert.match(modal, /rel="noreferrer"/);
  // No link when the server gave nothing usable (never a dead '#').
  assert.match(modal, /href !== null \?/);
});

test('#132 an absent entry says so and points at re-detect', () => {
  assert.match(modal, /data\.stored/);
  assert.match(modal, /Re-detect from engine/);
  // The copy affordance cannot fire with nothing stored.
  assert.match(modal, /disabled=\{!hasEntry\}/);
});

test('#132 the drawer offers the affordance beside re-detect', () => {
  assert.match(page, /Report wrong detection/);
  assert.match(page, /onReport=\{\(m\) => setReportForId\(m\.id\)\}/);
  assert.match(page, /<RawEntryModal m=\{reportModel\} onClose=\{\(\) => setReportForId\(null\)\} \/>/);
  // The button sits in the MODALITIES row, after the re-detect button, and
  // only in the editable (local-row) branch — a federated row renders the
  // read-only summary above it and gets no affordance.
  const rowStart = page.indexOf('modality-source-row');
  const row = page.slice(rowStart, page.indexOf('</DrawerRow>', rowStart));
  assert.ok(row.length > 0 && row.includes('Re-detect from engine'), 'the row slice must hold the modalities actions');
  assert.ok(
    row.indexOf('Re-detect from engine') < row.indexOf('Report wrong detection'),
    'the affordance belongs beside Re-detect',
  );
});
