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
 * (#140), which is loud — an error on the row — and never a different number.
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
 * Validate one draft weight; returns the error to show, or null when the row
 * is fine. Blank means "seed from the benchmark" (the field is omitted from
 * the PATCH); anything else must be a positive number, parsed with the SAME
 * strict rule as every numeric editor (no hex/exponent/thousands surprises —
 * Number() would read "0x10" as 16). A typed negative or unparseable value
 * must not silently collapse into the seed.
 */
export function memberWeightError(weight: string, label: string): string | null {
  const w = weight.trim();
  if (w === '') return null;
  const n = parseNumInput(w);
  if (n !== null && n > 0) return null;
  return (
    `Weight for ${label} must be a positive number (digits, one . or , ` +
    `separator) — leave it blank to seed from the model's benchmark speed.`
  );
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
