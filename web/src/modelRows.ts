// The ONE normaliser for model-row lists crossing the wire into the UI (#289).
//
// The drift law (#265 LineChart `toValues`, #286 fedperf `toBucketArray`, same
// rule, new module on purpose): `??` covers NULLISH only, so a wire field that
// arrives as a truthy non-array — string, number, boolean, object, array-like —
// rides an `x ?? []` fold straight into `.map`/`.filter` and throws. Where the
// fold sits in a render path (BackendSyncModal's `probe_?.models` memo) that
// throw takes the view down to the ErrorBoundary fallback until reload; where
// it sits in a promise chain (the probe's `.then`) it degrades to an error
// banner. Both fates were probed live on the pristine tree (#289, all eight
// drift shapes at every seam).
//
// The contract, stated plainly:
// - the input is `unknown` ON PURPOSE — a typed parameter (`T[] | null`) is a
//   compile-time assertion the wire does not honour, which is the whole defect;
// - a REAL array passes through UNCHANGED, by reference, elements never
//   rewritten or copied — healthy traffic is observably identical to the raw
//   read (pinned by reference identity in backendSyncDrift289.test.ts);
// - anything else folds to `[]`: drift projects to NO rows. It is never parsed
//   into invented rows (a numeric string is not a model list) and never padded
//   — fabricating rows the wire never sent would be worse than absence;
// - callers name the element type at the call site (`toModelRows<ProbeModel>(…)`),
//   which is where the honest typing lives: the guard cannot check elements,
//   but it can refuse to pretend a non-array is a list.
//
// Deliberately NOT shared with fedperf.ts's `toBucketArray` or LineChart's
// `toValues` despite the identical shape: those are numeric-bucket and
// number-value normalisers in modules with their own contracts, and this seam
// carries lists of model objects (ProbeModel / CatalogModel) — the #289 ticket
// sanctions a local, honestly-typed guard over cross-module coupling. Pure
// leaf (no imports, no React): importable by `node --test` per the tsconfig's
// pure-leaf convention, which is what lets the behaviour pins direct-import it.
export function toModelRows<T>(v: unknown): T[] {
  return Array.isArray(v) ? (v as T[]) : [];
}
