-- 0020: one-time invite codes for self-service signup (ticket #25).
--
-- An admin mints a code, hands it to a friend, the friend signs up with it
-- and the account is theirs. Mirrors the peers/api_keys token discipline:
-- only the SHA-256 hash of the code is stored, the raw code is shown once
-- at creation and never recoverable. Strictly single-use: a signup flips
-- used_by/used_at in one atomic UPDATE (the WHERE clause is the consume
-- gate), and an unused code can be revoked before that. expires_at NULL
-- means "never expires"; revoked_at NULL means "not revoked". used_by has
-- no FK: the audit trail already snapshots usernames, and a deleted
-- invitee must not orphan or rewrite the invite row.
CREATE TABLE invite_codes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  code_hash TEXT NOT NULL UNIQUE,
  label TEXT NOT NULL DEFAULT '',
  created_by INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NULL,
  used_by INTEGER NULL,
  used_at TEXT NULL,
  revoked_at TEXT NULL
);
