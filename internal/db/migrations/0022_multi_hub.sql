-- 0022: multi-hub spoke (ticket #24). Three things:
--
-- 1. hub_connections: the spoke's LIST of hub connections. The single
--    hub_url/hub_token/hub_pin settings keys could name exactly one hub; a
--    spoke now dials N of them, each with its own label, enable toggle and
--    per-federation identity (slug + last-known hub name). The old keys are
--    absorbed into the first row below and then dropped — one source of
--    truth, no drift between the settings block and the list.
--
-- 2. models.alias: the compat name. Namespacing every materialized federated
--    row as <hub-slug>/<owner>/<model> would break clients that still ask for
--    the old plain name; the alias keeps resolving it (resolution order:
--    exact canonical name, then alias). It is a general admin-editable field
--    (rename-friendly on local models too), so it lives on models, not on a
--    federation side table. The ADMIN guard (store.assertAliasFree) keeps an
--    alias globally unique — an admin alias may never be ambiguous with any
--    other row's name, alias, or a group name (409). The DB index is scoped
--    to one backend on purpose: two hubs may each share a model called
--    "gamma", and EVERY materialized row must record its hub-side wire name
--    (the frame's plain name) as its alias, or the spoke could not serve it
--    — the serving relay only knows its own catalog name. ModelByName
--    resolves a shared alias deterministically (exact name first, then
--    public, then lowest id = first claimer), so the plain name keeps one
--    stable winner while each row stays reachable by its namespaced name.
--    A plain partial index (not ADD COLUMN ... UNIQUE, which SQLite
--    forbids) leaves NULL aliases unconstrained: most rows have none.
--
-- 3. usage_log.fed_conn_id: which hub connection a spoke-side federation row
--    belongs to (consumed + served). fed_peer_id keeps its meaning (the
--    hosting peer); this is the spoke's own per-federation attribution the
--    fairness ledger groups by. NULL = not a spoke-side federation row, or
--    a row written before this upgrade.
CREATE TABLE hub_connections (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  -- label: the admin's own name for this hub ("Home lab hub").
  label      TEXT NOT NULL,
  -- hub_url/fed_token/hub_pin: the dial-in triple, same rules the settings
  -- keys had (https only, token stored as entered because the spoke must
  -- present it verbatim, pin optional).
  hub_url    TEXT NOT NULL,
  fed_token  TEXT NOT NULL,
  hub_pin    TEXT NOT NULL DEFAULT '',
  enabled    INTEGER NOT NULL DEFAULT 1,
  -- slug: the namespace segment materialized model names are built from
  -- ("<slug>/<owner>/<model>"). Unique because two hubs sharing a slug would
  -- put their models in one bucket. Empty until the store fills it (derived
  -- from the hub's reported name, else the label, else the hostname).
  slug       TEXT NOT NULL DEFAULT '',
  -- hub_name: last federation name the hub reported in its hello_ack
  -- (ticket #23's key, now per connection), for the fairness label and the
  -- status table. Empty = never reported / cleared.
  hub_name   TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE UNIQUE INDEX hub_connections_slug_uq ON hub_connections(slug)
  WHERE slug != '';

ALTER TABLE models ADD COLUMN alias TEXT;

CREATE UNIQUE INDEX models_alias_uq ON models(backend_id, alias) WHERE alias IS NOT NULL;

ALTER TABLE usage_log ADD COLUMN fed_conn_id INTEGER;

-- Absorb the legacy single-hub config. Only when BOTH keys carry a value
-- (a spoke that never finished pairing gets no phantom connection). The label
-- is generic: the admin renames it in the UI, and the slug is filled by the
-- store on the first reconcile (hostname-derived until the hub reports a
-- federation name).
INSERT INTO hub_connections(label, hub_url, fed_token, hub_pin, enabled, hub_name, created_at)
SELECT 'Primary hub',
       (SELECT value FROM settings WHERE key = 'hub_url'),
       (SELECT value FROM settings WHERE key = 'hub_token'),
       COALESCE((SELECT value FROM settings WHERE key = 'hub_pin'), ''),
       1,
       COALESCE((SELECT value FROM settings WHERE key = 'hub_fed_name'), ''),
       '1970-01-01T00:00:00Z'
WHERE COALESCE((SELECT value FROM settings WHERE key = 'hub_url'), '') != ''
  AND COALESCE((SELECT value FROM settings WHERE key = 'hub_token'), '') != '';

-- The absorbed keys are gone: leaving them behind would mean two answers to
-- "which hub does this spoke dial", and the second one is never updated.
DELETE FROM settings WHERE key IN ('hub_url', 'hub_token', 'hub_pin', 'hub_fed_name');
