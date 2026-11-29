-- 0031: price-change approval gate for shared models (#59).
--
-- A provider that re-pushes a materialized (federated or peering peer://)
-- model with CHANGED prices must not be able to silently reprice a row its
-- consumers' users are already committed to (the gouging shape: undercut to
-- attract users, then flip the price 100x). The gate: when a catalog frame
-- for an EXISTING materialized row carries any price different from the
-- stored one, the new prices are NOT applied — they wait here, pending, and
-- the row stops serving (price_pending) until the local admin accepts (the
-- accept UI applies them) or the provider re-pushes the old prices (the
-- gate auto-clears). Serving is disabled by price_pending, deliberately NOT
-- by models.enabled: the admin's own enable switch and the peer's
-- online/offline flips both churn `enabled` (the upsert re-enables on every
-- frame), so conflating them would let a re-push silently lift the gate.
--
-- Storage shape: four plain nullable columns, not a JSON blob. Every price
-- in this schema is a plain INTEGER micro-unit column (models.price_*),
-- the accept path copies pending→stored column-for-column, and NULL means
-- "no proposal" — the state after a REJECT, where the row stays gated
-- (mismatch persists, provider must comply) but there is nothing left to
-- show or apply. A JSON column would hide that copy behind string ops and
-- make the "proposal present?" test a string compare.
--
-- price_pending is 0 on every local row and on every first-time
-- materialization (the insert arm is never gated — there is no committed
-- price to protect yet), so the serving predicates
-- (`AND price_pending=0`) are inert for everything that is not a gated
-- re-push.
ALTER TABLE models ADD COLUMN price_pending INTEGER NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN pending_price_in INTEGER;
ALTER TABLE models ADD COLUMN pending_price_out INTEGER;
ALTER TABLE models ADD COLUMN pending_price_cache_read INTEGER;
ALTER TABLE models ADD COLUMN pending_price_cache_write INTEGER;
