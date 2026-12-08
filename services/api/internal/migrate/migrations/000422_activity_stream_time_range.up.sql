-- Stored time range of an activity's stream rows.
--
-- activity_streams is a hypertable partitioned by time. A per-activity load
-- without a time predicate makes the planner open every chunk; with the
-- range as a time predicate it plans only the chunks that hold the
-- activity's rows. This is storage metadata of the stream (like an index),
-- not a derived value: the stream rows themselves are unchanged and still
-- the only source of every result.
--
-- stream_time_min / stream_time_max bound the time of every stored row of
-- the activity (NULL / NULL: the activity stores no rows). The bound is
-- valid only while stream_time_rev equals streams_rev: every stream writer
-- bumps streams_rev in the same transaction as its write, and only writers
-- that keep the bound (by widening it, keeping row times, or deleting every
-- row) carry stream_time_rev forward. Any other write, including one of an
-- older application version, leaves the bound invalid, and readers load
-- without it.
--
-- No backfill: stream_time_rev starts NULL, which never equals streams_rev,
-- so the range of every existing activity is invalid and its readers load
-- without it, as before this migration. A writer that replaces every row
-- (import, reprocess, elevation model rewrite) or creates the activity
-- establishes a valid range. Computing the ranges here would scan the whole
-- hypertable and update every activity row while the migration holds its
-- locks. Idempotent.

ALTER TABLE activities
    ADD COLUMN IF NOT EXISTS stream_time_min TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS stream_time_max TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS stream_time_rev BIGINT;
