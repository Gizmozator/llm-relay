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
-- One row per (name, price) pair ever accepted, written by
-- AcceptFedModelPrice and read by the birth-gate INSERT arm of
-- UpsertFedModelGated: a re-materialization whose four prices EQUAL a
-- stored accepted record is inserted UNGATED, so the decision outlives the
-- row it was originally made on. The key is COMPOSITE on purpose: a name
-- can accumulate several accepted prices (accept P, later accept Q), and
-- every one of them stays agreed — if the provider later walks back to P
-- and the box restarts at P, that price was demonstrably accepted and must
-- not re-gate. Re-accepting the same quadruple is a dedupe (ON CONFLICT DO
-- NOTHING in recordAcceptedPrice), so the history never grows on re-push.
--
-- The name is models.name — the federation's globally-unique id for a
-- provider-model (FederatedName's <slug>/<owner>/<name>, uniquified on
-- collision), stable across reconnects and available at both accept time
-- and materialize time. The synthetic backend's base_url is NOT usable:
-- on a spoke it is hub://c<conn> and the connection id changes across
-- reconnects, so a base_url key would lose the acceptance again. Two rows
-- sharing a canonical name on one box are the same origin-model at the
-- same price, so name-only is safe WHILE THE PROVIDER LIVES: the record is
-- deliberately FORGOTTEN on the permanent teardown paths (DeleteConnSynthetic,
-- DeleteLinkSynthetic, DeleteBackendCascade delete the records for every
-- name hanging off the removed backend, next to the fed_allowlist sweep).
-- A freed canonical name can be claimed by a different provider (slugs are
-- only checked against live links/connections), and that stranger must not
-- inherit an acceptance the admin made for someone else.
--
-- The upgrade backfill below records the acceptances that pre-date this
-- migration: every synthetic row still SERVING (price_pending=0) at upgrade
-- time was an accepted (or pre-#124 grandfathered) price — without the
-- backfill the first restart after the upgrade would re-gate all of them,
-- the exact symptom this table exists to remove. Gated rows (price_pending=1)
-- are excluded: a pending proposal is not an acceptance, and an explicit
-- reject is not grandfathered. Migrations run at DB-open BEFORE
-- PurgeSynthetic, so the serving rows are still present to read.
--
-- This table is deliberately NOT a synthetic backend/model row: PurgeSynthetic
-- must never touch it — that is the whole point of the fix.
CREATE TABLE IF NOT EXISTS fed_price_accepted (
  name TEXT NOT NULL,
  price_in INTEGER NOT NULL DEFAULT 0,
  price_out INTEGER NOT NULL DEFAULT 0,
  price_cache_read INTEGER NOT NULL DEFAULT 0,
  price_cache_write INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(name, price_in, price_out, price_cache_read, price_cache_write)
);

-- Upgrade backfill (#128): see the header. ON CONFLICT DO NOTHING keeps the
-- statement idempotent against the composite key.
INSERT INTO fed_price_accepted(name, price_in, price_out, price_cache_read, price_cache_write)
SELECT m.name, m.price_in, m.price_out, m.price_cache_read, m.price_cache_write
FROM models m JOIN backends b ON b.id=m.backend_id
WHERE (b.base_url LIKE 'peer://%' OR b.base_url LIKE 'hub://%') AND m.price_pending=0
ON CONFLICT DO NOTHING;
