-- Nothing is fetched any more. What failed is tried again by a later version.
DELETE FROM skadia_rules.purpose WHERE task = 'jobs' AND rel = 'garmin_connections';
DELETE FROM garmin_entries WHERE activity_id IS NULL AND wanted_since IS NULL;
ALTER TABLE garmin_entries
    DROP CONSTRAINT garmin_entries_attempts,
    DROP CONSTRAINT garmin_entries_not_empty,
    DROP COLUMN attempts,
    DROP COLUMN next_attempt_at,
    DROP COLUMN failure,
    DROP COLUMN start_day,
    ADD CONSTRAINT garmin_entries_not_empty CHECK (activity_id IS NOT NULL OR wanted_since IS NOT NULL);
ALTER TABLE garmin_connections
    DROP CONSTRAINT garmin_connections_counts,
    DROP COLUMN change,
    DROP COLUMN next_fetch_at,
    DROP COLUMN failures,
    DROP COLUMN throttles,
    DROP COLUMN key_rejections,
    DROP COLUMN problem,
    DROP COLUMN fetched_at,
    DROP COLUMN new_activities,
    DROP COLUMN present,
    DROP COLUMN missing,
    DROP COLUMN failed,
    DROP COLUMN skipped,
    DROP COLUMN told_done,
    DROP COLUMN told_expiry,
    DROP COLUMN told_key;
