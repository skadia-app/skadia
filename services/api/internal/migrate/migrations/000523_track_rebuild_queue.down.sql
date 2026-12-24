-- DATA LOSS WARNING: pending rebuilds of the results derived from a track are
-- dropped. The rows keep their recompute of the other derived results.

ALTER TABLE activity_derived_recompute_queue
    DROP CONSTRAINT IF EXISTS activity_derived_recompute_queue_rebuild,
    DROP COLUMN IF EXISTS retry_at,
    DROP COLUMN IF EXISTS rebuild_track_at;
