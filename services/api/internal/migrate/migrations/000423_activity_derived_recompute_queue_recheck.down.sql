-- Down migration for the re-check columns of activity_derived_recompute_queue.
--
-- DATA LOSS WARNING: pending re-checks of the governed totals are dropped
-- (rows that ask only for a re-check are deleted; rows that also ask for the
-- derived recompute keep that request). The affected activities keep their
-- totals until they are re-checked by other means.

DELETE FROM activity_derived_recompute_queue WHERE NOT recompute_derived;

ALTER TABLE activity_derived_recompute_queue
    DROP CONSTRAINT IF EXISTS activity_derived_recompute_queue_work,
    DROP COLUMN IF EXISTS recompute_derived,
    DROP COLUMN IF EXISTS recheck_totals;
