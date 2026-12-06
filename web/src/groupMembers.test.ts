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
import { memberPatchMembers, memberWeightError, seedMembers, weightSeed, WEIGHT_MAX } from './groupMembers.ts';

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

/** Smallest normal double — below it the parser refuses (#141), by design. */
const MIN_NORMAL = 2 ** -1022;

/** mulberry32: a fixed-seed PRNG, so the property tests below are reproducible. */
function prng(seed: number): () => number {
  let a = seed;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** A random double with a full 53-bit mantissa at binary exponent `e`, so the
 *  shortest form really is 16–17 digits — the values that break a rounding seed. */
const randDouble = (rand: () => number, e: number) =>
  (Math.floor(rand() * 2 ** 32) * 2 ** 21 + Math.floor(rand() * 2 ** 21)) * 2 ** e;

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

// #162: the exponent fallback used toLocaleString(…, {maximumFractionDigits: 20}),
// which ROUNDS — so a stored weight whose shortest form is an exponent seeded as
// a different number, and saving rewrote it (the silent rewrite #160 exists to
// prevent, surviving below 1e-6). The seed now moves the decimal point inside
// String()'s own digits instead, so it is lossless.
test('#162 the two weights the reviewer measured round-trip exactly', () => {
  assert.equal(weightSeed(5.616070000003655e-9), '0.000000005616070000003655');
  assert.notEqual(weightSeed(5.616070000003655e-9), '0.00000000561607'); // the rounded draft
  assert.ok(Object.is(roundTrip(5.616070000003655e-9), 5.616070000003655e-9));

  assert.equal(weightSeed(1.8939999989432935e-12), '0.0000000000018939999989432935');
  assert.notEqual(weightSeed(1.8939999989432935e-12), '0.000000000001894');
  assert.ok(Object.is(roundTrip(1.8939999989432935e-12), 1.8939999989432935e-12));
});

test('#162 a small weight the parser used to REFUSE is lossless too', () => {
  // The other half of the band: #160 left these refused, because the fixed form
  // carries >15 counted digits and String() is an exponent, so the dot-only
  // canon could never match.
  assert.equal(weightSeed(3.333333333333333e-7), '0.0000003333333333333333');
  assert.ok(Object.is(roundTrip(3.333333333333333e-7), 3.333333333333333e-7));
});

test('#162 a weight at or above 1e21 fails loudly instead of drafting a neighbour', () => {
  // Absurd for a tok/s weight, but the rule is lossless-or-loud, never different:
  // the parser keeps its #140 refusal of the ≥1e21 exponent band, so the row
  // shows an error rather than saving a rounded value. #163 renamed that error
  // (see the two pins below): the field was pre-filled, so "must be a positive
  // number" read as a typo complaint about digits nobody typed.
  for (const w of [1e21, 1.5e21, 1e23]) {
    const draft = seedMembers([{ model_id: 7, weight: w }]);
    assert.match(memberWeightError(draft[0].weight, LABEL), /out of range/);
  }
});

test('#162 the realistic band [1e-6, 1e21) seeds exactly as it did before', () => {
  // This band had zero failures and must not regress: no exponent, so the seed
  // is still String(w) byte for byte.
  const rand = prng(4242);
  let n = 0;
  for (let i = 0; i < 20000; i++) {
    const w = randDouble(rand, Math.floor(rand() * 90) - 73);
    if (!(w >= 1e-6 && w < 1e21)) continue;
    n++;
    assert.equal(weightSeed(w), String(w), 'no re-formatting where nothing was broken');
    assert.ok(Object.is(roundTrip(w), w), String(w));
  }
  assert.ok(n > 15000, `expected a broad sample, got ${n}`);
});

test('#162 property: over [5e-324, 1e21) the seed is lossless or loud — never different', () => {
  // Deterministic PRNG on purpose: a property test that cannot be re-run exactly
  // is worse than none. The claim is the ticket's: parse(weightSeed(w)) === w, or
  // an explicit refusal — never a third number.
  const rand = prng(20261206);
  let lossless = 0;
  let refused = 0;
  for (let i = 0; i < 20000; i++) {
    const w = randDouble(rand, -1074 + Math.floor(rand() * 1091)); // subnormal → ~1e21
    if (!(w > 0) || !(w < 1e21)) continue;
    const draft = seedMembers([{ model_id: 7, weight: w }]);
    const err = memberWeightError(draft[0].weight, LABEL);
    // The ONLY band that still refuses is the subnormal one, and that is the
    // parser's standing #141 MIN_NORMAL rule, not a seed failure.
    assert.equal(err === null, w >= MIN_NORMAL, `${String(w)} → ${draft[0].weight}: ${err}`);
    if (err === null) {
      lossless++;
      assert.ok(Object.is(memberPatchMembers(draft)[0].weight, w), `${String(w)} was rewritten`);
    } else {
      refused++;
    }
  }
  assert.ok(lossless > 15000, `expected a broad lossless sample, got ${lossless}`);
  assert.ok(refused > 0, 'the sample should cover the subnormal band too');
});

test('#160 a weight that would round is still refused (the #50 guard holds)', () => {
  // Hand-typed 17 digits whose nearest double is a different number: the
  // validator must say so instead of committing a rounded neighbour.
  assert.match(memberWeightError('75.287186965222874', LABEL), /must be a positive number/);
  assert.match(memberWeightError('123456789012345678901', LABEL), /must be a positive number/);
  assert.match(memberWeightError('1,000', LABEL), /must be a positive number/);
  assert.match(memberWeightError('100000000000000000000000.0', LABEL), /must be a positive number/);
});

// #163: the two refusals are different problems and must not share a sentence.
// The ≥1e21 band is a STORED value the parser cannot name — the operator typed
// nothing — so it gets the range message, which names the bound and the fix
// (clear the field). Digits that would round, like every case in the test above,
// are a typo complaint and keep the old wording.
test('#163 the out-of-range message is not the not-a-number message', () => {
  const tooBig = memberWeightError(weightSeed(1e21), LABEL) ?? '';
  assert.match(tooBig, /out of range/);
  assert.match(tooBig, /1000000000000/); // states the bound it means
  assert.match(tooBig, /clear the field/i); // and the way out
  assert.match(tooBig, /benchmark/);
  assert.doesNotMatch(tooBig, /must be a positive number/);

  const notANumber = memberWeightError('abc', LABEL) ?? '';
  assert.match(notANumber, /must be a positive number/);
  assert.doesNotMatch(notANumber, /out of range/);
});

test('#163 the range message marks the band the parser cannot name, not size alone', () => {
  // The ceiling is the API's rule; the editor only names it where the parser has
  // already refused. Below 1e21 the parser names every double exactly, so #162's
  // lossless band stays untouched — a huge-but-spellable weight still saves from
  // the row, and the API is what refuses it, with the same advice this message
  // gives. Mirroring the bound as a second validator here would break #162 to
  // catch a case the server already reports clearly.
  assert.equal(WEIGHT_MAX, 1e12); // mirrors maxMemberWeight in internal/api/admin.go
  assert.equal(memberWeightError('1000000000000', LABEL), null); // the ceiling itself
  assert.equal(memberWeightError('5000000000000000', LABEL), null); // 5e15: spellable
  // At 1e21 the digits stop naming the double, and THAT refusal is what the
  // range message exists for.
  assert.match(memberWeightError(weightSeed(1e21), LABEL) ?? '', /out of range/);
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
