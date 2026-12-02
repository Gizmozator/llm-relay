-- 0034: hub-side per-model control of borrowed rows (#116).
--
-- (a) A materialized row is now BORN fed_visibility='all' (the materializer
-- INSERT writes it): the row exists only while the provider shares it, so
-- inheriting the provider's intent IS 'all' — the hub re-advertises and
-- serves the row exactly as before the flag became real. This flips the
-- existing materialized rows 'off'->'all' so the switch lands as NO behavior
-- change: every borrowed row keeps today's relay until an admin touches it.
-- Only synthetic backends' rows move (peer://… and hub://…); local rows keep
-- the 'off' default — an admin never shared those by accident. The UPDATE is
-- inert on a spoke (a spoke never re-advertises, so the flag there is read
-- by nothing) but moves with the same rule so both sides' rows mean the
-- same thing.
UPDATE models SET fed_visibility='all'
WHERE fed_visibility='off' AND backend_id IN
  (SELECT id FROM backends WHERE base_url LIKE 'peer://%' OR base_url LIKE 'hub://%');

-- (b) The peer-based allowlist side of fed_visibility for BORROWED rows.
-- The user-based fed_allowlist (0018) must not enter federation visibility
-- here: usernames are never exposed between spokes, so a borrowed row's
-- allowlist names PEERS directly — the hub admin ticks the spokes that may
-- see/use the row, and the relay filter and serve gate check the requesting
-- peer's receiver-derived id against this table. Both FKs cascade (a deleted
-- peer or a pruned materialized row prunes its entries); (model_id,
-- peer_id) is the natural key and its PK index serves both lookups. This is
-- the shape 0011's fed_allowlist had before 0018 re-pointed that table at
-- users — the borrowed-row list is a peer-to-peer fact, so it lives here.
CREATE TABLE fed_peer_allowlist (
  model_id INTEGER NOT NULL REFERENCES models(id) ON DELETE CASCADE,
  peer_id  INTEGER NOT NULL REFERENCES peers(id) ON DELETE CASCADE,
  PRIMARY KEY (model_id, peer_id)
);
