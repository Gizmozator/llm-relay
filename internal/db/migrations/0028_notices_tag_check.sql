-- 0028: tighten the notices tag invariant (#51 ocr).
--
-- 0027 wrote the CHECK as `(source='local') = (hub_conn_id=0 AND
-- hub_notice_id=0)`, and AND short-circuits past the hub half: a hub row
-- with a zero tag satisfies it (source='hub', hub_conn_id=3,
-- hub_notice_id=0 → LHS 0, RHS (3=0 AND 0=0)=0 → 0=0 → passes). Such rows
-- collapse onto one dismissal key (hub:<conn>:0) — exactly the identity
-- collision the tag pair exists to prevent — and a buggy or hostile hub
-- could land them through the frame path.
--
-- SQLite cannot ALTER a CHECK, so the table is rebuilt with an explicit
-- two-armed constraint: local rows carry BOTH tags 0, hub rows BOTH tags
-- > 0. Rows the old hole let in are purged first: they are untrusted
-- hub-side cache data with a broken identity, and the next hub push
-- rebuilds the cache anyway. Sequence and indexes are preserved with the
-- 0010/0018 rebuild pattern.
DELETE FROM notices WHERE source='hub' AND (hub_conn_id <= 0 OR hub_notice_id <= 0);

CREATE TABLE notices_new (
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
  CHECK (
    (source = 'local' AND hub_conn_id = 0 AND hub_notice_id = 0)
    OR (source = 'hub' AND hub_conn_id > 0 AND hub_notice_id > 0)
  )
);

INSERT INTO notices_new
  SELECT id, title, body, severity, created_at, expires_at, source, hub_conn_id, hub_notice_id
  FROM notices;

CREATE TEMP TABLE notices_seq_saved AS
SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='notices'), 0) AS seq;

DROP TABLE notices;

ALTER TABLE notices_new RENAME TO notices;

INSERT INTO sqlite_sequence(name, seq)
  SELECT 'notices', seq FROM notices_seq_saved
  WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name='notices');
UPDATE sqlite_sequence AS s
  SET seq = (SELECT MAX(sv.seq, s.seq) FROM notices_seq_saved AS sv)
  WHERE s.name='notices';
DROP TABLE temp.notices_seq_saved;

-- The active-set read (expires filter) and the per-hub set-replace delete.
CREATE INDEX idx_notices_source ON notices(source, hub_conn_id);
CREATE INDEX idx_notices_expires ON notices(expires_at);
