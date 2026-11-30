// Ticket #93: the TLS host-name box carries the certificate's names, so
// rotating a cert means editing the old set instead of retyping every SAN
// from memory (a forgotten one breaks a pinned connector). The rule itself
// lives in a pure module and is tested as behavior; the wiring in
// Settings.tsx is source-pinned (no DOM harness here — the settingsPut.ts
// pattern).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { seedHosts, sansText } from './tlsSans.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const page = src('./pages/Settings.tsx');

test('#93 opening the form starts from the current certificate’s SANs', () => {
  assert.equal(
    seedHosts({ configured: true, sans: ['relay.example.fi', '10.0.2.5'] }, []),
    'relay.example.fi\n10.0.2.5',
  );
  // one name per line is the shape the generate form parses (newline or comma)
  assert.deepEqual(sansText(['a', 'b']).split('\n'), ['a', 'b']);
});

test('#93 after a delete the just-deleted set still fills the box', () => {
  // The server has no cert left to read, so the kept set is what an immediate
  // re-generate starts from.
  assert.equal(
    seedHosts({ configured: false }, ['relay.example.fi', 'spoke.example.fi']),
    'relay.example.fi\nspoke.example.fi',
  );
  assert.equal(seedHosts(null, ['x.example']), 'x.example');
});

test('#93 a live certificate always wins over the kept set', () => {
  // A stale kept list must never be the starting point beside a real cert.
  assert.equal(seedHosts({ configured: true, sans: ['new.example'] }, ['old.example']), 'new.example');
});

test('#93 nothing to seed is an empty box, never "undefined"', () => {
  assert.equal(seedHosts(null, []), '');
  assert.equal(seedHosts({ configured: false, sans: [] }, []), '');
  assert.equal(sansText(undefined), '');
});

test('#93 the box is editable and rendered in both states', () => {
  // One shared element, used by the configured and the empty view.
  assert.equal((page.match(/\{hostsBox\}/g) ?? []).length, 2, 'both branches render the same box');
  assert.match(page, /setHeld\(true\);\s*\n\s*setHosts\(e\.target\.value\);/);
  assert.doesNotMatch(page, /<textarea[^>]*(readOnly|disabled)/, 'the seed is a starting point, not a locked field');
});

test('#93 the seed follows the cert but never overwrites what the admin typed', () => {
  assert.match(page, /const wanted = seedHosts\(view, keptSans\);/);
  assert.match(
    page,
    /if \(!held && wanted !== seed\) \{\s*\n\s*setSeed\(wanted\);\s*\n\s*setHosts\(wanted\);/,
    'an unheld box reseeds when the view changes; held text is left alone',
  );
});

test('#93 the hand-back waits for the re-read and seeds the committed names', () => {
  // useLoad keeps the OLD view through a refetch and after a failed one, so a
  // hand-back before the reload re-seeded the box from that stale view — the
  // pre-generate names on screen, staying there when the reload failed
  // (#93 review). The box is handed back after the re-read, seeded to what
  // was just committed rather than to null.
  const gen = page.slice(page.indexOf('const generate = async'), page.indexOf('const remove = async'));
  const reload = gen.indexOf('await tls.reloadAsync()');
  const hand = gen.indexOf('setSeed(generated)');
  assert.ok(reload > 0 && hand > reload, 'the hand-back must follow the re-read, never precede it');
  assert.match(gen, /const generated = sansText\(list\);/, 'seeded from the names just committed');
  assert.match(gen, /refreshed = false/, 'a failed re-read is noticed');
  assert.match(gen, /setHeld\(!refreshed\)/, 'with no fresh view the box is held, not followed');
  assert.doesNotMatch(page, /setSeed\(null\)/, 'a null seed re-seeds from whatever view is on screen');
  // The delete hands back in the same shape.
  const del = page.slice(page.indexOf('const remove = async'));
  assert.ok(
    del.indexOf('setSeed(kept)') > del.indexOf('await tls.reloadAsync()'),
    'the kept set is applied after the re-read too',
  );
});

test('#93 the delete reads the SANs before the server forgets them', () => {
  const grab = page.indexOf('const deleted = view?.sans ?? []');
  const del = page.indexOf('await api.tlsDelete()');
  assert.ok(grab > 0 && del > 0 && grab < del, 'the set must be captured before the DELETE lands');
  assert.match(page, /setKeptSans\(deleted\)/);
});
