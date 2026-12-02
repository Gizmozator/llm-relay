-- 0036: declared modalities (#119).
--
-- models.input_modalities / models.output_modalities — what a model eats
-- and what it produces, as CSV over the fixed enum text|image|video|audio
-- (stored sorted+deduped, e.g. "text,image"). The defaults 'text'/'text'
-- are honest for every row that exists today: every model predating this
-- migration is a text-in/text-out chat model, so existing rows need no
-- backfill. Unknown tokens that ever appear in a column parse to nothing
-- (displayed raw, never matched) — the enum is fixed so client-visible
-- typos cannot hide in a free-text field.
--
-- models.modalities_source — 'auto' | 'manual': 'auto' means nobody chose
-- the values (discovery seeded them or they are the plain default); ANY
-- admin/owner PATCH flips the pair to 'manual', and a re-scan never
-- touches a row's modalities after creation, so the backend owner's word
-- is final. The drawer's re-detect action re-seeds from the engine and
-- resets the source to 'auto'.
ALTER TABLE models ADD COLUMN input_modalities TEXT NOT NULL DEFAULT 'text';
ALTER TABLE models ADD COLUMN output_modalities TEXT NOT NULL DEFAULT 'text';
ALTER TABLE models ADD COLUMN modalities_source TEXT NOT NULL DEFAULT 'auto';
