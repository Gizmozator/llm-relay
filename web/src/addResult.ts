// The ADD-RESULT seam normaliser (#291): `POST /api/backends/{id}/models`
// answers `201 {"created":[…],"skipped":[…]}` (api-contract.md:67 user
// surface, :148 admin twin), and BackendSyncModal's addSelected handler
// consumes BOTH fields OUTSIDE its try — deliberately: a throw from the
// parent's toast handler must not surface as an add-failure banner and
// re-arm the button for a duplicate submit. request<T> (api.ts)
// JSON.parses and CASTS, so the AddModelsResult type is an assertion on
// parsed JSON, not a guard: a wire field that arrived as a truthy non-array
// rode the raw reads (frame 0ec8c372, pre-fold: the `for (const c of
// res.created)` loop, the `res.created.length` / `res.skipped ?? []`
// reads at the onAdded call → the parent pages' addModelsToastText
// `.length`/`.join`) straight into a handler-phase TypeError that skipped
// setAdding(false)/setChecked(...) — the modal froze on "Adding…" with
// dismissable={!adding} locking every other exit (the #50 freeze class;
// mechanism pinned shape-by-shape in web/src/addResultDrift291.test.ts).
//
// Same drift law and projection as #289's LIST seams (modelRows.ts): real
// arrays pass through BY REFERENCE, elements never rewritten; drift projects
// to ZERO rows — never parsed into invented rows (a numeric string is not a
// model list), never padded. Both list folds DELEGATE to toModelRows —
// reused, not duplicated (#289's module owns the list-fold contract; this
// leaf adds only the result-envelope read the two fields hang off: a
// drifted or nullish RESULT OBJECT folds to empty lists too, because
// `res.created` on null is the same handler-phase freeze — the container
// guard is part of consuming the fields, NOT whole-object validation).
// Element-FIELD reads inside rows (c.upstream_model, m.input_modalities)
// are NOT covered and deliberately stay out: the app-wide
// whole-object-validation posture (#289's boundary, unchanged).
//
// Pure leaf (one import — #289's sibling normaliser, explicit `.ts`
// specifier per the tsconfig's pure-leaf convention): importable by
// `node --test`, which is what lets the behaviour pins direct-import it
// (addResultDrift291.test.ts).
import { toModelRows } from './modelRows.ts';

/** The created-row shape of the wire result — the local mirror of
 *  AddModelsResult['created'][number] (BackendModals.tsx), kept here so the
 *  leaf stays component-free; the envelope type is an assertion on parsed
 *  JSON, this one is the post-fold guarantee. */
type CreatedRow = { id: number; name: string; upstream_model: string };

/** An add result AFTER the fold: both list fields GUARANTEED arrays —
 *  AddModelsResult minus the optionality (`skipped` is always present). */
export interface AddResultLists {
  created: CreatedRow[];
  skipped: string[];
}

export function foldAddResult(v: unknown): AddResultLists {
  const r = (v !== null && typeof v === 'object' ? v : {}) as Record<string, unknown>;
  return { created: toModelRows<CreatedRow>(r.created), skipped: toModelRows<string>(r.skipped) };
}
