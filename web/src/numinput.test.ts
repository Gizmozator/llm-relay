// Pins the strict numeric-input contract (see numinput.ts): free-typed text
// is a strict number or invalid — never silently truncated to a numeric
// prefix. The price calculator commits whatever these return, so a loose
// parser here means silent mispricing (scan finding B91).
import test from 'node:test';
import assert from 'node:assert/strict';
import { parseNumInput, parsePriceFields, posNumInput } from './numinput.ts';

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
  // Still rejects what a double cannot hold exactly.
  assert.equal(parseNumInput('1.2345678901234567'), null);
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
