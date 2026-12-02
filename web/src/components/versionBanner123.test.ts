// Source pin for #123 — the red "out of date" banner must name each newer peer
// with its KIND (spoke|hub|remote) beside the name, so a machine name that
// looks like hex (a Docker container ID) reads as a machine, not a version
// hash. Same idiom as NoticeStack.test.ts (no DOM harness: read the source,
// fail the suite when the invariant disappears). The decide logic that feeds
// this arm lives in updatecheck.ts and is pinned in updatecheck.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./VersionBanner.tsx', import.meta.url), 'utf8');

test('#123 the error arm renders each peer as "<kind> <name> (<version>)"', () => {
  // The exact template the newerThan map builds. Dropping `${w.kind}` (the
  // pre-#123 shape was `${w.name} (${w.version})`) breaks this pin.
  assert.match(
    src,
    /newerThan\.map\(\(w\) => `\$\{w\.kind\} \$\{w\.name\} \(\$\{w\.version\}\)`/,
    'error arm must render kind + name + version per peer',
  );
});

test('#123 the kind rides the newerThan list, not some unrelated string', () => {
  // Guard against a pin that would pass on a stray `w.kind` elsewhere: the
  // kind must sit INSIDE the newerThan map template, immediately before the
  // name it qualifies.
  const map = src.match(/newerThan\.map\(\(w\) => `([^`]*)`/);
  assert.ok(map, 'the newerThan map template is present');
  assert.equal(map![1], '${w.kind} ${w.name} (${w.version})');
});
