-- 0032: per-user token epoch for remember-me sessions (ticket #57).
--
-- Remember-me logins mint a JWT with a one-year TTL. A stolen long-lived
-- token must not survive the events that are supposed to revoke it, so each
-- user carries an epoch: every dashboard JWT whose iat is older than
-- tokens_valid_after is dead at the middleware, no matter how far its exp
-- still reaches. The epoch is bumped to now() whenever sessions must die —
-- password change, role change, admin "sign out all sessions" (see
-- store.BumpUserTokenEpoch).
--
-- Existing rows get the migration timestamp: the upgrade itself is a global
-- epoch bump, so every token minted before this migration — including any
-- long-lived one already in the wild — dies on the next request and the
-- user signs in again. That is the intended one-time cost of introducing
-- the revocation anchor.
--
-- '' means "no epoch" (the middleware skips the check): only rows written
-- before this migration could carry it, and the UPDATE below leaves none.
-- New rows are stamped at insert (store.createUser). Second precision
-- (RFC 3339 UTC, same clock format as pass_changed_at): a token issued in
-- the same second as the bump is NOT before it and survives — the same
-- ±1 s boundary the pass_changed_at check already accepts.
ALTER TABLE users ADD COLUMN tokens_valid_after TEXT NOT NULL DEFAULT '';

UPDATE users SET tokens_valid_after = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
  WHERE tokens_valid_after = '';
