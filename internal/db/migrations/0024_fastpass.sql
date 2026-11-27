-- 0024: per-model admission queue with owner fast-pass (ticket #33).
--
-- concurrency_limit becomes ENFORCED (it was display-only): with it > 0 at
-- most N requests run on the model row at once, the excess waits in a
-- per-model FIFO queue. These columns configure the fast-pass side of the
-- gate (the queue itself is in-memory — a restart clears it, like InFlight):
--
--   fastpass_mode      off | owner | allowlist — who jumps the batch queue:
--                      the backend owner (backends.owner_user_id), plus the
--                      listed users in allowlist mode. Queue-jump only, no
--                      extra slots.
--   fastpass_user_ids  TEXT id list ("1,7"), same shape as the sharing
--                      allowlist; only meaningful with mode=allowlist.
--                      Local user ids — they never cross the federation
--                      wire (ids never cross; the fast-pass only ever
--                      favours LOCAL priority users).
--   fastpass_schedule  "HH:MM-HH:MM" daily window in server-local time,
--                      end < start wraps midnight; empty = all day.
--   fastpass_limit     dynamic limit X while the priority window is armed
--                      (a priority stream running or one ending within
--                      FASTPASS_IDLE_WINDOW); 0 = dynamic limit off.
--   fastpass_slots     P: max concurrent priority streams — the batch's
--                      guaranteed share is limit − P; 0 = unlimited.
--
-- Defaults keep today's behaviour byte-for-byte: mode off, no gate added.

ALTER TABLE models ADD COLUMN fastpass_mode TEXT NOT NULL DEFAULT 'off';
ALTER TABLE models ADD COLUMN fastpass_user_ids TEXT NOT NULL DEFAULT '';
ALTER TABLE models ADD COLUMN fastpass_schedule TEXT NOT NULL DEFAULT '';
ALTER TABLE models ADD COLUMN fastpass_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN fastpass_slots INTEGER NOT NULL DEFAULT 0;
