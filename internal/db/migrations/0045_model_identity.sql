-- 0045: stable model identity carried on the federation wire (#169).
--
-- model_identity — the durable identity table. One row per model identity
-- this box knows: uid is a UUID v4 minted at the ORIGIN (the box that owns
-- the model row — discovery sync, manual creation, or a materialization
-- that carries one), model_id is the current best-effort local models row
-- (0 = none; a HINT, not a promise — it goes stale when the row is deleted
-- and the fairness joins treat a stale id as "no current row", exactly as
-- they treat a dangling usage_log.model_id today), created_at when the
-- identity was first seen.
--
-- The table OUTLIVES the row on purpose: it is never swept by any teardown
-- (PurgeSynthetic, DeleteConnSynthetic, DeleteLinkSynthetic,
-- DeleteBackendCascade all leave it alone). That is the opposite of
-- fed_price_accepted (#128), which teardown sweeps because a freed NAME
-- must not be inherited by a stranger — a UUID is not a name: a stranger
-- origin mints its OWN UUID, so there is no inheritance path to close.
-- When a model row dies and the same origin re-materializes it, the frame
-- carries the same UUID, the identity row re-links to the new row, and the
-- usage_log rows stamped with that UUID re-attribute to the new row's
-- owner through the fairness passes' COALESCE(mi.model_id, u.model_id)
-- join.
--
-- models.model_uid — the hot-path CACHE of the identity: the usage writer
-- resolves a model to *store.Model on every request, and reading the UUID
-- off the row avoids a second query per request. The table is the durable
-- truth; this column dies with the row. NULL = no identity (a pre-#169
-- row, or a row materialized from a pre-#169 frame).
--
-- usage_log.model_uid — the stamp: the resolved model's UUID, written at
-- record time (proxy.record, fed.meterTransit, fed.meterTransitLink; the
-- federation mirror inherits it by struct copy). NULL = no identity was
-- resolvable (a refused request, or any pre-#169 row). The read path's
-- COALESCE falls back to the row's own model_id for every NULL, so old
-- rows behave exactly as they do today.
--
-- Additive and O(1): a new empty table plus two ADD COLUMN with a NULL
-- default — a schema change only in SQLite, no row rewrite whatever
-- usage_log holds (the same property 0043's ALTER relied on; 0043's
-- backfill was the expensive part, and this migration has none).
--
-- No backfill, and none is possible: old usage rows have no UUID, and
-- backfilling would require joining every row to its model row — but the
-- identity table is also new (no UUIDs yet), and for rows whose model row
-- is GONE there is nothing to join to. A locally minted UUID would be
-- useless for matching a re-materialization anyway (it is not the origin's).
-- NULL is the honest value; the read path falls back to model_id.

CREATE TABLE model_identity (
  uid        TEXT PRIMARY KEY,
  model_id   INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);

ALTER TABLE models ADD COLUMN model_uid TEXT;
ALTER TABLE usage_log ADD COLUMN model_uid TEXT;