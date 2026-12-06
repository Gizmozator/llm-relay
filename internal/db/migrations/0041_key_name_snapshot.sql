-- 0041: the key name travels on the usage row (#152, #153).
--
-- usage_log.key_name — the API key's display name AS IT WAS when the row was
-- recorded. The usage views used to resolve it with
-- `LEFT JOIN api_keys k ON k.id = u.api_key_id`, so a row's name only survived
-- as long as the key row did:
--
--   - #153: store.DeleteUser runs `DELETE FROM api_keys WHERE user_id=?` with
--     no usage guard, so deleting one account blanked the key name across that
--     account's ENTIRE history — every past request rendered as "(deleted
--     key)";
--   - #152: usage is recorded asynchronously (the proxy authenticates a request
--     when it starts, the recorder inserts the row when the response ends), so a
--     request already in flight can insert its row AFTER a key purge. PurgeKey's
--     NOT EXISTS guard can only see durable rows — measured 268 orphan rows in
--     300 races.
--
-- Snapshotting the name at record time makes a row's identity independent of the
-- key row, so neither path can rewrite billing history any more.
--
-- NULL = no name recorded, and the readers keep their existing markers for it:
-- api_key_id 0/NULL is the synthetic federation key (federation traffic never
-- had a local key) and a non-zero id with no name is a genuinely deleted key —
-- both render exactly as they did before this column existed.
--
-- Deliberately NOT a foreign key: usage_log has no FKs by design (0010/0018
-- notes — history outlives catalog rows), and this is a snapshot, not a
-- reference: renaming a key does not rewrite the rows it already billed, each
-- row keeps the name it was metered under.
--
-- Backfill: one UPDATE over the rows that HAVE a key row, through the same join
-- the views used, so existing history renders byte-identically after the
-- upgrade. Rows whose key is already gone stay NULL on purpose — they must keep
-- showing "(deleted key)"; there is no name left to recover. Bounded and
-- idempotent: the WHERE matches only rows that still need a name (key_name IS
-- NULL, a non-zero api_key_id, and a key row that exists), so re-applying it
-- changes nothing and the write set is exactly the rows that gain a value. Cost
-- is one pass over usage_log with one api_keys PRIMARY KEY lookup per row,
-- inside the single transaction the runner gives every migration file
-- (db.Migrate) — atomic, so a half-backfilled history is never visible, and it
-- runs at startup BEFORE any listener accepts traffic, so no request contends
-- for the write lock. usage_log is the only unbounded table and retention caps
-- it (≤3650 days), so the pass is proportional to retained history. A batched
-- Go-side backfill was rejected: the runner is one transaction per file, so
-- batching means partial state, and a row left NULL here reads as "(deleted
-- key)" for a key that still exists — the exact bug this migration removes.
ALTER TABLE usage_log ADD COLUMN key_name TEXT;

UPDATE usage_log
   SET key_name = (SELECT k.name FROM api_keys k WHERE k.id = usage_log.api_key_id)
 WHERE key_name IS NULL
   AND usage_log.api_key_id IS NOT NULL
   AND usage_log.api_key_id <> 0
   AND EXISTS (SELECT 1 FROM api_keys k WHERE k.id = usage_log.api_key_id);
