// Pins the group member-editor seam (see groupMembers.ts): stored weight →
// seed text → save() validator → PATCH payload. #160: a bench-seeded weight
// whose shortest form is 16–17 significant digits seeded a value the strict
// parser refused, so the modal could not be saved at all — and because the
// group PATCH replaces the whole member list, ONE such weight blocked every
// membership edit (adding a member, reordering, another row's weight).
//
// Pure-logic test on purpose: this repo's web suite is `node --test` over pure
// modules plus source pins (there is no DOM harness), and these three calls are
// exactly what GroupMembersModal.save() runs now that they live in one module.
// The source pin at the bottom keeps the page wired to them.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { memberPatchMembers, memberWeightError, seedMembers, weightSeed } from './groupMembers.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const LABEL = 'Qwen @ bench';

/** Significant digits of a plain decimal string (same rule as the parser). */
const sigDigits = (s: string) => {
  const [i, f = ''] = s.split('.');
  return (i.replace(/^0+/, '') + f.replace(/0+$/, '')).length;
};

/** The modal's whole path for one stored weight: seed → validate → payload. */
function roundTrip(weight: number): number | undefined {
  const draft = seedMembers([{ model_id: 7, weight }]);
  assert.equal(memberWeightError(draft[0].weight, LABEL), null, 'seeded text must validate');
  return memberPatchMembers(draft)[0].weight;
}

test('#160 a 16-digit bench-seeded weight survives seed → validate → PATCH', () => {
  const w = 75.28718696522287; // the stored value from the bug report
  assert.equal(sigDigits(String(w)), 16); // sanity: it really is past the old cap
  assert.equal(weightSeed(w), '75.28718696522287'); // raw, not display-rounded
  assert.ok(Object.is(roundTrip(w), w), 'the PATCH must carry the stored weight verbatim');
});

test('#160 a 17-digit bench-seeded weight survives the same round trip', () => {
  const w = 137.45678901234567; // String() shortest form is 17 significant digits
  assert.equal(sigDigits(String(w)), 17);
  assert.equal(weightSeed(w), '137.45678901234567');
  assert.ok(Object.is(roundTrip(w), w));
});

test('#160 the seed is the raw weight, never the display-rounded one', () => {
  // The seed exists so an unrelated edit cannot rewrite a bench weight; a
  // rounded seed (137.4567 → 137.46) would silently change routing weights.
  assert.equal(weightSeed(137.4567), '137.4567');
  assert.notEqual(weightSeed(137.4567), '137.46');
  assert.ok(Object.is(roundTrip(137.4567), 137.4567));
  // Exponent notation is spelled out in fixed form: the strict parser admits no
  // exponent, so "1e-7" would be an un-savable seed.
  assert.equal(weightSeed(0.0000001), '0.0000001');
  assert.ok(Object.is(roundTrip(0.0000001), 0.0000001));
});

test('#160 a weight that would round is still refused (the #50 guard holds)', () => {
  // Hand-typed 17 digits whose nearest double is a different number: the
  // validator must say so instead of committing a rounded neighbour.
  assert.match(memberWeightError('75.287186965222874', LABEL), /must be a positive number/);
  assert.match(memberWeightError('123456789012345678901', LABEL), /must be a positive number/);
  assert.match(memberWeightError('1,000', LABEL), /must be a positive number/);
  assert.match(memberWeightError('100000000000000000000000.0', LABEL), /must be a positive number/);
});

test('blank seeds from the benchmark: the weight key is left out of the PATCH', () => {
  // A stored weight ≤0 should never happen (the API seeds it at write time);
  // such a row drafts as "auto" rather than a literal 0 the validator rejects.
  const draft = seedMembers([{ model_id: 7, weight: 0 }]);
  assert.deepEqual(draft, [{ model_id: 7, weight: '' }]);
  assert.equal(memberWeightError('', LABEL), null);
  const [entry] = memberPatchMembers(draft);
  assert.equal('weight' in entry, false, 'blank must omit the key, not send 0');
  assert.equal(entry.position, 0);
});

test('the whole draft is sent: positions, untouched long weights, edited rows', () => {
  // The PATCH replaces the whole list, so every row rides along — including a
  // neighbour with a 16-digit weight that has nothing to do with this edit.
  const draft = seedMembers([
    { model_id: 1, weight: 75.28718696522287 },
    { model_id: 2, weight: 1 },
    { model_id: 3, weight: 0 },
  ]);
  draft[1].weight = '2,5'; // EU comma, as typed
  for (const m of draft) assert.equal(memberWeightError(m.weight, LABEL), null);
  assert.deepEqual(memberPatchMembers(draft), [
    { model_id: 1, weight: 75.28718696522287, position: 0 },
    { model_id: 2, weight: 2.5, position: 1 },
    { model_id: 3, position: 2 },
  ]);
});

test('memberWeightError keeps the wording the operator reads', () => {
  assert.equal(
    memberWeightError('abc', 'M @ b'),
    'Weight for M @ b must be a positive number (digits, one . or , separator) ' +
      "— leave it blank to seed from the model's benchmark speed.",
  );
  assert.match(memberWeightError('-1', 'M @ b') ?? '', /Weight for M @ b/);
  assert.equal(memberWeightError('0', 'M @ b') !== null, true); // 0 means free/auto, not a weight
  assert.equal(memberWeightError(' 12 ', 'M @ b'), null); // surrounding blanks are fine
});

test('the modal is wired to the pinned seed/validate/payload trio', () => {
  const page = src('./pages/AdminModels.tsx');
  assert.match(page, /seedMembers\(group\.members\)/);
  assert.match(page, /memberWeightError\(m\.weight, label\(m\.model_id\)\)/);
  assert.match(page, /onPatch\(\{ members: memberPatchMembers\(members\) \}\)/);
  // The page must not re-fork its own seed or validator: a second copy is how
  // #160 became possible (two rules, written apart, disagreeing unnoticed).
  assert.doesNotMatch(page, /const weightSeed/);
  assert.doesNotMatch(page, /parseNumInput/); // one parser call site: groupMembers.ts
  assert.doesNotMatch(page, /`Weight for \$\{/); // the message is built in ONE place
  // And the seed still writes the RAW stored weight through String().
  assert.match(src('./groupMembers.ts'), /: String\(w\);/);
});
