// Pins the retention select model (see retention.ts): a server value
// outside the presets must appear as a labelled custom option, or the
// controlled select renders blank and hides the real window (finding B117).
import test from 'node:test';
import assert from 'node:assert/strict';
import { RETENTION_PRESETS, retentionOptions } from './retention.ts';

test('preset values render exactly the preset list', () => {
  for (const v of RETENTION_PRESETS) {
    const opts = retentionOptions(v);
    assert.deepEqual(opts.map((o) => o.value), RETENTION_PRESETS);
    assert.ok(!opts.some((o) => o.label.includes('custom')));
  }
  assert.equal(retentionOptions(0)[0].label, 'Keep forever (default)');
  assert.equal(retentionOptions(90).find((o) => o.value === 90)?.label, '90 days');
});

test('an out-of-band value joins the list as a labelled custom option', () => {
  const opts = retentionOptions(60);
  assert.deepEqual(opts.map((o) => o.value), [0, 30, 60, 90, 180, 365, 730]);
  assert.equal(opts.find((o) => o.value === 60)?.label, '60 days (custom)');
});

test('custom values beyond the presets append at the end', () => {
  const opts = retentionOptions(1095);
  assert.equal(opts.at(-1)?.value, 1095);
  assert.equal(opts.at(-1)?.label, '1095 days (custom)');
});

test('even a nonsensical out-of-band value stays visible (show the truth)', () => {
  const opts = retentionOptions(7);
  assert.ok(opts.some((o) => o.value === 7 && o.label === '7 days (custom)'));
});

test('a value that is not a day count gets no fabricated option (#50)', () => {
  // NaN (missing field) and a negative (out-of-band write) cannot be shown
  // as "N days" honestly — the presets alone render.
  assert.deepEqual(retentionOptions(Number.NaN).map((o) => o.value), RETENTION_PRESETS);
  assert.deepEqual(retentionOptions(-30).map((o) => o.value), RETENTION_PRESETS);
});
