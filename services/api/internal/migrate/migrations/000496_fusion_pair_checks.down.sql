-- The previous version compares every pair on each pass and does not need the
-- table. fusion_candidates is complete either way.
DROP TABLE IF EXISTS fusion_pair_checks;
ALTER TABLE fusion_candidates DROP COLUMN IF EXISTS announced;
