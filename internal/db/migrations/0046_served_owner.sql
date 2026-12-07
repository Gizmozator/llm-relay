-- 0046: the fairness ledger survives a model row's death (#173).
--
-- usage_log.served_owner_user_id — the fairness-credit OWNER of the backend
-- that served this request, snapshotted at write time. NULL = nobody is
-- credited from the stamp: the serving backend had no owner (server-owned
-- capacity, #47), it was a SYNTHETIC (peer://, hub://) backend — whose owner
-- must never be credited with local serving (#136) — or no owner was
-- resolvable when the row was written.
--
-- Why a second copy of a fact the join can read. The ledger's served side is
-- derived, not written: pass 2 (hub-owner credit) and pass 3 (local
-- cross-user) resolve the serving backend through
--     JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
--     JOIN backends b ON b.id = m.backend_id
-- and `usage_log.model_id` has no foreign key. So when a model row is hard-
-- deleted — an admin `model.delete` / `backend.delete`, or the pre-#155/#168
-- restart purge and prune that left 72,487 rows (9.10 EUR) dangling on one
-- dead row on the maintainer's hub — the JOIN drops the row and the SERVED leg
-- vanishes, while pass 1 (which reads usage_log alone) keeps charging the
-- CONSUMED leg. One leg of a double entry survives and the other does not: the
-- consumer's Net goes negative for traffic that credits nobody, the red limit
-- gates on that Net, and the ledger stops balancing. #146 documented exactly
-- this as "the asymmetry that makes it a defect rather than a policy".
--
-- #169's model_uid does not cover it. The UUID is minted when a model row is
-- CREATED, so every row written before a box upgraded carries NULL (both live
-- boxes: model_identity empty, no usage row stamped), and a permanent delete
-- takes the identity's row with it. The owner is a fact this box knows at
-- record time, so this column records it instead of reconstructing it.
--
-- The read path prefers the JOIN and falls back to the stamp:
--     COALESCE(b.owner_user_id, u.served_owner_user_id)
-- so a row whose model row still exists is attributed EXACTLY as today (the
-- join wins), and a row whose model row is gone is attributed to whom it
-- really served instead of silently disappearing. Pass 1's self-use guard
-- consults the same stamp: dropping the consumed half without dropping the
-- served half is what drove an account's Net negative in the first place.
--
-- Backfill: stamps every existing row whose model row is STILL resolvable, so
-- history that can be attributed is attributed once and for all, and only rows
-- already orphaned (and rows whose backend is synthetic or unowned) stay NULL.
-- Cost: one scan of usage_log with a PRIMARY KEY lookup per row, rewriting
-- only the rows that actually gain a value (the EXISTS guard is what keeps a
-- no-op row from being rewritten), inside the single transaction db.Migrate
-- gives every file — atomic, and it runs at startup before any listener
-- accepts traffic. usage_log is the only unbounded table and retention caps it
-- (≤3650 days), so the pass is proportional to retained history.
--
-- Additive: one ADD COLUMN with a NULL default is a schema change only in
-- SQLite (the same property 0045 relied on); an old row reads NULL and behaves
-- exactly as it does today.
ALTER TABLE usage_log ADD COLUMN served_owner_user_id INTEGER;

UPDATE usage_log
   SET served_owner_user_id = (
         SELECT b.owner_user_id
           FROM models m
           JOIN backends b ON b.id = m.backend_id
          WHERE m.id = usage_log.model_id
            AND b.owner_user_id IS NOT NULL
            AND b.base_url NOT LIKE 'peer://%'
            AND b.base_url NOT LIKE 'hub://%')
 WHERE served_owner_user_id IS NULL
   AND EXISTS (
         SELECT 1
           FROM models m
           JOIN backends b ON b.id = m.backend_id
          WHERE m.id = usage_log.model_id
            AND b.owner_user_id IS NOT NULL
            AND b.base_url NOT LIKE 'peer://%'
            AND b.base_url NOT LIKE 'hub://%');
