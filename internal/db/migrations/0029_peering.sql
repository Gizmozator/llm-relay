-- 0029: hub↔hub peering links (#46).
--
-- A first-class, admin-only, SYMMETRIC link between two hubs (org-to-org
-- model sharing). Never dual-role: a hub is never a spoke of its peer.
--
-- peering_links — one row per configured link on THIS side. Both sides
-- configure before the link comes up; the row's own state is explicit
-- (pending: configured locally, never handshaked; connected: live channel;
-- offline: handshaked before, currently down) — visible in the UI, not
-- emergent from channel liveness.
--
-- Token model (mirrors peers.key_hash + hub_connections.fed_token):
-- own_hash is the SHA-256 hex digest of the hp- token THIS side minted
-- (shown once, never stored plaintext); peer_token is the PARTNER's token
-- stored VERBATIM — it is what this side presents in the handshake proof,
-- exactly like a spoke presents its hub's fed- token. The plaintext token
-- never crosses the wire: each side proves possession via
-- HMAC(sha256hex(token), TLS session binding || nonce), so the verifier
-- checks against its stored digest and the secret stays off the wire.
--
-- direction is FIXED at setup and never flips: the CA-valid, publicly
-- reachable endpoint is the listener; the other side is always the dialer.
-- Peering is CA-cert-only (no pins): the dial side verifies the partner's
-- public CA chain at save time and on every dial, so there is deliberately
-- NO pin column here — pins belong to spoke↔hub federation only.
CREATE TABLE peering_links (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  name          TEXT NOT NULL,
  partner_url   TEXT NOT NULL,               -- https://partner-hub (dial target; listener stores its own for display)
  own_hash      TEXT NOT NULL,               -- SHA-256 hex of OUR minted hp- token
  peer_token    TEXT NOT NULL,               -- partner's hp- token, verbatim (presented in proof)
  direction     TEXT NOT NULL
                CHECK (direction IN ('dialer', 'listener')),
  state         TEXT NOT NULL DEFAULT 'pending'
                CHECK (state IN ('pending', 'connected', 'offline')),
  enabled       INTEGER NOT NULL DEFAULT 1,
  partner_name  TEXT NOT NULL DEFAULT '',    -- partner's fed_name from its handshake
  last_seen     TEXT,                        -- UTC RFC3339
  version       TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

-- peering_share_models / peering_share_groups — the per-link SHARE LIST:
-- exactly which LOCAL models/groups this link may see. Explicit opt-in:
-- nothing is shared until it is listed here, and only local rows may be
-- (the store refuses synthetic/materialized ids — a hub only ever
-- advertises its own local set on a link, which is the depth cap by
-- construction: link-learned rows can never be re-advertised).
CREATE TABLE peering_share_models (
  link_id  INTEGER NOT NULL REFERENCES peering_links(id) ON DELETE CASCADE,
  model_id INTEGER NOT NULL REFERENCES models(id) ON DELETE CASCADE,
  PRIMARY KEY (link_id, model_id)
);

CREATE TABLE peering_share_groups (
  link_id  INTEGER NOT NULL REFERENCES peering_links(id) ON DELETE CASCADE,
  group_id INTEGER NOT NULL REFERENCES model_groups(id) ON DELETE CASCADE,
  PRIMARY KEY (link_id, group_id)
);

-- usage_log.fed_link_id: which peering link a stamped row belongs to —
-- the peering band of the fairness ledger. Partner-side consumption is
-- charged to the link's virtual account (negative user id, the #23
-- FedVirtualUserID pattern); this column names the link so the ledger can
-- label and cap it per org. NULL for every non-peering row (same shape as
-- fed_conn_id in 0022).
ALTER TABLE usage_log ADD COLUMN fed_link_id INTEGER;

CREATE INDEX idx_peering_share_models ON peering_share_models(model_id);
CREATE INDEX idx_peering_share_groups ON peering_share_groups(group_id);
