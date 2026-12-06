// Pins the strict numeric-input contract (see numinput.ts): free-typed text
// is a strict number or invalid — never silently truncated to a numeric
// prefix. The price calculator commits whatever these return, so a loose
// parser here means silent mispricing (scan finding B91).
import test from 'node:test';
import assert from 'node:assert/strict';
import { fixedNotation, parseNumInput, parsePriceFields, posNumInput } from './numinput.ts';

test('parseNumInput accepts plain decimals, EU comma and the .5 / 5. shorthands', () => {
  assert.equal(parseNumInput('12'), 12);
  assert.equal(parseNumInput(' 12 '), 12);
  assert.equal(parseNumInput('0.000001'), 0.000001);
  assert.equal(parseNumInput('1,5'), 1.5); // EU decimal comma
  assert.equal(parseNumInput('.5'), 0.5);
  assert.equal(parseNumInput('5.'), 5);
  assert.equal(parseNumInput('0'), 0);
});

test('parseNumInput rejects anything a parseFloat would truncate', () => {
  assert.equal(parseNumInput('12abc'), null); // parseFloat: 12
  assert.equal(parseNumInput('1e3'), null); // parseFloat: 1000
  assert.equal(parseNumInput('0x10'), null); // parseFloat: 16
  assert.equal(parseNumInput(''), null);
  assert.equal(parseNumInput('.'), null);
  assert.equal(parseNumInput(','), null);
  assert.equal(parseNumInput('-1'), null); // unsigned rule
  assert.equal(parseNumInput('+1'), null);
  assert.equal(parseNumInput('1.2.3'), null);
  assert.equal(parseNumInput('1,000'), null); // ambiguous thousands separator
  assert.equal(parseNumInput('1 2'), null);
  assert.equal(parseNumInput('9'.repeat(400)), null); // would be Infinity
});

test('parseNumInput refuses values a double cannot carry exactly (#50)', () => {
  // Underflow: a non-zero decimal that rounds to 0 would commit as a free
  // price in the price editors.
  assert.equal(parseNumInput(`0.${'0'.repeat(320)}1`), null);
  assert.equal(parseNumInput('0.000001'), 0.000001); // a real 1-micro price still parses
  // Beyond 15 significant digits the committed number is a rounded
  // neighbour of the digits on screen — reject instead.
  assert.equal(parseNumInput('123456789012345678901'), null);
  assert.equal(parseNumInput('123456789012345'), 123456789012345); // 15 digits: exact
  assert.equal(parseNumInput('9'.repeat(300)), null); // finite, but not representable
});

test('posNumInput keeps only strict numbers > 0', () => {
  assert.equal(posNumInput('500'), 500);
  assert.equal(posNumInput('0.1'), 0.1);
  assert.equal(posNumInput('0'), null); // calculator needs > 0
  assert.equal(posNumInput('-5'), null);
  assert.equal(posNumInput('12abc'), null); // parseFloat would say 12
  assert.equal(posNumInput('1e3'), null); // parseFloat would say 1000
});

test('parsePriceFields parses the whole set or nothing', () => {
  assert.deepEqual(parsePriceFields(['0.7', '1.4', '0', '0.7']), [0.7, 1.4, 0, 0.7]);
  assert.deepEqual(parsePriceFields(['1,5', '2', '0', '2']), [1.5, 2, 0, 2]); // 1.5, not 1
  assert.equal(parsePriceFields(['12abc', '2', '0', '2']), null); // not 12
  assert.equal(parsePriceFields(['0.7', '-1', '0', '2']), null); // negatives never parse (unsigned rule)
  assert.equal(parsePriceFields(['0.7', '', '0', '2']), null); // empty is invalid
  assert.deepEqual(parsePriceFields([]), []);
});

test('a decimal that underflows to exactly 0 is rejected, not free (#50 ocr)', () => {
  // Below the smallest subnormal Number() gives 0; the old `n !== 0` guard
  // let it through and a price field committed "free".
  assert.equal(parseNumInput('0.' + '0'.repeat(400) + '1'), null);
  assert.equal(parseNumInput('0.' + '0'.repeat(320) + '1'), null); // subnormal
  assert.equal(parseNumInput('0'), 0); // a real zero still parses
  assert.equal(parseNumInput('0.000'), 0);
});

test('trailing fractional zeros are not significant digits (#50 ocr)', () => {
  // A double carries these exactly, so the 15-digit rule must not count them.
  assert.equal(parseNumInput('1.0000000000000000'), 1);
  assert.equal(parseNumInput('1234.0000000000000'), 1234);
  // Still rejects what a double cannot hold exactly. (#160 changed the pin
  // that used to sit here: '1.2345678901234567' is NOT such a value — it is
  // the shortest round-tripping form of a double, so the round-trip allowance
  // accepts it now. '1.23456789012345678' is 18 digits and really does round.)
  assert.equal(parseNumInput('1.23456789012345678'), null);
});

test('only zeros AFTER the separator are stripped — integer zeros stay significant (#140)', () => {
  // The old strip ran over the whole concatenated digit string, so a value
  // with a separator and >15 integer digits reduced to a short sig and
  // committed as a rounded neighbour: "100000000000000000000000.0" is 1e23,
  // which a double cannot hold exactly (nearest is 99999999999999991611392).
  assert.equal(parseNumInput('100000000000000000000000.0'), null);
  assert.equal(parseNumInput('1'.repeat(40) + '.0'), null);
  // The same digits WITHOUT the separator were always rejected — the two
  // shapes must agree now.
  assert.equal(parseNumInput('100000000000000000000000'), null);
  // Exactly-representable integer + fractional zeros still commit.
  assert.equal(parseNumInput('100000.0'), 100000);
  assert.equal(parseNumInput('0000000000000000000123'), 123); // leading zeros never significant
});

// #160: the group member editor seeds a bench weight from String(stored),
// whose shortest round-tripping form can be 16–17 significant digits. The
// 15-digit cap exists to stop SILENT ROUNDING, so a string that converts back
// to the same value must be accepted and anything that would change value must
// still be refused. Without this seam the two rules contradicted each other:
// the editor pre-filled a weight its own validator rejected.
test('a >15-digit input that round-trips exactly is accepted (#160)', () => {
  // The maintainer's real stored value: 16 significant digits, exact.
  assert.equal(parseNumInput('75.28718696522287'), 75.28718696522287);
  assert.equal(String(parseNumInput('75.28718696522287')), '75.28718696522287');
  // 17 significant digits is still a legal shortest form of a double.
  assert.equal(parseNumInput('137.45678901234567'), 137.45678901234567);
  assert.equal(parseNumInput('0.30000000000000004'), 0.30000000000000004);
  // A 16-digit integer below 2^53 is exact too.
  assert.equal(parseNumInput('1234567890123456'), 1234567890123456);
  // Padding that carries no value does not break the round-trip: leading
  // integer zeros, trailing fractional zeros and a bare trailing separator are
  // exactly what String() drops.
  assert.equal(parseNumInput('075.28718696522287'), 75.28718696522287);
  assert.equal(parseNumInput('75.2871869652228700'), 75.28718696522287);
  assert.equal(parseNumInput('1234567890123456.'), 1234567890123456);
  // The EU comma form is the SAME double, so it gets the same verdict: the
  // canon is built with a dot because String() only ever emits a dot.
  assert.equal(parseNumInput('75,28718696522287'), 75.28718696522287);
});

test('a >15-digit input that would round is still refused (#50 kept)', () => {
  // One digit off the exact value: the nearest double is ...87, so the field
  // would commit a number other than the digits on screen.
  assert.equal(parseNumInput('75.287186965222874'), null);
  assert.equal(parseNumInput('1.23456789012345678'), null);
  assert.equal(parseNumInput('12345678901234567'), null); // rounds to ...568
  assert.equal(parseNumInput('9999999999999999'), null); // rounds to 1e16
  // The #50 case verbatim: a pasted 21-digit id must not "save" as a
  // different 21-digit id.
  assert.equal(parseNumInput('123456789012345678901'), null);
  // Thousands-separator ambiguity is checked BEFORE the round-trip rule.
  assert.equal(parseNumInput('1,000'), null);
  // #140: String(1e23) is "1e+23", which no dot-only canon can match, so the
  // exponent-shaped inputs stay rejected.
  assert.equal(parseNumInput('100000000000000000000000.0'), null);
  assert.equal(parseNumInput('100000000000000000000000'), null);
  // Underflow and Infinity guards sit BEFORE the allowance and are untouched.
  assert.equal(parseNumInput(`0.${'0'.repeat(320)}1`), null);
  assert.equal(parseNumInput('9'.repeat(400)), null);
});

// #162: below 1e-6 the member editor has to spell the weight out in fixed
// notation (this parser admits no exponent), and the fixed form of a small double
// carries >15 counted digits — so the dot-only canon refused every weight the
// seed had to expand, and the seed worked around that by rounding. The canon now
// also matches the fixed spelling of an exponent-form String(): same digits, the
// point moved rather than re-rounded, so Number() returns the identical double.
test('the fixed spelling of an exponent-form double is accepted (#162)', () => {
  assert.equal(parseNumInput('0.000000005616070000003655'), 5.616070000003655e-9);
  assert.equal(parseNumInput('0.0000000000018939999989432935'), 1.8939999989432935e-12);
  assert.equal(parseNumInput('0.0000003333333333333333'), 3.333333333333333e-7); // #160 refused this
  // Padding still carries no value: dropping the leading integer zero or adding a
  // trailing fractional zero is the same double and so the same verdict.
  assert.equal(parseNumInput('.000000005616070000003655'), 5.616070000003655e-9);
  assert.equal(parseNumInput('0.0000000056160700000036550'), 5.616070000003655e-9);
  // The EU comma is the same double and keeps the same verdict (#160 rule).
  assert.equal(parseNumInput('0,000000005616070000003655'), 5.616070000003655e-9);
});

test('#162 did not weaken the refusals around it', () => {
  // Exponent TEXT is still not input: "1e-9" is what a spreadsheet pastes, and the
  // seed never emits it.
  assert.equal(parseNumInput('1e-9'), null);
  assert.equal(parseNumInput('1e3'), null);
  // Small AND not the shortest form of a double: the committed double would
  // differ from the digits on screen, so #50 still applies at the small end.
  assert.equal(parseNumInput('0.000000001234567890123456789'), null);
  assert.equal(parseNumInput('0.0000000056160700000036550000000000001'), null);
  assert.equal(parseNumInput('0.00000033333333333333334'), null); // one digit off the exact value
  // The ≥ 1e21 end keeps its #140 refusal: the fixed spelling of "1e+23" is a
  // round number whose double is 99999999999999991611392.
  assert.equal(parseNumInput('1000000000000000000000'), null); // 1e21
  assert.equal(parseNumInput('1500000000000000000000'), null); // 1.5e21
  assert.equal(parseNumInput('100000000000000000000000'), null); // 1e23
  // The subnormal rule (#141) sits before the canon and is untouched, in either
  // notation.
  assert.equal(parseNumInput('0.' + '0'.repeat(307) + '1234567890123456'), null);
  assert.equal(parseNumInput(`0.${'0'.repeat(320)}1`), null);
});

// #163: the member-weight ceiling lives in the API and in the member editor, NOT
// here. Moving it into this parser would refuse honest values in every other
// numeric field the dashboard shares this parser for, and the ceiling is not what
// keeps the member editor honest anyway — the round-trip canon is. This parser's
// only business stays "do these digits name this double": a question of honesty,
// never of magnitude.
test('a large value that names a double exactly is still accepted (#163: magnitude is not the parser\'s)', () => {
  assert.equal(parseNumInput('1000000000000'), 1e12); // the weight ceiling itself
  assert.equal(parseNumInput('10000000000000'), 1e13); // past it: still a number
  assert.equal(parseNumInput('5000000000000000'), 5e15); // a legacy stored weight
  assert.equal(parseNumInput('1234567890123456'), 1234567890123456);
  assert.equal(parseNumInput('999999999999999'), 999999999999999); // 15 digits, exact
});

test('fixedNotation is total: an absurd exponent is passed through, not expanded', () => {
  // The helper is exported, and `'0'.repeat(1e9)` throws RangeError. Neither
  // call site can reach it (both pass `String()` of a finite double, |exp| ≤
  // 324), so this pins the guard rather than a live path: a name that is not a
  // double's is returned unchanged, so the caller's comparison fails and the
  // input is refused — never a gigabyte string and never a throw.
  assert.equal(fixedNotation('1e+1000000000'), '1e+1000000000');
  assert.equal(fixedNotation('1e-1000000000'), '1e-1000000000');
  // The bound is generous, so real doubles still expand: 5e-324 is the smallest
  // positive double and needs ~324 places.
  assert.equal(fixedNotation('5e-324'), '0.' + '0'.repeat(323) + '5');
  assert.equal(Number(fixedNotation('5.616070000003655e-9')), 5.616070000003655e-9);
});
