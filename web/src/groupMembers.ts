// Pure group-member-editor logic (no JSX, so `node --test` can pin it — same
// pattern as groupPatch.ts). The members modal runs these three steps in
// order when it saves:
//
//   stored members --seedMembers/weightSeed--> draft text --memberWeightError-->
//   ok? --memberPatchMembers--> the PATCH member list
//
// They live in one module because they must agree: whatever the seed writes
// into a field, the validator has to accept and the payload has to carry
// unchanged. When they disagreed (#160) a bench-seeded weight made EVERY
// membership edit unsavable, because the group PATCH replaces the whole list.
import { fixedNotation, parseNumInput } from './numinput.ts';
import type { GroupMemberInput } from './api.ts';

/** One row of the draft: the weight is the raw field text ("" = "auto", i.e.
 *  seed from the model's benchmark speed). */
export interface MemberDraft {
  model_id: number;
  weight: string;
}

/** The stored weight of a member, as the API returns it. */
export interface StoredMember {
  model_id: number;
  weight: number;
}

/**
 * Seed the member-editor draft with the RAW stored weight, not the
 * display-rounded fmtWeight: the PATCH is a full replace, so seeding a
 * rounded value would silently rewrite a bench-seeded weight (e.g.
 * 137.4567 → 137.46) on every unrelated edit. String() is the shortest
 * round-tripping form, so an untouched field re-sends the stored value
 * verbatim — except in exponent notation (below 1e-6 or ≥ 1e21), which
 * the strict parser rejects, so those are spelled out in fixed notation.
 *
 * The spelling-out must not round (#162). `toLocaleString(…, {maximumFraction-
 * Digits: 20})` did: 5.616070000003655e-9 seeded "0.00000000561607", which
 * parses back to a DIFFERENT weight, so opening the editor to add one member
 * rewrote another member's weight — the exact silent rewrite this seed exists
 * to prevent. fixedNotation moves the point in String()'s own digits instead,
 * so the seed is lossless: every weight in [MIN_NORMAL, 1e21) re-sends the
 * stored double verbatim. At or above 1e21 the parser still refuses the seed
 * (#140), which is loud — an error on the row, and since #163 one that names the
 * range and its fix instead of a typo — and never a different number.
 * A weight ≤0 should never be stored (the API seeds it from the benchmark at
 * write time); the blank branch is defensive for hand-written rows — it
 * drafts such a member as "auto" instead of a literal 0 the validator would
 * reject (#160: that shortest form can be 16–17 significant digits long, so
 * the parser must accept an exact round-trip rather than cap the digits).
 */
export const weightSeed = (w: number) =>
  /[eE]/.test(String(w)) ? fixedNotation(String(w)) : String(w);

/** Build the whole draft from the stored members (see weightSeed). */
export const seedMembers = (members: readonly StoredMember[]): MemberDraft[] =>
  members.map((m) => ({ model_id: m.model_id, weight: m.weight > 0 ? weightSeed(m.weight) : '' }));

/**
 * The member-weight ceiling, mirroring `store.MaxMemberWeight`
 * (internal/store/fedmaterialize.go, #163/#166) — the ONE constant the admin
 * doors and the federation wire path all consult; internal/api/admin.go only
 * reads it (`if v > store.MaxMemberWeight`). The API refuses to store anything
 * larger, so a weight above it is a mistake rather than a share of traffic. It
 * exists because a weight at or above 1e21 cannot be spelled back by the strict
 * parser — there the fixed digits name a DIFFERENT double, and #140's refusal
 * of that band stays — and one such stored weight blocks EVERY membership
 * edit, because the group PATCH replaces the whole member list.
 *
 * This is a hand-copied mirror with no compile-time link to the Go constant, so
 * it drifts silently if the server bound ever moves: the pin is
 * internal/store/memberweight166_test.go, and that is where to look when
 * changing the ceiling.
 *
 * In the editor this number is only the line between the two refusals below
 * ("out of range" vs "not a number"), deliberately not a second validator: the
 * parser names every double below 1e21 exactly, and #162's guarantee is that
 * whatever it names round-trips untouched. Refusing a value the parser is happy
 * with would break that guarantee to catch a case the API already reports.
 */
export const WEIGHT_MAX = 1e12;

/** The complaint about text that is not a usable number at all (#160's wording,
 *  unchanged: it is what a typo or a rounding digit string deserves). */
const notANumber = (label: string) =>
  `Weight for ${label} must be a positive number (digits, one . or , ` +
  `separator) — leave it blank to seed from the model's benchmark speed.`;

/**
 * The complaint about a weight that is a real number but too big to store
 * (#163). Distinct from notANumber on purpose: this field was usually not typed
 * at all — the editor pre-filled it with a stored weight — so "must be a
 * positive number" reads as a typo complaint about a number nobody typed. What
 * the operator needs is which row is wrong and that clearing it fixes it.
 */
const outOfRange = (label: string) =>
  `Weight for ${label} is out of range — the stored value is larger than any ` +
  `weight this relay can use (max ${WEIGHT_MAX}); clear the field to re-seed ` +
  `it from the model's benchmark speed.`;

/**
 * Whether text the strict parser refused is a stored weight that is simply too
 * big rather than a typo (#163). weightSeed writes a double's OWN name —
 * String(w), or that name with the point moved out of exponent notation — so a
 * field still holding exactly that spelling carries the stored value verbatim:
 * the parser refused it because at ≥ 1e21 its fixed spelling names a different
 * double (#140), not because anyone mistyped anything. Digits that would round
 * ("123456789012345678901") or a stray comma name no double at all, and the
 * typo message stays the honest answer for them.
 */
function storedWeightTooBig(w: string): boolean {
  const n = Number(w);
  return Number.isFinite(n) && n > WEIGHT_MAX && fixedNotation(String(n)) === w;
}

/**
 * Validate one draft weight; returns the error to show, or null when the row
 * is fine. Blank means "seed from the benchmark" (the field is omitted from
 * the PATCH); anything else must be a positive number, parsed with the SAME
 * strict rule as every numeric editor (no hex/exponent/thousands surprises —
 * Number() would read "0x10" as 16). A typed negative or unparseable value
 * must not silently collapse into the seed.
 *
 * A refusal then splits in two (#163): digits that are the exact name of a
 * double above the ceiling get the range message, everything else keeps the
 * "not a positive number" one.
 */
export function memberWeightError(weight: string, label: string): string | null {
  const w = weight.trim();
  if (w === '') return null;
  const n = parseNumInput(w);
  if (n !== null && n > 0) return null;
  return storedWeightTooBig(w) ? outOfRange(label) : notANumber(label);
}

/**
 * Build the PATCH member list from the draft (index = position). Call only
 * after every row passed memberWeightError: the weight is parsed with the
 * strict rule (a comma decimal would be NaN via bare Number()), so validation
 * guarantees the parse is non-null here.
 */
export function memberPatchMembers(members: readonly MemberDraft[]): GroupMemberInput[] {
  return members.map((m, i) => ({
    model_id: m.model_id,
    ...(m.weight.trim() === '' ? {} : { weight: parseNumInput(m.weight.trim()) as number }),
    position: i,
  }));
}
