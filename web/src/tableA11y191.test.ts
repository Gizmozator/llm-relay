// Wiring pins for the table half of #191. Two rules, app-wide:
//
//   1. every column header says it is one (`scope`), and
//   2. every table says what it is (`<caption className="visually-hidden">`).
//
// Both are pinned as a scan over every page and component rather than as a
// handful of examples, because the failure mode of this ticket is exactly "the
// tables someone remembered". A wrong `scope` is worse than none — a screen
// reader then announces a confident wrong label — so the compound header is
// pinned cell by cell, and `scope` on a sortable column is pinned in
// SortHeader alone: hand-copying it onto call sites is the drift the component
// exists to prevent.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

const SRC = new URL('.', import.meta.url).pathname;

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) return walk(p);
    return p.endsWith('.tsx') && !p.endsWith('.test.tsx') ? [p] : [];
  });
}

const FILES = walk(SRC).sort();
const read = (p: string) => readFileSync(p, 'utf8');
const ALL = FILES.map((p) => [p.slice(SRC.length), read(p)] as const);

/** A line that is markup, not prose: comment lines are skipped so a comment
 *  that mentions `<th>` cannot be mistaken for a header cell. */
function isCode(line: string): boolean {
  const t = line.trim();
  return t !== '' && !t.startsWith('//') && !t.startsWith('/*') && !t.startsWith('*') && !t.startsWith('{/*');
}

test('#191 every header cell in the app declares its scope', () => {
  let cells = 0;
  const missing: string[] = [];
  for (const [name, text] of ALL) {
    text.split('\n').forEach((line, i) => {
      if (!isCode(line)) return;
      // `<thead` must not match, and a <th> whose attributes are on the next
      // lines is counted by its own opening line.
      const hits = line.match(/<th(?=[ >])/g) ?? [];
      if (hits.length === 0) return;
      cells += hits.length;
      if (!line.includes('scope=')) missing.push(`${name}:${i + 1}`);
    });
  }
  assert.deepEqual(missing, [], `header cells with no scope: ${missing.join(', ')}`);
  // The scan must actually be looking at the app: a regex that matched nothing
  // would pass every assertion in this file.
  assert.ok(cells > 150, `only found ${cells} header cells — the scan is broken`);
});

/** Lines with whole-line JSX comment blocks blanked out (line numbers kept),
 *  so a comment sitting between `<table>` and `<caption>` cannot hide the fact
 *  that the caption is missing — a JSX comment renders no node at all. */
function blankComments(lines: string[]): string[] {
  const out: string[] = [];
  let inComment = false;
  for (const line of lines) {
    if (inComment) {
      out.push('');
      if (line.includes('*/}')) inComment = false;
      continue;
    }
    if (line.trim().startsWith('{/*')) {
      out.push('');
      if (!line.includes('*/}')) inComment = true;
      continue;
    }
    out.push(line);
  }
  return out;
}

test('#191 every table names itself with a visually-hidden caption', () => {
  let tables = 0;
  const missing: string[] = [];
  for (const [name, text] of ALL) {
    const lines = blankComments(text.split('\n'));
    lines.forEach((line, i) => {
      if (line.trim() !== '<table>') return;
      tables += 1;
      // The caption must be the table's first child (blanked comment lines
      // render nothing, so they are stepped over).
      let j = i + 1;
      while (j < lines.length && lines[j].trim() === '') j += 1;
      const next = (lines[j] ?? '').trim();
      if (!next.startsWith('<caption className="visually-hidden">')) missing.push(`${name}:${i + 1}`);
    });
  }
  assert.deepEqual(missing, [], `tables with no leading caption: ${missing.join(', ')}`);
  assert.ok(tables >= 25, `only found ${tables} tables — the scan is broken`);
});

test('#191 a sortable column gets its scope from SortHeader, once', () => {
  const header = read(join(SRC, 'components/SortHeader.tsx'));
  const tag = header.match(/<th\s[^>]*>/);
  assert.ok(tag, 'SortHeader renders no <th>');
  assert.match(tag[0], /scope="col"/);
  assert.match(tag[0], /aria-sort=\{announced\}/, 'scope must not have replaced the sort announcement');
  // No call site re-states it: two places to keep in step is how the two
  // attributes start disagreeing.
  for (const [name, text] of ALL) {
    assert.ok(!/<SortHeader[^>]*scope/.test(text), `${name} passes scope to SortHeader`);
  }
});

test('#191 the compound Per-server header scopes each cell correctly', () => {
  const fed = read(join(SRC, 'pages/AdminFederation.tsx'));
  const start = fed.indexOf('<th scope="col" rowSpan={2}>');
  assert.ok(start > 0, 'the Per-server compound header is gone or lost its scope');
  const head = fed.slice(start, fed.indexOf('</thead>', start));
  // `Server` spans both header rows but labels ONE column.
  assert.match(head, /^<th scope="col" rowSpan=\{2\}>Server<\/th>/);
  // `Served` / `Consumed *` span four columns each: they are column GROUPS.
  // scope="col" there would make a reader offer "Served" as the label of the
  // Req column only and read the other three as unlabelled — a confident wrong
  // answer, which is the failure this pin exists for.
  assert.equal((head.match(/<th scope="colgroup" colSpan=\{4\}/g) ?? []).length, 2,
    'both spanning group headers must announce themselves as colgroup');
  assert.ok(!/<th scope="col" colSpan/.test(head), 'a spanning header was scoped as a single column');
  // The eight leaf headers are ordinary column headers.
  assert.equal((head.match(/<th scope="col" className="num">/g) ?? []).length, 8);
  // And no hand-written id/headers map: the HTML table algorithm already gives
  // every data cell its group header plus its leaf header, so a second copy of
  // that association would only be able to drift.
  assert.ok(!/ id="/.test(head) && !/headers=/.test(head), 'a hand-maintained headers map appeared');
});

test('#191 the hidden caption class is the one the pages use', () => {
  // A caption styled as a visible heading would change what the page looks
  // like, which this ticket must not do: every caption uses the class, and the
  // class exists in the project's own stylesheet.
  const css = read(join(SRC, 'styles.css'));
  assert.match(css, /\.visually-hidden\s*\{/);
  for (const [name, text] of ALL) {
    for (const cap of text.match(/<caption[^>]*>/g) ?? []) {
      assert.match(cap, /className="visually-hidden"/, `${name} has a caption that is not hidden`);
    }
  }
});
