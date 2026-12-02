-- 0037: durable price acceptance (#128).
--
-- fed_price_accepted — the admin's price-acceptance decisions that SURVIVE
-- a restart. Acceptance used to live only as price_pending=0 on the
-- materialized row, but every process start sweeps all synthetic artifacts
-- away (store.PurgeSynthetic deletes every peer:// and hub:// backend and
-- its model rows before the catalogs are rebuilt), and the re-push from the
-- reconnecting provider is a fresh INSERT — so the #124 birth gate fired
-- again and every already-accepted borrowed model went back to "awaiting
-- price acceptance" on every restart, even at unchanged prices.
--
-- One row per canonical model name, written by AcceptFedModelPrice and read
-- by the birth-gate INSERT arm of UpsertFedModelGated: a re-materialization
-- whose four prices EQUAL the stored accepted record is inserted UNGATED,
-- so the decision outlives the row it was originally made on.
--
-- The key is models.name — the federation's globally-unique id for a
-- provider-model (FederatedName's <slug>/<owner>/<name>, uniquified on
-- collision), stable across reconnects and available at both accept time
-- and materialize time. The synthetic backend's base_url is NOT usable:
-- on a spoke it is hub://c<conn> and the connection id changes across
-- reconnects, so a base_url key would lose the acceptance again. Two rows
-- sharing a canonical name on one box are the same origin-model at the same
-- price, so name-only is safe.
--
-- This table is deliberately NOT a synthetic backend/model row: PurgeSynthetic
-- must never touch it — that is the whole point of the fix.
CREATE TABLE IF NOT EXISTS fed_price_accepted (
  name TEXT PRIMARY KEY,
  price_in INTEGER NOT NULL DEFAULT 0,
  price_out INTEGER NOT NULL DEFAULT 0,
  price_cache_read INTEGER NOT NULL DEFAULT 0,
  price_cache_write INTEGER NOT NULL DEFAULT 0
);
