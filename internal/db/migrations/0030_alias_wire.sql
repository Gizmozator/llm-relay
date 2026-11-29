-- 0030: admin-set aliases on materialized rows (ticket #52).
--
-- The alias column (0022) carries the peer wire name on every materialized
-- row: the proxy rewrites forwarded requests to it (upstreamFor), so an
-- admin claiming the alias for a local nickname would silently break the
-- row's serving path. This column decouples the two: the materializer keeps
-- writing the wire name into alias (the #24 auto-fill layer is unchanged)
-- AND records it here as the row's authoritative serving name. From now on
-- an admin alias is just a local second name — forwarding reads this column
-- and never notices the swap.
--
-- The guard that keeps re-pushes from wiping an admin alias compares the
-- row's current alias against THIS value: equal (or empty) means the
-- materializer owns the alias and may rewrite it; anything else is the
-- admin's and survives the frame (see UpsertFedModel).
--
-- Backfill: every existing synthetic row (peer://… / hub://… backends — the
-- same predicate ModelIsFederated uses) already answers to COALESCE(alias,
-- name) on the wire — alias when the frame carried one, the canonical name
-- otherwise — so that IS its wire name. Local rows keep '' (no peer, no
-- wire name; the proxy never consults the column for them).
ALTER TABLE models ADD COLUMN fed_wire_name TEXT NOT NULL DEFAULT '';

UPDATE models SET fed_wire_name = COALESCE(alias, name)
  WHERE backend_id IN (SELECT id FROM backends
                       WHERE base_url LIKE 'peer://%' OR base_url LIKE 'hub://%');
