-- 0025: per-request OUTPUT token limits carried from the engine (#37).
-- max_tokens_cap is the engine's hard per-request output ceiling;
-- max_tokens_default is what the engine generates when the client omits
-- max_tokens. Both keep the engine's own field names so clients see the
-- same shape through the relay as at the engine. 0 = unset (informational
-- in v1: the relay does not clamp request max_tokens).
ALTER TABLE models ADD COLUMN max_tokens_cap INTEGER NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN max_tokens_default INTEGER NOT NULL DEFAULT 0;
