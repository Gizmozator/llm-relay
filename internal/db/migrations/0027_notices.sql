-- 0027: admin notices (#51).
--
-- Admin announcements shown to users as dashboard banners: maintenance
-- windows, incidents, model changes. A row is ACTIVE while unexpired —
-- expiry is a lazy read filter (never served once expires_at has passed),
-- a periodic sweep deletes dead rows for hygiene and to trigger the hub's
-- set re-push. No history/archive in v1: a deleted or expired notice is
-- simply gone.
--
-- One table serves both roles: `source='local'` rows are this server's own
-- notices (admin CRUD, capped at 10 active); `source='hub'` rows are a
-- spoke's cache of a hub's active set, replaced wholesale by every
-- `notices` frame (set-sync). hub_conn_id names WHICH hub (a spoke dials
-- N hubs, each with its own namespace — one hub's push must never clear
-- another's cache), hub_notice_id is the row's id at that hub: the pair
-- is the stable identity a browser dismissal keys on, so a set-replace
-- that re-inserts the same hub notice does not resurrect a dismissed one.
-- Local rows keep both at 0 (their own id is the identity).
CREATE TABLE notices (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  title         TEXT NOT NULL,
  body          TEXT NOT NULL DEFAULT '',
  severity      TEXT NOT NULL DEFAULT 'info'
                CHECK (severity IN ('info', 'warn', 'error')),
  created_at    TEXT NOT NULL,                -- UTC RFC3339
  expires_at    TEXT,                         -- UTC RFC3339, NULL = never
  source        TEXT NOT NULL DEFAULT 'local'
                CHECK (source IN ('local', 'hub')),
  hub_conn_id   INTEGER NOT NULL DEFAULT 0,   -- hub_connections row (0 = local)
  hub_notice_id INTEGER NOT NULL DEFAULT 0,   -- id at the originating hub (0 = local)
  CHECK ((source = 'local') = (hub_conn_id = 0 AND hub_notice_id = 0))
);

-- The active-set read (expires filter) and the per-hub set-replace delete.
CREATE INDEX idx_notices_source ON notices(source, hub_conn_id);
CREATE INDEX idx_notices_expires ON notices(expires_at);
