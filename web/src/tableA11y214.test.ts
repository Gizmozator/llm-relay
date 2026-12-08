// #214: EVERY header cell in the app says what its column is — pinned as a
// repo-wide scan, because the failure mode of this ticket is the enumeration.
//
// #191 made every `<th>` declare its scope and #211 named the three action
// columns ITS sweep happened to touch; eight more stayed blank in files that
// sweep's diff never opened, and a reader still hears "column 7, blank" before
// every button in those tables. A pin that lists the known-blank files is
// exactly the shape that let them stay hidden: it passes the moment the list is
// written and never looks at the next table someone adds. So this scan walks
// every `.tsx` in `web/src` (the same walk #191's pin uses) and fails on ANY
// `<th>` whose content is neither text nor a hidden label — whatever file it is
// in, however it got there.
//
// "Named" means one of:
//   - visible text inside the cell (`<th scope="col">Name</th>`, or a JSX
//     expression like `{head}` that renders text — `{/* comment */}` and
//     whitespace-only expressions like `{' '}` do NOT count), or
//   - a `visually-hidden` label (#211's mechanism: the name costs zero pixels,
//     which is what keeps this ticket's "nothing moves visually" honest), or
//   - a non-empty `aria-label` / `title` attribute on the cell itself.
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

/** Find one `<th` opening tag at `from`, honouring quotes and `{}` expressions
 *  in attribute values (a `title` may contain `>`), and return the tag text,
 *  whether it is self-closing, and the index just past it. */
function openTag(text: string, from: number): { tag: string; selfClosing: boolean; end: number } | null {
  let i = from;
  let quote = '';
  let braces = 0;
  for (; i < text.length; i++) {
    const c = text[i];
    if (quote) {
      if (c === quote) quote = '';
      continue;
    }
    if (c === '"' || c === "'" || c === '`') quote = c;
    else if (c === '{') braces += 1;
    else if (c === '}') braces -= 1;
    else if (c === '>' && braces === 0) {
      const tag = text.slice(from, i + 1);
      return { tag, selfClosing: tag.endsWith('/>'), end: i + 1 };
    }
  }
  return null;
}

/** Is the header cell named? See the file header for the rules. */
function isNamed(tag: string, inner: string): boolean {
  if (/aria-label\s*=\s*(["'][^"']+["']|\{[^}\s][^{}]*\})/.test(tag)) return true;
  if (/title\s*=\s*(["'][^"']+["']|\{[^}\s][^{}]*\})/.test(tag)) return true;
  let body = inner.replace(/\{\/\*[\s\S]*?\*\/\}/g, ''); // JSX comments are not content
  body = body.replace(/<[^>]*>/g, ''); // strip the element tags (hidden labels included)
  // Expressions that render nothing but quotes/whitespace (`{' '}`, `{''}`) are
  // not a name either; `{head}`-style expressions that carry text are.
  body = body.replace(/\{[^{}]*\}/g, (m) => (/^['"\s]*$/.test(m.slice(1, -1)) ? '' : m));
  return body.trim() !== '';
}

/** Every `<th>` in one file as `{ at, named }`, with a brace-matched body. */
function headersOf(text: string, file: string): Array<{ at: number; named: boolean }> {
  const out: Array<{ at: number; named: boolean }> = [];
  const needle = '<th';
  for (let at = text.indexOf(needle); at >= 0; at = text.indexOf(needle, at + needle.length)) {
    const next = text[at + needle.length];
    if (next !== ' ' && next !== '>' && next !== '/' && next !== '\n' && next !== '\t') continue; // `<thead`, prose
    const tag = openTag(text, at);
    assert.ok(tag, `unterminated <th> at offset ${at} in ${file}`);
    let named = false;
    if (tag.selfClosing) {
      named = isNamed(tag.tag, '');
    } else {
      const close = text.indexOf('</th>', tag.end);
      // `>=` not `>`: an empty `<th scope="col"></th>` has its closing tag
      // starting exactly where the opening tag ended.
      assert.ok(close >= tag.end, `a <th> at offset ${at} in ${file} has no </th>: ${JSON.stringify(tag.tag.slice(0, 120))}`);
      named = isNamed(tag.tag, text.slice(tag.end, close));
    }
    out.push({ at, named });
  }
  return out;
}

test('#214 every header cell in the app is named — text, hidden label, or attribute', () => {
  let cells = 0;
  const unnamed: string[] = [];
  for (const p of FILES) {
    const text = readFileSync(p, 'utf8');
    for (const h of headersOf(text, p.slice(SRC.length))) {
      cells += 1;
      if (!h.named) {
        const line = text.slice(0, h.at).split('\n').length;
        unnamed.push(`${p.slice(SRC.length)}:${line}`);
      }
    }
  }
  // The scan must actually be looking at the app: a matcher that found no
  // header cells would pass every assertion in this file (same guard #191 uses).
  assert.ok(cells > 150, `only found ${cells} header cells — the scan is broken`);
  assert.deepEqual(unnamed, [], `header cells with no accessible name: ${unnamed.join(', ')}`);
});

test('#214 the eight columns #214 fixed use #211\'s mechanism and convention', () => {
  // The scan above is the rule; this is its convention companion: the newly
  // named action columns are named the way #211 settled — a visually-hidden
  // label (nothing moves visually) carrying an action word, not a generic
  // "Details" for a column whose cells hold buttons.
  const renamed: Array<[string, number]> = [
    ['pages/AdminFederation.tsx', 2],
    ['pages/AdminModels.tsx', 1],
    ['pages/AdminNotices.tsx', 1],
    ['pages/Keys.tsx', 2],
    ['pages/MyServers.tsx', 1],
    ['pages/Users.tsx', 1],
  ];
  for (const [file, count] of renamed) {
    const text = readFileSync(join(SRC, file), 'utf8');
    const hidden = text.match(/<th scope="col"><span className="visually-hidden">(\w+)<\/span><\/th>/g) ?? [];
    assert.equal(
      hidden.length,
      count,
      `${file} should carry ${count} hidden-labelled header cell(s); found ${hidden.length}`,
    );
    for (const h of hidden) {
      const name = />(\w+)<\/span>/.exec(h)?.[1] ?? '';
      assert.ok(
        name === 'Actions' || name === 'Select',
        `${file} names a column "${name}" — the convention is Actions / Select, not a generic word (#211, #214)`,
      );
    }
  }
});