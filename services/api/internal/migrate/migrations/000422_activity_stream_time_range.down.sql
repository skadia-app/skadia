-- Down migration for activity_stream_time_range: drops the stored time range
-- of the stream rows. Readers fall back to loads without a time predicate.

ALTER TABLE activities
    DROP COLUMN IF EXISTS stream_time_rev,
    DROP COLUMN IF EXISTS stream_time_max,
    DROP COLUMN IF EXISTS stream_time_min;
