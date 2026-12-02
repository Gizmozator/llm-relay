-- 0036: declared modalities (#119).
--
-- models.input_modalities / models.output_modalities — what a model eats
-- and what it produces, as CSV over the fixed enum text|image|video|audio
-- (stored sorted+deduped, e.g. "text,image"). The defaults 'text'/'text'
-- are the honest floor; rows predating this migration are SEEDED below
-- with the discovery name heuristics (a pre-existing whisper/-vision row
-- must not be born text/text while the same release's input gate would
-- block its real traffic). Unknown tokens that ever appear in a column
-- parse to nothing (displayed raw, never matched) — the enum is fixed so
-- client-visible typos cannot hide in a free-text field.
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

-- #119 ocr: rows added BEFORE this migration may already be multimodal
-- (whisper, *-vision, sd...). Declaring them text/text while the input
-- gate ships in the same release would 400 their real traffic, so seed
-- them with the same name heuristics discovery uses. SQLite LIKE is
-- ASCII case-insensitive, matching the Go table's lower+Contains; 'sdxl'
-- is subsumed by '%sd%' exactly as the Go table subsumes it. CSVs are
-- sorted+deduped like store.ModalitiesCSV writes them; a consistency test
-- (db_test) runs every Go-table marker through this statement.
-- modalities_source stays 'auto': nobody chose these values — re-detect
-- and manual edit remain the override paths.
UPDATE models SET input_modalities = CASE
		WHEN name LIKE '%whisper%' AND (name LIKE '%-vision%' OR name LIKE '%vl%') THEN 'audio,image,text'
		WHEN name LIKE '%whisper%' THEN 'audio,text'
		WHEN name LIKE '%-vision%' OR name LIKE '%vl%' THEN 'image,text'
		ELSE 'text' END,
	output_modalities = CASE
		WHEN (name LIKE '%tts%' OR name LIKE '%-audio%' OR name LIKE '%speech%')
			AND (name LIKE '%sd%' OR name LIKE '%flux%' OR name LIKE '%dall-e%' OR name LIKE '%imagen%') THEN 'audio,image,text'
		WHEN name LIKE '%tts%' OR name LIKE '%-audio%' OR name LIKE '%speech%' THEN 'audio,text'
		WHEN name LIKE '%sd%' OR name LIKE '%flux%' OR name LIKE '%dall-e%' OR name LIKE '%imagen%' THEN 'image,text'
		ELSE 'text' END;
