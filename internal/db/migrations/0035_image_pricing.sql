-- 0035: image generation passthrough (#118).
--
-- (a) models.price_image — the per-image price in micro-units PER IMAGE.
-- This is deliberately NOT the per-1M unit the token price columns use:
-- images are discrete events, so a per-1M unit would make every realistic
-- price a 10^6-scaled fraction. The unit difference is spelled out at every
-- reader (field comment, admin drawer copy, userguide) — mixing the two
-- units would put the ledger out by 10^6.
ALTER TABLE models ADD COLUMN price_image INTEGER NOT NULL DEFAULT 0;

-- (b) usage_log.images / usage_log.cost_images — how many images a reply
-- delivered (response data length, request n as fallback) and the money
-- line those images cost. Token columns stay honest for image rows: an
-- image reply without a usage block meters 0 tokens (no chars/4 estimate),
-- the image line carries the bill.
ALTER TABLE usage_log ADD COLUMN images INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_log ADD COLUMN cost_images INTEGER NOT NULL DEFAULT 0;
