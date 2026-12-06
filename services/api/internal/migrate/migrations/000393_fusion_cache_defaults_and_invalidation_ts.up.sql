-- New users start with an empty, non-stale fusion cache (0 == 0) so initial
-- page loads do not trigger an empty fusion_queue_compute background job.
ALTER TABLE users ALTER COLUMN fusion_invalidation_seq SET DEFAULT 0;

-- Track the latest fusion cache invalidation timestamp so trailing debounce
-- works across multiple API replicas and background reads.
ALTER TABLE users ADD COLUMN IF NOT EXISTS fusion_invalidated_at TIMESTAMPTZ;

-- Sync existing empty accounts that still carry the legacy (1, 0) initial
-- default from migration 000257.
UPDATE users u
SET fusion_computed_seq = u.fusion_invalidation_seq
WHERE u.fusion_invalidation_seq = 1
  AND u.fusion_computed_seq = 0
  AND NOT EXISTS (
      SELECT 1 FROM activities a WHERE a.user_id = u.id
  );

-- Normalize legacy non-canonical fusion_candidates rows (activity_id_a > activity_id_b)
-- so DismissFusionCandidate (which normalizes A < B) works reliably on existing data.
-- First merge dismissed_at when both (a, b) and (b, a) exist, then remove the reversed
-- duplicate before swapping remaining (a > b) rows in place.
UPDATE fusion_candidates canon
SET dismissed_at = COALESCE(canon.dismissed_at, rev.dismissed_at)
FROM fusion_candidates rev
WHERE canon.user_id = rev.user_id
  AND canon.activity_id_a = rev.activity_id_b
  AND canon.activity_id_b = rev.activity_id_a
  AND canon.activity_id_a < canon.activity_id_b
  AND canon.dismissed_at IS NULL
  AND rev.dismissed_at IS NOT NULL;

DELETE FROM fusion_candidates rev
USING fusion_candidates canon
WHERE rev.user_id = canon.user_id
  AND rev.activity_id_a = canon.activity_id_b
  AND rev.activity_id_b = canon.activity_id_a
  AND rev.activity_id_a > rev.activity_id_b;

UPDATE fusion_candidates
SET activity_id_a = activity_id_b,
    activity_id_b = activity_id_a,
    field_richness_a = field_richness_b,
    field_richness_b = field_richness_a
WHERE activity_id_a > activity_id_b;

-- Update the single canonical invalidation trigger function (shared by
-- trg_fusion_cache_ins_del, trg_fusion_cache_upd, and trg_fusion_cache_memberships
-- since migration 000307) to maintain both sequence and wall-clock timestamp.
CREATE OR REPLACE FUNCTION invalidate_fusion_cache() RETURNS trigger AS $$
DECLARE
    affected_user UUID;
BEGIN
    IF TG_OP = 'DELETE' THEN
        affected_user := OLD.user_id;
    ELSE
        affected_user := NEW.user_id;
    END IF;
    UPDATE users
    SET fusion_invalidation_seq = fusion_invalidation_seq + 1,
        fusion_invalidated_at = clock_timestamp()
    WHERE id = affected_user;
    IF TG_OP = 'DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END;
$$ LANGUAGE plpgsql;
